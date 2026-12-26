package agent

import (
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/message"
)

// Working-context budget and client-side tool-result clearing.
//
// Auto-compaction fires at a fraction of the model window, which on a
// 1M-token model lets the context grow to ~850k tokens before anything is
// freed. contextBudgetTokens caps that: the trigger is
// min(autoCompactThreshold x available window, budget).
//
// Below the trigger, old large tool results are replaced in the OUTGOING
// request (never in the stored messages) by a short placeholder that tells the
// model how to recover them. Clearing is provider-agnostic and supersedes the
// Anthropic-only server-side clear_tool_uses edit, which stays off by default,
// except on providers that need an append-only history (Claude models with
// preserved thinking): there the history is sent unchanged and the provider
// clears server-side with the same thresholds (native_tool_search.go,
// prepareProviderRequest).
//
// Prompt-cache friendliness: a batch fires only when the estimated context
// passes toolClearTriggerFraction of the trigger and then clears enough to drop
// to toolClearTargetFraction, so the request prefix changes rarely. Cleared
// tool-call ids are remembered per session, so every later request renders the
// same placeholders and produces identical bytes until the next batch.

const (
	// defaultAutoCompactThreshold mirrors compactionTrigger's default.
	defaultAutoCompactThreshold = 0.85

	toolClearTriggerFraction = 0.60
	toolClearTargetFraction  = 0.40
	// toolClearKeepRecent is how many of the most recent tool results are
	// never cleared.
	toolClearKeepRecent = 8
	// toolClearMinBytes: smaller results are never cleared (the placeholder
	// would save almost nothing).
	toolClearMinBytes = 2048
	// toolClearArgsChars caps the tool arguments echoed in the placeholder.
	toolClearArgsChars = 100
	// imageTokenEstimate is the rough cost of one image block.
	imageTokenEstimate = 1500
)

// toolClearExcluded lists tools whose results hold state the model relies on
// (memory, plans, todos): they are never cleared. Same set as the Anthropic
// clear_tool_uses default exclusion list.
var toolClearExcluded = map[string]bool{
	"memory": true, "remember": true, "recall": true, "todo_write": true, "todowrite": true,
	"todo_read": true, "todoread": true, "update_plan": true, "kb_add_document": true,
	"memory_write": true,
}

// workingContextLimit returns the compaction trigger in tokens:
// min(available x threshold, budget); budget <= 0 means no absolute cap.
func workingContextLimit(available int64, threshold float64, budget int64) int64 {
	if threshold <= 0 {
		threshold = defaultAutoCompactThreshold
	}
	at := int64(float64(available) * threshold)
	if budget > 0 && (at <= 0 || budget < at) {
		return budget
	}
	return at
}

// contextBudgetTokens returns the agent's absolute working-context cap, 0 when
// disabled.
func (a *agent) contextBudgetTokens() int64 {
	cfg := config.Get()
	agentCfg, _ := agentConfig(a.agentName)
	var global *int64
	if cfg != nil {
		global = cfg.ContextBudgetTokens
	}
	return config.ResolveContextBudgetTokens(global, agentCfg)
}

// toolResultClearingEnabled reports whether client-side clearing is on.
func (a *agent) toolResultClearingEnabled() bool {
	cfg := config.Get()
	agentCfg, _ := agentConfig(a.agentName)
	var global *bool
	if cfg != nil {
		global = cfg.ToolResultClearing
	}
	return config.ResolveToolResultClearing(global, agentCfg)
}

// autoCompactThresholdFor returns the agent's auto-compact fraction.
func autoCompactThresholdFor(agentCfg config.Agent) float64 {
	if agentCfg.AutoCompactThreshold > 0 {
		return agentCfg.AutoCompactThreshold
	}
	return defaultAutoCompactThreshold
}

// workingWindowTokens is the window that window-relative sizes (the recall
// tail) are computed against: the real window, shrunk so that the budget is
// its autoCompactThreshold share. Without it a 1M model would keep a 150k
// verbatim tail under a 200k trigger and compact again almost at once.
func (a *agent) workingWindowTokens() int64 {
	window := a.contextWindowTokens()
	budget := a.contextBudgetTokens()
	if budget <= 0 {
		return window
	}
	agentCfg, _ := agentConfig(a.agentName)
	capped := int64(float64(budget) / autoCompactThresholdFor(agentCfg))
	if window <= 0 || capped < window {
		return capped
	}
	return window
}

// requestContextLimit is the compaction trigger used to size clearing for a
// request served by a model with the given window (independent of whether
// auto-compaction is on: clearing is useful either way).
func (a *agent) requestContextLimit(window int64) int64 {
	if window <= 0 {
		return 0
	}
	agentCfg, _ := agentConfig(a.agentName)
	available := window - (summaryOutputReservationTokens + summaryToolOverheadTokens)
	if available <= 0 {
		available = window
	}
	return workingContextLimit(available, autoCompactThresholdFor(agentCfg), a.contextBudgetTokens())
}

// ---- per-session clearing state ----

type toolClearState struct {
	mu      sync.Mutex
	cleared map[string]struct{} // tool call ids
	// lastPost is the estimated context size right after the last batch
	// attempt (0 = none since the last compaction). A new batch needs growth
	// beyond it, so a batch that could not reach the target is not retried on
	// every step (each retry would rewrite the cached prefix for little gain).
	lastPost int64
	// lastSentEstimate is the message-token estimate of the last request; with
	// the provider's real input count it yields the fixed overhead (system
	// prompt, tool schemas) and the estimator's error.
	lastSentEstimate int64
}

var toolClearStates sync.Map // sessionID -> *toolClearState

func toolClearStateFor(sessionID string) *toolClearState {
	if v, ok := toolClearStates.Load(sessionID); ok {
		return v.(*toolClearState)
	}
	v, _ := toolClearStates.LoadOrStore(sessionID, &toolClearState{cleared: map[string]struct{}{}})
	return v.(*toolClearState)
}

// resetToolClearProgress is called after a compaction: the context shrank, so
// the growth requirement and the overhead calibration start over. Cleared ids
// are kept (a recall tail may still carry them; keeping their placeholders
// avoids re-expanding them).
func resetToolClearProgress(sessionID string) {
	if v, ok := toolClearStates.Load(sessionID); ok {
		st := v.(*toolClearState)
		st.mu.Lock()
		st.lastPost = 0
		st.lastSentEstimate = 0
		st.mu.Unlock()
	}
}

// toolClearParams are the inputs of one clearing pass.
type toolClearParams struct {
	limit       int64 // compaction trigger in tokens (0 = no clearing)
	lastPrompt  int64 // real input tokens of the previous request (0 = unknown)
	historyTool bool  // the agent can call session_history
	// onClear, when set, receives each result newly cleared by this pass,
	// after the state lock is released.
	onClear func(message.ToolResult)
}

// prepareRequestHistory returns the history to send for this request with
// cleared tool results replaced by placeholders. msgs is not modified.
func (a *agent) prepareRequestHistory(sessionID string, msgs []message.Message, window int64, lastPrompt int64) []message.Message {
	if !a.toolResultClearingEnabled() {
		return msgs
	}
	st := toolClearStateFor(sessionID)
	out, n := st.apply(msgs, toolClearParams{
		limit:       a.requestContextLimit(window),
		lastPrompt:  lastPrompt,
		historyTool: a.hasSessionHistoryTool(),
		onClear:     func(tr message.ToolResult) { forgetClearedNestedContext(sessionID, tr) },
	})
	if n > 0 {
		logging.Info("Cleared old tool results from the request context", "sessionID", sessionID, "cleared", n)
	}
	return out
}

type toolResultRef struct {
	msg, part int
}

// apply renders msgs with the cleared results, firing a new batch when the
// context passed the trigger. It returns the request history and the number
// of results cleared by this call.
func (st *toolClearState) apply(msgs []message.Message, p toolClearParams) ([]message.Message, int) {
	var newly []message.ToolResult
	if p.onClear != nil {
		defer func() {
			for _, tr := range newly {
				p.onClear(tr)
			}
		}()
	}
	st.mu.Lock()
	defer st.mu.Unlock()

	calls := map[string]message.ToolCall{}
	lastAssistant := -1
	var refs []toolResultRef
	for i := range msgs {
		if msgs[i].Role == message.Assistant {
			lastAssistant = i
			for _, tc := range msgs[i].ToolCalls() {
				calls[tc.ID] = tc
			}
		}
		for j, part := range msgs[i].Parts {
			if _, ok := part.(message.ToolResult); ok {
				refs = append(refs, toolResultRef{i, j})
			}
		}
	}

	render := func() []message.Message {
		if len(st.cleared) == 0 {
			return msgs
		}
		var out []message.Message
		copied := map[int]bool{}
		for _, r := range refs {
			tr := msgs[r.msg].Parts[r.part].(message.ToolResult)
			if _, ok := st.cleared[tr.ToolCallID]; !ok {
				continue
			}
			if out == nil {
				out = append([]message.Message(nil), msgs...)
			}
			if !copied[r.msg] {
				copied[r.msg] = true
				out[r.msg].Parts = append([]message.ContentPart(nil), msgs[r.msg].Parts...)
			}
			out[r.msg].Parts[r.part] = clearedToolResult(tr, calls[tr.ToolCallID], msgs[r.msg].ID, p.historyTool)
		}
		if out == nil {
			return msgs
		}
		return out
	}

	out := render()
	est := estimateRequestTokens(out)
	defer func() { st.lastSentEstimate = estimateRequestTokens(out) }()
	if p.limit <= 0 {
		return out, 0
	}
	overhead := int64(0)
	if p.lastPrompt > 0 && st.lastSentEstimate > 0 && p.lastPrompt > st.lastSentEstimate {
		overhead = p.lastPrompt - st.lastSentEstimate
		if overhead > p.limit/2 {
			overhead = p.limit / 2
		}
	}
	size := est + overhead
	trigger := int64(float64(p.limit) * toolClearTriggerFraction)
	target := int64(float64(p.limit) * toolClearTargetFraction)
	if size < trigger || (st.lastPost > 0 && size < st.lastPost+(trigger-target)) {
		return out, 0
	}

	// Candidates, oldest first: not in the latest step (results the model has
	// not answered yet), not among the most recent results, large enough and
	// not a state-holding tool.
	protectedFrom := len(refs) - toolClearKeepRecent
	added := 0
	for idx, r := range refs {
		if size <= target {
			break
		}
		if idx >= protectedFrom || r.msg > lastAssistant {
			break
		}
		tr := msgs[r.msg].Parts[r.part].(message.ToolResult)
		if _, done := st.cleared[tr.ToolCallID]; done || tr.ToolCallID == "" {
			continue
		}
		if toolClearExcluded[strings.ToLower(tr.Name)] || toolResultBytes(tr) < toolClearMinBytes {
			continue
		}
		ph := clearedToolResult(tr, calls[tr.ToolCallID], msgs[r.msg].ID, p.historyTool)
		saved := toolResultTokens(tr) - toolResultTokens(ph)
		if saved <= 0 {
			continue
		}
		st.cleared[tr.ToolCallID] = struct{}{}
		newly = append(newly, tr)
		size -= saved
		added++
	}
	st.lastPost = size
	if added > 0 {
		out = render()
	}
	return out, added
}

func toolResultBytes(tr message.ToolResult) int {
	return len(tr.Content) + len(tr.Images)*imageTokenEstimate*4
}

func toolResultTokens(tr message.ToolResult) int64 {
	return int64(len(tr.Content))/4 + int64(len(tr.Images))*imageTokenEstimate
}

// estimateRequestTokens is a rough message-token count that, unlike
// estimateMessagesTokens, includes tool results and images.
func estimateRequestTokens(msgs []message.Message) int64 {
	var n int64
	for _, m := range msgs {
		n += int64(len(m.Content().Text)) / 4
		for _, tc := range m.ToolCalls() {
			n += int64(len(tc.Input)) / 4
		}
		for _, tr := range m.ToolResults() {
			n += toolResultTokens(tr)
		}
	}
	return n
}

var (
	cacheIDPattern  = regexp.MustCompile(`cache_id: "([^"]+)"`)
	whitespaceRunRe = regexp.MustCompile(`\s+`)
)

// clearedToolResult returns tr with its content replaced by the recovery
// placeholder. It is a pure function of its inputs, so a cleared result
// renders to the same bytes on every request.
func clearedToolResult(tr message.ToolResult, call message.ToolCall, messageID string, historyTool bool) message.ToolResult {
	name := tr.Name
	if name == "" {
		name = call.Name
	}
	args := strings.TrimSpace(whitespaceRunRe.ReplaceAllString(call.Input, " "))
	if r := []rune(args); len(r) > toolClearArgsChars {
		args = string(r[:toolClearArgsChars]) + "…"
	}
	label := name
	if args != "" {
		label += " " + args
	}
	var recover []string
	if historyTool && messageID != "" {
		recover = append(recover, fmt.Sprintf("session_history(message_id=%q, full=true)", messageID))
	}
	if m := cacheIDPattern.FindStringSubmatch(tr.Content); m != nil {
		recover = append(recover, fmt.Sprintf("cache_read(cache_id=%q)", m[1]))
	}
	hint := "re-run the tool if you need it again"
	if len(recover) > 0 {
		hint = "recover with " + strings.Join(recover, " or ")
	}
	tr.Content = fmt.Sprintf("[tool result cleared to save context — %s; %s]", label, hint)
	tr.Images = nil
	return tr
}

// forgetClearedNestedContext drops the nested instruction files whose note was
// carried by a result that clearing just replaced by a placeholder, so the next
// touch of their subtree injects them again (nested_context.go).
func forgetClearedNestedContext(sessionID string, tr message.ToolResult) {
	cfg := config.Get()
	if cfg == nil || !cfg.NestedContextFilesEnabled() {
		return
	}
	if dropped := nestedCtx.forgetCleared(sessionID, tr.ToolCallID, tr.Content, cfg.WorkingDir); len(dropped) > 0 {
		logging.Debug("nested instruction notes cleared from context", "sessionID", sessionID, "toolCallID", tr.ToolCallID, "files", len(dropped))
	}
}
