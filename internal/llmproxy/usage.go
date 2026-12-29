package llmproxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/provider"
)

// UsageRecord is one proxied model request in the usage ledger
// (<config-dir>/llm-proxy/usage.jsonl). Token counts come from the upstream's
// own usage report; CostUSD is estimated from Pando's model prices (0 when the
// model has no price).
type UsageRecord struct {
	TS                  time.Time `json:"ts"`
	Endpoint            string    `json:"endpoint"` // messages | chat
	Route               string    `json:"route"`    // passthrough | translated
	Model               string    `json:"model"`
	Provider            string    `json:"provider"`
	Stream              bool      `json:"stream,omitempty"`
	RequestClass        string    `json:"request_class,omitempty"`
	SessionID           string    `json:"session_id,omitempty"`
	Status              int       `json:"status"`
	InputTokens         int64     `json:"input_tokens"`
	OutputTokens        int64     `json:"output_tokens"`
	CacheReadTokens     int64     `json:"cache_read_tokens,omitempty"`
	CacheCreationTokens int64     `json:"cache_creation_tokens,omitempty"`
	CostUSD             float64   `json:"cost_usd,omitempty"`
	DurationMS          int64     `json:"duration_ms"`
}

const (
	usageSubdir   = "llm-proxy"
	usageFile     = "usage.jsonl"
	maxUsageBytes = 8 << 20
	// maxSniffJSON bounds how much of a non-streamed passthrough body is kept
	// to read its usage.
	maxSniffJSON = 4 << 20
)

// usageMeter collects the usage of one request; it travels in the request
// context so the passthrough relay and the translated paths can fill it.
type usageMeter struct {
	mu     sync.Mutex
	rec    UsageRecord
	model  models.Model
	start  time.Time
	seen   bool
	line   []byte // partial SSE line
	isSSE  bool
	sniff  bytes.Buffer
	sniffs bool // collecting a JSON body
}

type usageMeterKey struct{}

// startUsage attaches a meter to r for model and returns the request to use
// and the meter; finish it with m.finish().
func startUsage(r *http.Request, endpoint string, model models.Model, stream bool) (*http.Request, *usageMeter) {
	m := &usageMeter{
		model: model,
		start: time.Now(),
		rec: UsageRecord{
			Endpoint:     endpoint,
			Route:        "translated",
			Model:        string(model.ID),
			Provider:     string(model.Provider),
			Stream:       stream,
			RequestClass: r.Header.Get("X-Claude-Code-Request-Class"),
			SessionID:    r.Header.Get("X-Claude-Code-Session-Id"),
			Status:       http.StatusOK,
		},
	}
	return r.WithContext(context.WithValue(r.Context(), usageMeterKey{}, m)), m
}

func meterFrom(ctx context.Context) *usageMeter {
	m, _ := ctx.Value(usageMeterKey{}).(*usageMeter)
	return m
}

// setRoute marks the request as forwarded natively.
func (m *usageMeter) setPassthrough(status int, contentType string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rec.Route = "passthrough"
	m.rec.Status = status
	m.isSSE = strings.HasPrefix(contentType, "text/event-stream")
	m.sniffs = !m.isSSE && status >= 200 && status < 300
}

// setStatus records a failed request.
func (m *usageMeter) setStatus(status int) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.rec.Status = status
	m.mu.Unlock()
}

// setUsage records the usage reported for a translated request.
func (m *usageMeter) setUsage(u anthropicUsage) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.rec.InputTokens, m.rec.OutputTokens = u.InputTokens, u.OutputTokens
	m.rec.CacheReadTokens, m.rec.CacheCreationTokens = u.CacheReadInputTokens, u.CacheCreationInputTokens
	m.seen = true
	m.mu.Unlock()
}

// setProviderUsage records a provider usage report.
func (m *usageMeter) setProviderUsage(u provider.TokenUsage) {
	m.setUsage(usageFromProvider(u))
}

// observe reads usage from relayed passthrough bytes: SSE message_start and
// message_delta events, or the usage of a JSON body.
func (m *usageMeter) observe(p []byte) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sniffs {
		if m.sniff.Len()+len(p) <= maxSniffJSON {
			m.sniff.Write(p)
		} else {
			m.sniffs = false
		}
		return
	}
	if !m.isSSE {
		return
	}
	m.line = append(m.line, p...)
	for {
		i := bytes.IndexByte(m.line, '\n')
		if i < 0 {
			break
		}
		line := bytes.TrimRight(m.line[:i], "\r")
		m.line = m.line[i+1:]
		if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			m.observeEventLocked(bytes.TrimSpace(data))
		}
	}
	if len(m.line) > 1<<20 {
		m.line = m.line[:0]
	}
}

// observeEvent reads usage from one decoded Messages stream event.
func (m *usageMeter) observeEvent(data []byte) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.observeEventLocked(data)
	m.mu.Unlock()
}

type sniffedUsage struct {
	InputTokens              *int64 `json:"input_tokens"`
	OutputTokens             *int64 `json:"output_tokens"`
	CacheReadInputTokens     *int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens"`
}

func (m *usageMeter) mergeLocked(u *sniffedUsage) {
	if u == nil {
		return
	}
	// message_delta usage is cumulative: later values replace earlier ones.
	if u.InputTokens != nil {
		m.rec.InputTokens = *u.InputTokens
	}
	if u.OutputTokens != nil {
		m.rec.OutputTokens = *u.OutputTokens
	}
	if u.CacheReadInputTokens != nil {
		m.rec.CacheReadTokens = *u.CacheReadInputTokens
	}
	if u.CacheCreationInputTokens != nil {
		m.rec.CacheCreationTokens = *u.CacheCreationInputTokens
	}
	m.seen = true
}

func (m *usageMeter) observeEventLocked(data []byte) {
	if !bytes.Contains(data, []byte(`"usage"`)) {
		return
	}
	var ev struct {
		Type    string        `json:"type"`
		Usage   *sniffedUsage `json:"usage"`
		Message *struct {
			Usage *sniffedUsage `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(data, &ev) != nil {
		return
	}
	switch ev.Type {
	case "message_start":
		if ev.Message != nil {
			m.mergeLocked(ev.Message.Usage)
		}
	case "message_delta":
		m.mergeLocked(ev.Usage)
	}
}

// finish computes cost and appends the record to the ledger. Requests that
// carry no usage and did not fail (count_tokens, cancelled streams) are
// still recorded with zero tokens so request counts stay true.
func (m *usageMeter) finish() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.sniffs && m.sniff.Len() > 0 {
		var body struct {
			Usage *sniffedUsage `json:"usage"`
		}
		if json.Unmarshal(m.sniff.Bytes(), &body) == nil {
			m.mergeLocked(body.Usage)
		}
	}
	rec := m.rec
	m.mu.Unlock()
	rec.TS = m.start
	rec.DurationMS = time.Since(m.start).Milliseconds()
	rec.CostUSD = usageCost(m.model, rec)
	recordUsage(rec)
}

// usageCost estimates the request cost from the model's per-million prices.
// Cache reads use the cached input price when set; cache writes are charged
// at the input price (Anthropic charges 1.25x, not modelled).
func usageCost(model models.Model, rec UsageRecord) float64 {
	cachedIn := model.CostPer1MInCached
	if cachedIn == 0 {
		cachedIn = model.CostPer1MIn
	}
	return (float64(rec.InputTokens+rec.CacheCreationTokens)*model.CostPer1MIn +
		float64(rec.CacheReadTokens)*cachedIn +
		float64(rec.OutputTokens)*model.CostPer1MOut) / 1e6
}

// usageWriteMu serialises ledger appends and rotation.
var usageWriteMu sync.Mutex

// usageLedgerPath returns the ledger path under the user-level config
// directory ($XDG_CONFIG_HOME/pando/llm-proxy/usage.jsonl), shared by every
// proxy the user runs whatever the working directory; "" when it cannot be
// resolved.
func usageLedgerPath() string {
	dir := config.GlobalConfigDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, usageSubdir, usageFile)
}

// recordUsage appends rec to the ledger. It runs after the response is
// written, costs one small append, and swallows every error: accounting must
// never fail a request. Nothing is written when the config directory does not
// exist.
func recordUsage(rec UsageRecord) {
	path := usageLedgerPath()
	if path == "" {
		return
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	usageWriteMu.Lock()
	defer usageWriteMu.Unlock()
	if _, err := os.Stat(filepath.Dir(filepath.Dir(path))); err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	if fi, err := os.Stat(path); err == nil && fi.Size()+int64(len(line)) > maxUsageBytes {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(append(line, '\n'))
	_ = f.Close()
}

// UsageSummary aggregates ledger records per model.
type UsageSummary struct {
	Model               string  `json:"model"`
	Provider            string  `json:"provider"`
	Requests            int     `json:"requests"`
	Errors              int     `json:"errors"`
	Passthrough         int     `json:"passthrough"`
	InputTokens         int64   `json:"input_tokens"`
	OutputTokens        int64   `json:"output_tokens"`
	CacheReadTokens     int64   `json:"cache_read_tokens"`
	CacheCreationTokens int64   `json:"cache_creation_tokens"`
	CostUSD             float64 `json:"cost_usd"`
}

// SummarizeUsage reads the ledger (and its rotated backup) and aggregates the
// records at or after since, most expensive model first.
func SummarizeUsage(since time.Time) ([]UsageSummary, error) {
	path := usageLedgerPath()
	if path == "" {
		return nil, nil
	}
	byModel := map[string]*UsageSummary{}
	for _, p := range []string{path + ".1", path} {
		f, err := os.Open(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			var rec UsageRecord
			if json.Unmarshal(sc.Bytes(), &rec) != nil || rec.TS.Before(since) {
				continue
			}
			s := byModel[rec.Model]
			if s == nil {
				s = &UsageSummary{Model: rec.Model, Provider: rec.Provider}
				byModel[rec.Model] = s
			}
			s.Requests++
			if rec.Status >= 400 {
				s.Errors++
			}
			if rec.Route == "passthrough" {
				s.Passthrough++
			}
			s.InputTokens += rec.InputTokens
			s.OutputTokens += rec.OutputTokens
			s.CacheReadTokens += rec.CacheReadTokens
			s.CacheCreationTokens += rec.CacheCreationTokens
			s.CostUSD += rec.CostUSD
		}
		_ = f.Close()
	}
	out := make([]UsageSummary, 0, len(byModel))
	for _, s := range byModel {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CostUSD != out[j].CostUSD {
			return out[i].CostUSD > out[j].CostUSD
		}
		return out[i].Requests > out[j].Requests
	})
	return out, nil
}
