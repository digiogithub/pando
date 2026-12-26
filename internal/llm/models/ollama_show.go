package models

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/digiogithub/pando/internal/logging"
)

// Ollama runtime metadata.
//
// Ollama's OpenAI-compatible /v1 API cannot set num_ctx, so a request runs with
// whatever context the server picks: the model's Modelfile num_ctx, else the
// server default (OLLAMA_CONTEXT_LENGTH, else a VRAM-based value: 4k under
// 24 GiB, 32k for 24-48 GiB, 256k above; docs.ollama.com/context-length,
// checked 2026-12-26). A prompt longer than that is silently truncated by
// Ollama, so assuming the model's trained maximum (or Pando's generic 128K)
// makes the system prompt and tools vanish and auto-compaction never fire.
//
// enrichOllamaModels asks /api/show (model_info.*.context_length, the num_ctx
// parameter, capabilities) and /api/ps (context_length of loaded models) and
// reports the context Ollama will really use.

const (
	// ollamaDefaultContextGuess is the server default assumed when nothing
	// tells the real one: the smallest VRAM tier, so Pando compacts early
	// rather than letting Ollama truncate silently.
	ollamaDefaultContextGuess int64 = 4096
	// ollamaSmallContextWarning is the effective context below which Pando
	// warns that an agent loop will not fit.
	ollamaSmallContextWarning int64 = 32_000

	ollamaShowConcurrency = 4
	ollamaShowTimeout     = 5 * time.Second
	ollamaShowCacheTTL    = 10 * time.Minute
)

// ollamaShowInfo is the subset of /api/show that Pando uses.
type ollamaShowInfo struct {
	// MaxContext is the model's trained context (model_info "<arch>.context_length").
	MaxContext int64
	// NumCtx is the num_ctx parameter of the Modelfile (0 when not set).
	NumCtx int64
	// Capabilities as reported by Ollama ("completion", "tools", "thinking",
	// "vision", "embedding", ...). Empty on old Ollama versions.
	Capabilities []string
	// Remote is true for cloud models (served by ollama.com).
	Remote bool
}

func (i ollamaShowInfo) has(capability string) bool {
	for _, c := range i.Capabilities {
		if strings.EqualFold(c, capability) {
			return true
		}
	}
	return false
}

type ollamaShowCacheEntry struct {
	info ollamaShowInfo
	at   time.Time
}

var (
	ollamaShowCacheMu sync.Mutex
	ollamaShowCache   = map[string]ollamaShowCacheEntry{}

	ollamaSmallContextWarned sync.Map

	ollamaHTTPClient = &http.Client{Timeout: ollamaShowTimeout}
)

// resetOllamaShowCache clears the cache (tests).
func resetOllamaShowCache() {
	ollamaShowCacheMu.Lock()
	ollamaShowCache = map[string]ollamaShowCacheEntry{}
	ollamaShowCacheMu.Unlock()
	ollamaSmallContextWarned = sync.Map{}
}

func ollamaRequest(ctx context.Context, method, endpoint, apiKey string, body any) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}
	ctx, cancel := context.WithTimeout(ctx, ollamaShowTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if k := strings.TrimSpace(apiKey); k != "" {
		req.Header.Set("Authorization", "Bearer "+k)
	}
	resp, err := ollamaHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: status %d", endpoint, resp.StatusCode)
	}
	return data, nil
}

// parseOllamaShow extracts ollamaShowInfo from an /api/show response body.
func parseOllamaShow(data []byte) (ollamaShowInfo, error) {
	var raw struct {
		Parameters   string         `json:"parameters"`
		ModelInfo    map[string]any `json:"model_info"`
		Capabilities []string       `json:"capabilities"`
		RemoteHost   string         `json:"remote_host"`
		RemoteModel  string         `json:"remote_model"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return ollamaShowInfo{}, err
	}
	info := ollamaShowInfo{
		Capabilities: raw.Capabilities,
		Remote:       raw.RemoteHost != "" || raw.RemoteModel != "",
	}
	for key, v := range raw.ModelInfo {
		if !strings.HasSuffix(key, ".context_length") {
			continue
		}
		if n := anyToInt64(v); n > info.MaxContext {
			info.MaxContext = n
		}
	}
	for _, line := range strings.Split(raw.Parameters, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "num_ctx" {
			if n, err := strconv.ParseInt(strings.Trim(fields[1], `"`), 10, 64); err == nil && n > 0 {
				info.NumCtx = n
			}
		}
	}
	return info, nil
}

func anyToInt64(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	case json.Number:
		i, _ := n.Int64()
		return i
	case string:
		i, _ := strconv.ParseInt(n, 10, 64)
		return i
	}
	return 0
}

// ollamaShow returns the (cached) /api/show metadata of a model.
func ollamaShow(ctx context.Context, rawBase, apiKey, model string) (ollamaShowInfo, error) {
	key := rawBase + "\x00" + model
	ollamaShowCacheMu.Lock()
	if e, ok := ollamaShowCache[key]; ok && time.Since(e.at) < ollamaShowCacheTTL {
		ollamaShowCacheMu.Unlock()
		return e.info, nil
	}
	ollamaShowCacheMu.Unlock()

	endpoint, err := url.JoinPath(rawBase, "api", "show")
	if err != nil {
		return ollamaShowInfo{}, err
	}
	data, err := ollamaRequest(ctx, http.MethodPost, endpoint, apiKey, map[string]any{"model": model})
	if err != nil {
		return ollamaShowInfo{}, err
	}
	info, err := parseOllamaShow(data)
	if err != nil {
		return ollamaShowInfo{}, err
	}
	ollamaShowCacheMu.Lock()
	ollamaShowCache[key] = ollamaShowCacheEntry{info: info, at: time.Now()}
	ollamaShowCacheMu.Unlock()
	return info, nil
}

// ollamaLoadedContexts returns the context length of every loaded model
// (/api/ps), keyed by model name. Older Ollama versions do not report it.
func ollamaLoadedContexts(ctx context.Context, rawBase, apiKey string) map[string]int64 {
	endpoint, err := url.JoinPath(rawBase, "api", "ps")
	if err != nil {
		return nil
	}
	data, err := ollamaRequest(ctx, http.MethodGet, endpoint, apiKey, nil)
	if err != nil {
		return nil
	}
	var ps struct {
		Models []struct {
			Name          string `json:"name"`
			Model         string `json:"model"`
			ContextLength int64  `json:"context_length"`
		} `json:"models"`
	}
	if json.Unmarshal(data, &ps) != nil {
		return nil
	}
	out := make(map[string]int64, len(ps.Models))
	for _, m := range ps.Models {
		if m.ContextLength <= 0 {
			continue
		}
		for _, n := range []string{m.Name, m.Model} {
			if n != "" {
				out[ollamaCanonicalName(n)] = m.ContextLength
			}
		}
	}
	return out
}

func ollamaCanonicalName(name string) string {
	return strings.TrimSuffix(strings.TrimSpace(name), ":latest")
}

func isOllamaCloudModel(name string) bool {
	return strings.HasSuffix(name, ":cloud") || strings.HasSuffix(name, "-cloud")
}

// ollamaServerDefaultContext returns the best guess of the server's default
// num_ctx: OLLAMA_CONTEXT_LENGTH when Pando sees it (same machine), else the
// context a loaded model without a Modelfile num_ctx runs with when that is
// below its trained maximum (then it is exactly the server default), else the
// smallest VRAM tier.
func ollamaServerDefaultContext(infos map[string]ollamaShowInfo, loaded map[string]int64) (int64, bool) {
	if v := strings.TrimSpace(os.Getenv("OLLAMA_CONTEXT_LENGTH")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			return n, true
		}
	}
	var best int64
	for name, info := range infos {
		ctxLen, ok := loaded[ollamaCanonicalName(name)]
		if !ok || info.NumCtx > 0 || info.Remote {
			continue
		}
		if info.MaxContext > 0 && ctxLen < info.MaxContext && ctxLen > best {
			best = ctxLen
		}
	}
	if best > 0 {
		return best, true
	}
	return ollamaDefaultContextGuess, false
}

// ollamaEffectiveContext picks the context Ollama will run the model with:
// Modelfile num_ctx > loaded context (/api/ps) > server default, never above
// the trained maximum. Cloud models run at their maximum.
func ollamaEffectiveContext(info ollamaShowInfo, loaded int64, serverDefault int64) int64 {
	var ctxLen int64
	switch {
	case info.Remote && info.MaxContext > 0:
		return info.MaxContext
	case info.NumCtx > 0:
		ctxLen = info.NumCtx
	case loaded > 0:
		ctxLen = loaded
	default:
		ctxLen = serverDefault
	}
	if info.MaxContext > 0 && ctxLen > info.MaxContext {
		ctxLen = info.MaxContext
	}
	return ctxLen
}

// enrichOllamaModels fills the context window and capability flags of listed
// Ollama models from /api/show and /api/ps. Failures leave a model unchanged.
// Requests run with bounded concurrency and short timeouts so listing stays fast.
func enrichOllamaModels(ctx context.Context, apiKey, baseURL string, fetched []FetchedModel) []FetchedModel {
	if len(fetched) == 0 {
		return fetched
	}
	rawBase := ResolveOllamaRawBaseURL(baseURL)
	loaded := ollamaLoadedContexts(ctx, rawBase, apiKey)

	infos := make(map[string]ollamaShowInfo, len(fetched))
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, ollamaShowConcurrency)
	for _, fm := range fetched {
		id := fm.ID
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			info, err := ollamaShow(ctx, rawBase, apiKey, id)
			if err != nil {
				logging.Debug("Ollama /api/show failed", "model", id, "error", err)
				return
			}
			if isOllamaCloudModel(id) {
				info.Remote = true
			}
			mu.Lock()
			infos[id] = info
			mu.Unlock()
		}()
	}
	wg.Wait()

	serverDefault, exact := ollamaServerDefaultContext(infos, loaded)
	out := make([]FetchedModel, len(fetched))
	for i, fm := range fetched {
		out[i] = fm
		info, ok := infos[fm.ID]
		if !ok {
			continue
		}
		if info.has("embedding") && !info.has("completion") {
			// Embedding-only models are listed but cannot chat; keep them
			// without guessed chat metadata.
			continue
		}
		ctxLen := ollamaEffectiveContext(info, loaded[ollamaCanonicalName(fm.ID)], serverDefault)
		if ctxLen > 0 {
			out[i].ContextWindow = ctxLen
		}
		if len(info.Capabilities) > 0 {
			out[i].CanReason = out[i].CanReason || info.has("thinking")
			out[i].SupportsAttachments = out[i].SupportsAttachments || info.has("vision")
			out[i].ToolsUnsupported = !info.has("tools")
		}
		warnSmallOllamaContext(rawBase, fm.ID, ctxLen, info, exact)
	}
	return out
}

// warnSmallOllamaContext logs once per model and context when the effective
// context is too small for an agent loop.
func warnSmallOllamaContext(rawBase, model string, ctxLen int64, info ollamaShowInfo, exact bool) {
	if ctxLen <= 0 || ctxLen >= ollamaSmallContextWarning || info.Remote {
		return
	}
	if info.MaxContext > 0 && info.MaxContext <= ctxLen {
		return // the model itself cannot do more
	}
	source := "the Ollama server default"
	switch {
	case info.NumCtx > 0:
		source = "the num_ctx of its Modelfile"
	case !exact:
		source = "the assumed Ollama server default; the model is not loaded, so the real value is unknown until its first request"
	}
	warnSmallOllamaContextOnce(rawBase, model, ctxLen, source)
}

func warnSmallOllamaContextOnce(rawBase, model string, ctxLen int64, source string) {
	key := fmt.Sprintf("%s\x00%s\x00%d", rawBase, model, ctxLen)
	if _, loaded := ollamaSmallContextWarned.LoadOrStore(key, true); loaded {
		return
	}
	logging.Warn(fmt.Sprintf(
		"Ollama model %s runs with a %d-token context (%s); Ollama silently truncates longer prompts. "+
			"Raise it with OLLAMA_CONTEXT_LENGTH=32768 (or more) on the Ollama server, or `PARAMETER num_ctx 32768` in a Modelfile. "+
			"Pando uses %d tokens as the window, so the compact profile and early compaction apply.",
		model, ctxLen, source, ctxLen))
}

// OllamaLoadedContext returns the context length Ollama allocated for a loaded
// model (/api/ps), or 0 when the model is not loaded or the server does not
// report it.
func OllamaLoadedContext(ctx context.Context, baseURL, apiKey, model string) int64 {
	rawBase := ResolveOllamaRawBaseURL(baseURL)
	return ollamaLoadedContexts(ctx, rawBase, apiKey)[ollamaCanonicalName(model)]
}

// RecordOllamaContextWindow stores the context a loaded Ollama model really
// runs with on every registered model of that API id, so new sessions and
// providers use it (listing may have guessed it while the model was not
// loaded). It returns whether anything changed.
func RecordOllamaContextWindow(baseURL, apiModel string, contextWindow int64) bool {
	if contextWindow <= 0 || apiModel == "" {
		return false
	}
	var batch []Model
	for _, m := range SupportedModels() {
		if m.Provider != ProviderOllama || m.APIModel != apiModel || m.ContextWindow == contextWindow {
			continue
		}
		if isStaticModel(m.ID) {
			continue
		}
		m.ContextWindow = contextWindow
		if m.DefaultMaxTokens <= 0 || m.DefaultMaxTokens > contextWindow/2 {
			m.DefaultMaxTokens = fetchedModelMaxOutputTokens(0, contextWindow)
		}
		batch = append(batch, m)
	}
	if len(batch) == 0 {
		return false
	}
	RegisterDynamicModels(batch)
	rawBase := ResolveOllamaRawBaseURL(baseURL)
	ollamaShowCacheMu.Lock()
	info := ollamaShowCache[rawBase+"\x00"+apiModel].info
	ollamaShowCacheMu.Unlock()
	if contextWindow < ollamaSmallContextWarning && (info.MaxContext == 0 || info.MaxContext > contextWindow) {
		warnSmallOllamaContextOnce(rawBase, apiModel, contextWindow, "the context of the loaded model, /api/ps")
	}
	return true
}
