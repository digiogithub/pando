//go:build recalleval

package recall

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/app"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/db"
	"github.com/digiogithub/pando/internal/llm/agent"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/message"
	sessionhistory "github.com/digiogithub/pando/internal/session/history"
)

// CellResult is the raw outcome of one (strategy, model) run.
type CellResult struct {
	Strategy        string            `json:"strategy"`
	Model           string            `json:"model"`
	Rep             int               `json:"rep"`
	Compactions     int               `json:"compactions"`
	SummaryIDs      int               `json:"summary_boundaries"`
	FillerTurns     int               `json:"filler_turns"`
	SessionHistory  int               `json:"session_history_calls"`
	SHCallsInRecall int               `json:"session_history_calls_in_recall_turn"`
	ToolCalls       int               `json:"tool_calls"`
	Turns           []TurnRecord      `json:"turns"`
	Answers         map[string]string `json:"answers"`
	Graded          []Graded          `json:"graded"`
	Correct         int               `json:"correct"`
	Total           int               `json:"total"`
	RawReply        string            `json:"raw_reply"`
	WallSeconds     float64           `json:"wall_seconds"`
	Valid           bool              `json:"valid"`
	Error           string            `json:"error,omitempty"`
	Notes           []string          `json:"notes,omitempty"`
	IndexAudit      []AuditRow        `json:"index_audit,omitempty"`
	HistoryCalls    []HistoryCall     `json:"session_history_trace,omitempty"`
	LastBoundary    string            `json:"last_boundary_text,omitempty"`
}

// HistoryCall is one session_history invocation with a truncated result.
type HistoryCall struct {
	Input  string `json:"input"`
	Result string `json:"result"`
}

// AuditRow checks, for one filler shard marker, whether the raw tool result is
// stored and whether session_history can find it (tool role, exact marker).
type AuditRow struct {
	Marker      string `json:"marker"`
	Stored      bool   `json:"stored_in_messages"`
	StoredChars int    `json:"stored_result_chars"`
	Found       bool   `json:"found_by_search"`
	FoundByCode bool   `json:"found_by_search_marker_prefix"`
}

type TurnRecord struct {
	Name       string  `json:"name"`
	Seconds    float64 `json:"seconds"`
	PromptTok  int64   `json:"session_prompt_tokens_after"`
	ComplTok   int64   `json:"session_completion_tokens_after"`
	Compacted  int     `json:"compactions_during"`
	Retries    int     `json:"retries"`
	ReplyChars int     `json:"reply_chars"`
}

type Graded struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"`
	Expected []string `json:"expected"`
	Answer   string   `json:"answer"`
	Pass     bool     `json:"pass"`
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o600)
}

// TestRecallCell runs exactly one cell. It is invoked by TestRecall in a fresh
// process (config and agent wiring are process singletons).
func TestRecallCell(t *testing.T) {
	strategy := os.Getenv("RECALL_STRATEGY")
	modelID := os.Getenv("RECALL_MODEL")
	outPath := os.Getenv("RECALL_OUT")
	if strategy == "" || modelID == "" || outPath == "" {
		t.Skip("RECALL_STRATEGY/RECALL_MODEL/RECALL_OUT not set (run via TestRecall)")
	}
	rep := 1
	fmt.Sscanf(os.Getenv("RECALL_REP"), "%d", &rep)
	window := int64(64000)
	fmt.Sscanf(os.Getenv("RECALL_WINDOW"), "%d", &window)
	threshold := 0.6
	fmt.Sscanf(os.Getenv("RECALL_THRESHOLD"), "%f", &threshold)

	res := &CellResult{Strategy: strategy, Model: modelID, Rep: rep}
	start := time.Now()
	defer func() {
		res.WallSeconds = time.Since(start).Seconds()
		b, _ := json.MarshalIndent(res, "", "  ")
		_ = os.WriteFile(outPath, b, 0o644)
	}()
	fail := func(format string, a ...any) {
		res.Error = fmt.Sprintf(format, a...)
		t.Errorf("%s", res.Error)
	}

	// ---- isolation: temp HOME + XDG, temp project, temp data dir ----
	realCfg, _ := os.UserConfigDir()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	xdg := filepath.Join(home, ".config")
	proj := filepath.Join(root, "proj")
	data := filepath.Join(root, "data")
	for _, d := range []string{home, xdg, proj, data} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Read-only use of the user's Copilot login: copy the token file into the
	// temp config dir. Nothing is ever written under the real config dir.
	if err := copyFile(filepath.Join(realCfg, "pando", "auth", "github-copilot.json"), filepath.Join(xdg, "pando", "auth", "github-copilot.json")); err != nil {
		t.Fatalf("copy copilot login: %v", err)
	}
	t.Setenv("HOME", home)
	t.Setenv(config.EnvTrustProject, "1")
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	for _, k := range []string{"COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN"} {
		t.Setenv(k, "")
	}

	if err := writeFixture(proj); err != nil {
		t.Fatal(err)
	}
	localCfg := map[string]any{
		"data":            map[string]any{"directory": data},
		"autoCompact":     true,
		"contextStrategy": strategy,
		"agents": map[string]any{
			"coder": map[string]any{
				"autoCompact":           true,
				"autoCompactThreshold":  threshold,
				"contextWindowOverride": window,
				"contextStrategy":       strategy,
			},
			"summarizer": map[string]any{},
		},
	}
	b, _ := json.MarshalIndent(localCfg, "", "  ")
	if err := os.WriteFile(filepath.Join(proj, ".pando.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(proj); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(proj, false)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if cfg.Data.Directory != data {
		t.Fatalf("isolation failure: data dir %q != %q", cfg.Data.Directory, data)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 70*time.Minute)
	defer cancel()

	app.RefreshDynamicModels(ctx)
	if _, ok := models.SupportedModels()[models.ModelID(modelID)]; !ok {
		var ids []string
		for id, m := range models.SupportedModels() {
			if m.Provider == models.ProviderCopilot {
				ids = append(ids, string(id))
			}
		}
		fail("model %s not available; copilot models: %v", modelID, ids)
		return
	}
	for _, name := range []config.AgentName{config.AgentCoder, config.AgentSummarizer} {
		if err := config.OverrideAgentModel(name, models.ModelID(modelID)); err != nil {
			fail("override model for %s: %v", name, err)
			return
		}
	}
	// Re-assert the eval knobs in memory (OverrideAgentModel may rewrite the agent).
	c := config.Get()
	ca := c.Agents[config.AgentCoder]
	ac := true
	ca.AutoCompact = &ac
	ca.AutoCompactThreshold = threshold
	ca.ContextWindowOverride = window
	ca.ContextStrategy = strategy
	c.Agents[config.AgentCoder] = ca
	if got := config.ResolveContextStrategy(c.ContextStrategy, c.Agents[config.AgentCoder]); got != strategy {
		fail("strategy resolve mismatch: want %s got %s", strategy, got)
		return
	}

	var conn *sql.DB
	conn, err = db.Connect()
	if err != nil {
		t.Fatalf("db.Connect: %v", err)
	}
	if p, _ := db.DBPath(); !strings.HasPrefix(p, root) {
		t.Fatalf("isolation failure: db path %s outside %s", p, root)
	}
	a, err := app.New(ctx, conn, app.AppOptions{DBQuerier: db.New(conn), SkipStartupIndexing: true, SkipLSP: true, SkipMesnadaServer: true, StartupMode: "eval"})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	defer a.Shutdown()
	agent.SetNonInteractiveMode(true)
	a.Permissions.SetGlobalAutoApprove(true)

	sess, err := a.Sessions.Create(ctx, "recall eval")
	if err != nil {
		t.Fatal(err)
	}
	a.Permissions.AutoApproveSession(sess.ID)

	// Event collector: compactions and tool calls.
	evCtx, evCancel := context.WithCancel(ctx)
	defer evCancel()
	events := a.CoderAgent.Subscribe(evCtx)
	var compactions, toolCalls int // compactions counts Summarize-done events (manual /compact only)
	var shCalls int
	go func() {
		for pev := range events {
			ev := pev.Payload
			switch ev.Type {
			case agent.AgentEventTypeSummarize:
				if ev.Done {
					compactions++
				}
			case agent.AgentEventTypeToolCall:
				toolCalls++
				if ev.ToolCall != nil && ev.ToolCall.Name == "session_history" {
					shCalls++
				}
			}
		}
	}()

	// Boundary poller: every distinct SummaryMessageID is one compaction (the
	// Summarize "done" event is not emitted for automatic compaction).
	var bmu sync.Mutex
	seen := map[string]bool{}
	boundaries := func() int { bmu.Lock(); defer bmu.Unlock(); return len(seen) }
	go func() {
		tk := time.NewTicker(100 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-evCtx.Done():
				return
			case <-tk.C:
				if s, err := a.Sessions.Get(ctx, sess.ID); err == nil && s.SummaryMessageID != "" {
					bmu.Lock()
					seen[s.SummaryMessageID] = true
					bmu.Unlock()
				}
			}
		}
	}()

	runTurn := func(name, prompt string) (string, error) {
		t0 := time.Now()
		c0 := boundaries()
		var reply string
		var lastErr error
		retries := 0
		for attempt := 0; attempt < 4; attempt++ {
			done, err := a.CoderAgent.Run(ctx, sess.ID, prompt)
			if err == nil {
				var last agent.AgentEvent
				for ev := range done {
					last = ev
				}
				err = last.Error
				if err == nil {
					reply = last.Message.Content().String()
				}
			}
			lastErr = err
			if err == nil {
				break
			}
			low := strings.ToLower(err.Error())
			if strings.Contains(low, "429") || strings.Contains(low, "rate") || strings.Contains(low, "overloaded") || strings.Contains(low, "503") {
				retries++
				time.Sleep(time.Duration(20*(attempt+1)) * time.Second)
				continue
			}
			break
		}
		s, _ := a.Sessions.Get(ctx, sess.ID)
		time.Sleep(300 * time.Millisecond) // let the event goroutine drain
		res.Turns = append(res.Turns, TurnRecord{Name: name, Seconds: time.Since(t0).Seconds(), PromptTok: s.PromptTokens, ComplTok: s.CompletionTokens, Compacted: boundaries() - c0, Retries: retries, ReplyChars: len(reply)})
		t.Logf("turn %-10s %5.1fs prompt=%d compl=%d compactions+%d summaryID=%q retries=%d reply=%.80q", name, time.Since(t0).Seconds(), s.PromptTokens, s.CompletionTokens, boundaries()-c0, s.SummaryMessageID, retries, reply)
		return reply, lastErr
	}

	for i, p := range setupTurns() {
		if _, err := runTurn(fmt.Sprintf("setup%d", i+1), p); err != nil {
			fail("setup turn %d: %v", i+1, err)
			return
		}
	}
	// Fillers until at least one compaction boundary exists (cap at shardCount),
	// then two more so the boundary has settled and a real tail exists.
	extra := -1
	// Every shard a question may ask about must have been read: the hard
	// questions go up to shard 5, so read at least 6 shards.
	minFillers := 6
	fmt.Sscanf(os.Getenv("RECALL_MIN_FILLERS"), "%d", &minFillers)
	wantCompactions := 2
	fmt.Sscanf(os.Getenv("RECALL_MIN_COMPACTIONS"), "%d", &wantCompactions)
	for n := 1; n <= shardCount; n++ {
		if _, err := runTurn(fmt.Sprintf("filler%d", n), fillerTurn(n)); err != nil {
			fail("filler %d: %v", n, err)
			return
		}
		res.FillerTurns = n
		if boundaries() >= wantCompactions && extra < 0 {
			extra = 0
		} else if extra >= 0 {
			extra++
		}
		if extra >= 1 && n >= minFillers {
			break
		}
	}
	res.Compactions = boundaries()
	if boundaries() == 0 {
		res.Notes = append(res.Notes, "no compaction happened before the recall prompt: cell invalid")
	}
	shBefore := shCalls
	qs := questions()
	reply, err := runTurn("recall", recallPrompt(qs))
	if err != nil {
		fail("recall turn: %v", err)
		return
	}
	res.RawReply = reply
	res.Compactions = boundaries()
	res.SessionHistory = shCalls
	res.SHCallsInRecall = shCalls - shBefore
	res.ToolCalls = toolCalls
	res.Valid = boundaries() > 0

	// Count distinct boundary messages and session_history calls from storage too.
	msgs, _ := a.Messages.List(ctx, sess.ID)
	shStored := 0
	byID := map[string]string{}
	for _, m := range msgs {
		for _, p := range m.Parts {
			if tr, ok := p.(message.ToolResult); ok {
				byID[tr.ToolCallID] = tr.Content
			}
		}
	}
	if fs, err := a.Sessions.Get(ctx, sess.ID); err == nil {
		for _, m := range msgs {
			if m.ID == fs.SummaryMessageID {
				res.LastBoundary = m.Content().Text
				if len(res.LastBoundary) > 6000 {
					res.LastBoundary = res.LastBoundary[:6000] + "...[truncated]"
				}
			}
		}
	}
	for _, m := range msgs {
		for _, p := range m.Parts {
			if tc, ok := p.(message.ToolCall); ok && tc.Name == "session_history" {
				shStored++
				r := byID[tc.ID]
				if len(r) > 600 {
					r = r[:600] + "...[truncated]"
				}
				res.HistoryCalls = append(res.HistoryCalls, HistoryCall{Input: tc.Input, Result: r})
			}
		}
		if m.Role == message.Assistant && strings.HasPrefix(strings.TrimSpace(m.Content().Text), "Context checkpoint.") {
			res.SummaryIDs++
		}
	}
	if shStored != shCalls {
		res.Notes = append(res.Notes, fmt.Sprintf("session_history calls: events=%d stored=%d", shCalls, shStored))
		if shStored > res.SessionHistory {
			res.SessionHistory = shStored
		}
	}

	if srch := sessionhistory.Default(); srch != nil {
		for n := 1; n <= res.FillerTurns; n++ {
			mk := shardMarker(n)
			row := AuditRow{Marker: mk}
			for _, m := range msgs {
				for _, p := range m.Parts {
					if tr, ok := p.(message.ToolResult); ok && strings.Contains(tr.Content, mk) {
						row.Stored = true
						row.StoredChars = len(tr.Content)
					}
				}
			}
			hits, _ := srch.Search(ctx, sess.ID, mk, sessionhistory.SearchOptions{Roles: []string{"tool"}, Limit: 20})
			row.Found = len(hits) > 0
			hits, _ = srch.Search(ctx, sess.ID, fmt.Sprintf("CANARY-%02d", n), sessionhistory.SearchOptions{Roles: []string{"tool"}, Limit: 20})
			for _, h := range hits {
				if strings.Contains(h.Snippet, mk) {
					row.FoundByCode = true
				}
			}
			res.IndexAudit = append(res.IndexAudit, row)
		}
	}
	res.Answers = parseAnswers(reply)
	for _, q := range qs {
		ans := res.Answers[q.ID]
		pass := ans != ""
		for _, e := range q.Expected {
			if !strings.Contains(strings.ToLower(ans), strings.ToLower(e)) {
				pass = false
			}
		}
		if pass {
			res.Correct++
		}
		res.Graded = append(res.Graded, Graded{ID: q.ID, Kind: q.Kind, Expected: q.Expected, Answer: ans, Pass: pass})
	}
	res.Total = len(qs)
	t.Logf("cell %s/%s: %d/%d compactions=%d session_history=%d", strategy, modelID, res.Correct, res.Total, res.Compactions, res.SessionHistory)
}

// parseAnswers extracts the JSON object from a reply (tolerating code fences
// and prose). Non-string values are rendered with %v.
func parseAnswers(reply string) map[string]string {
	out := map[string]string{}
	i, j := strings.Index(reply, "{"), strings.LastIndex(reply, "}")
	if i < 0 || j <= i {
		return out
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(reply[i:j+1]), &raw); err != nil {
		return out
	}
	for k, v := range raw {
		out[strings.ToLower(strings.TrimSpace(k))] = fmt.Sprintf("%v", v)
	}
	return out
}
