package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/digiogithub/pando/internal/llm/models"
	toolsPkg "github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
)

// Defaults for the optional context_management (context editing) request
// field. The feature is disabled unless a caller opts in via
// WithAnthropicContextManagement. Keep it off: the agent's provider-agnostic
// client-side tool-result clearing (internal/llm/agent/context_budget.go,
// config toolResultClearing) supersedes it, works on every provider, clears in
// prompt-cache-friendly batches and leaves a placeholder that points back to
// session_history / cache_read. Enabling both is harmless but redundant.
// Exception: on preserved-thinking models the agent switches to per-request
// server-side clearing (WithServerToolClearing, anthropic_context_editing.go)
// because client-side clearing edits the history.
const (
	defaultContextManagementTriggerFraction = 0.70
	defaultContextManagementKeepToolUses    = 5
	anthropicContextManagementBeta          = "context-management-2025-06-27"
	clearToolUsesEditType                   = "clear_tool_uses_20250919"
)

// defaultContextManagementExcludeTools lists tool names whose results must
// survive context clearing (memory / planning state the model relies on).
var defaultContextManagementExcludeTools = []string{
	"memory", "remember", "recall", "todo_write", "todowrite", "todo_read", "todoread", "update_plan", "kb_add_document", "memory_write",
}

// AnthropicContextManagement configures server-side context editing
// (clear_tool_uses_20250919). Zero numeric fields select the local defaults.
type AnthropicContextManagement struct {
	Enabled bool
	// TriggerTokens is the input-token count that starts clearing. When zero it
	// is TriggerFraction (default 0.70) of the model's context window.
	TriggerTokens   int64
	TriggerFraction float64
	// KeepToolUses is how many most recent tool uses stay intact (default 5).
	KeepToolUses int
	// ClearAtLeastTokens, when > 0, is the minimum number of tokens a clearing
	// pass must free (otherwise the pass is skipped, protecting the cache).
	ClearAtLeastTokens int64
	// ExcludeTools overrides the default list of tools that are never cleared.
	ExcludeTools []string
}

// WithAnthropicContextManagement enables/configures context editing.
func WithAnthropicContextManagement(cm AnthropicContextManagement) AnthropicOption {
	return func(options *anthropicOptions) {
		options.contextManagement = cm
	}
}

// WithAnthropicCacheTTL1h makes the stable cache breakpoints (last tool and
// system prompt) use the 1 hour TTL (cache_control {type:"ephemeral",
// ttl:"1h"}). The two message-tail breakpoints keep the default 5 minute TTL:
// they move every turn, so a 1h write there would pay 2x input instead of
// 1.25x for an entry that is superseded on the next request. Longer TTLs must
// precede shorter ones, which tools -> system -> messages satisfies. It routes
// requests through the beta Messages endpoint, whose SDK types carry the ttl
// field.
func WithAnthropicCacheTTL1h(enabled bool) AnthropicOption {
	return func(options *anthropicOptions) {
		options.cacheTTL1h = enabled
	}
}

// anthropicPlan is the resolved thinking/effort/sampling shape of a request.
type anthropicPlan struct {
	caps models.AnthropicCapabilities
	// thinkingActive reports whether the agent configuration asks for thinking.
	thinkingActive bool
	budget         int64
	// adaptive: send thinking {type:"adaptive"} instead of a manual budget.
	adaptive bool
	// effort is the output_config.effort value ("" = do not send).
	effort string
	// betweenTools: thinking is off in the configuration and the model turns
	// it off with thinking {type:"between_tools"} (Claude Sonnet 5.5).
	betweenTools bool
}

func (a *anthropicClient) plan() anthropicPlan {
	caps := models.AnthropicCapabilitiesFor(a.providerOptions.model.APIModel)
	budget := thinkingBudgetTokens(a.options.thinkingMode, a.options.reasoningEffort, a.providerOptions.maxTokens)
	p := anthropicPlan{caps: caps, budget: budget, thinkingActive: budget > 0}
	p.adaptive = caps.AdaptiveThinking
	if caps.EffortParam && (p.thinkingActive || caps.ThinkingCannotBeDisabled) {
		p.effort = caps.ClampEffort(a.options.reasoningEffort)
	}
	// between_tools is rejected above effort high; keep adaptive there.
	if !p.thinkingActive && caps.BetweenToolsThinking && p.effort != "xhigh" && p.effort != "max" {
		p.betweenTools = true
	}
	if !p.adaptive && caps.MaxBudget > 0 && p.budget > caps.MaxBudget {
		p.budget = caps.MaxBudget
	}
	return p
}

// thinkingOn reports whether the request runs with thinking (and so should
// carry replayed thinking blocks).
func (p anthropicPlan) thinkingOn() bool {
	return p.thinkingActive || p.caps.ThinkingCannotBeDisabled
}

// isAdaptiveThinkingModel reports whether the model takes thinking
// {type:"adaptive"} instead of a manual token budget.
func isAdaptiveThinkingModel(apiModel string) bool {
	return models.AnthropicCapabilitiesFor(apiModel).AdaptiveThinking
}

func (a *anthropicClient) contextManagementBody(p anthropicPlan) map[string]any {
	cm := a.options.contextManagement
	if !cm.Enabled || !p.caps.ContextManagement || a.options.useBedrock {
		return nil
	}
	edit := map[string]any{"type": clearToolUsesEditType}
	trigger := cm.TriggerTokens
	if trigger <= 0 {
		frac := cm.TriggerFraction
		if frac <= 0 || frac >= 1 {
			frac = defaultContextManagementTriggerFraction
		}
		if cw := a.providerOptions.model.ContextWindow; cw > 0 {
			trigger = int64(float64(cw) * frac)
		}
	}
	if trigger > 0 {
		edit["trigger"] = map[string]any{"type": "input_tokens", "value": trigger}
	}
	keep := cm.KeepToolUses
	if keep <= 0 {
		keep = defaultContextManagementKeepToolUses
	}
	edit["keep"] = map[string]any{"type": "tool_uses", "value": keep}
	if cm.ClearAtLeastTokens > 0 {
		edit["clear_at_least"] = map[string]any{"type": "input_tokens", "value": cm.ClearAtLeastTokens}
	}
	exclude := cm.ExcludeTools
	if len(exclude) == 0 {
		exclude = defaultContextManagementExcludeTools
	}
	edit["exclude_tools"] = exclude
	return map[string]any{"edits": []any{edit}}
}

// thinkingRequestOptions returns the raw JSON overrides for fields the SDK
// param structs cannot express: adaptive thinking, output_config.effort and
// the account-level context_management. The request paths use requestOptions
// (anthropic_context_editing.go), which also handles per-request context
// editing and builds a single anthropic-beta header.
func (a *anthropicClient) thinkingRequestOptions() []option.RequestOption {
	p := a.plan()
	opts := a.thinkingJSONOptions(p)
	if cm := a.contextManagementBody(p); cm != nil {
		opts = append(opts, option.WithJSONSet("context_management", cm))
		// The client-level list no longer carries the context-management flag;
		// requestBetaHeader adds it because context management is enabled here.
		opts = append(opts, option.WithHeader("anthropic-beta", a.requestBetaHeader()))
	}
	return opts
}

// thinkingJSONOptions returns the thinking and effort overrides of plan p.
func (a *anthropicClient) thinkingJSONOptions(p anthropicPlan) []option.RequestOption {
	var opts []option.RequestOption
	if p.adaptive && p.thinkingActive {
		// "summarized" keeps reasoning visible: the default on Claude 5 / 4.7+
		// is "omitted" (empty thinking text). Pando does not send the
		// redact-thinking beta, which would turn these summaries into
		// redacted_thinking stubs (see anthropicBaseBetaHeader).
		opts = append(opts, option.WithJSONSet("thinking", map[string]any{
			"type":    "adaptive",
			"display": "summarized",
		}))
	}
	if p.betweenTools {
		// The only accepted shape: any other field next to it is a 400.
		opts = append(opts, option.WithJSONSet("thinking", map[string]any{"type": "between_tools"}))
	}
	if p.effort != "" {
		opts = append(opts, option.WithJSONSet("output_config.effort", p.effort))
	}
	return opts
}

// requestBetaHeader returns the full anthropic-beta header value for a request:
// the client-level list plus extra flags, de-duplicated.
func (a *anthropicClient) requestBetaHeader(extra ...string) string {
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for _, v := range strings.Split(a.betaHeader, ",") {
		add(v)
	}
	if a.options.contextManagement.Enabled && a.plan().caps.ContextManagement && !a.options.useBedrock {
		add(anthropicContextManagementBeta)
	}
	for _, v := range extra {
		add(v)
	}
	return strings.Join(out, ",")
}

// ---- thinking replay ------------------------------------------------------

const thinkingPayloadMagic = `{"anthropic_thinking":`

type replayBlock struct {
	Type      string `json:"t"` // "thinking" | "redacted"
	Thinking  string `json:"thinking,omitempty"`
	Signature string `json:"sig,omitempty"`
	Data      string `json:"data,omitempty"`
	// At is the ordinal of the tool_use block this block preceded in the
	// original assistant turn (0 = before the first tool call). AfterText is
	// set when the turn's text block had already started. Together they let
	// the replay put interleaved thinking back where the model emitted it.
	At        int  `json:"at,omitempty"`
	AfterText bool `json:"after_text,omitempty"`
}

type thinkingPayload struct {
	V      int           `json:"anthropic_thinking"`
	Model  string        `json:"model"`
	Blocks []replayBlock `json:"blocks"`
	// Raw is the verbatim content of a turn that contains server tool blocks
	// (see anthropic_server_tools.go); empty for every other turn.
	Raw []json.RawMessage `json:"raw,omitempty"`
}

// encodeThinkingPayload serialises the thinking blocks that preceded a tool
// call. Blocks without a usable signature are dropped (an empty or truncated
// signature makes the API reject the whole request).
func encodeThinkingPayload(model string, blocks []replayBlock) []byte {
	var keep []replayBlock
	for _, b := range blocks {
		switch b.Type {
		case "thinking":
			if b.Signature != "" {
				keep = append(keep, b)
			}
		case "redacted":
			if b.Data != "" {
				keep = append(keep, b)
			}
		}
	}
	if len(keep) == 0 {
		return nil
	}
	raw, err := json.Marshal(thinkingPayload{V: 1, Model: model, Blocks: keep})
	if err != nil {
		return nil
	}
	return raw
}

func decodeThinkingPayload(raw []byte) (thinkingPayload, bool) {
	if !strings.HasPrefix(string(raw), thinkingPayloadMagic) {
		return thinkingPayload{}, false
	}
	var p thinkingPayload
	if err := json.Unmarshal(raw, &p); err != nil || (len(p.Blocks) == 0 && len(p.Raw) == 0) {
		return thinkingPayload{}, false
	}
	return p, true
}

// thinkingBlocksBeforeTool extracts the thinking blocks that precede the tool
// use with the given id in an accumulated response. It returns nil when the
// tool use is not the first one of the message (only the first carries them).
func thinkingBlocksBeforeTool(msg anthropic.Message, toolID string) []replayBlock {
	var blocks []replayBlock
	for _, block := range msg.Content {
		switch v := block.AsAny().(type) {
		case anthropic.ThinkingBlock:
			blocks = append(blocks, replayBlock{Type: "thinking", Thinking: v.Thinking, Signature: v.Signature})
		case anthropic.RedactedThinkingBlock:
			blocks = append(blocks, replayBlock{Type: "redacted", Data: v.Data})
		case anthropic.ToolUseBlock:
			if toolID == "" || v.ID == toolID {
				return blocks
			}
			return nil
		}
	}
	return nil
}

func thinkingBlocksBeforeToolBeta(msg anthropic.BetaMessage, toolID string) []replayBlock {
	var blocks []replayBlock
	for _, block := range msg.Content {
		switch v := block.AsAny().(type) {
		case anthropic.BetaThinkingBlock:
			blocks = append(blocks, replayBlock{Type: "thinking", Thinking: v.Thinking, Signature: v.Signature})
		case anthropic.BetaRedactedThinkingBlock:
			blocks = append(blocks, replayBlock{Type: "redacted", Data: v.Data})
		case anthropic.BetaToolUseBlock:
			if toolID == "" || v.ID == toolID {
				return blocks
			}
			return nil
		}
	}
	return nil
}

// turnTracker records where thinking blocks sit relative to the text and
// tool_use blocks of one assistant response.
type turnTracker struct {
	blocks  []replayBlock
	tools   int
	sawText bool
}

func (t *turnTracker) thinking(b replayBlock) {
	b.At, b.AfterText = t.tools, t.sawText
	t.blocks = append(t.blocks, b)
}

// thinkingBlocksOfTurn returns every thinking/redacted_thinking block of the
// response, including the interleaved ones that follow a tool_use, tagged with
// their original position (see replayBlock.At). Anthropic requires all the
// thinking blocks of an in-flight tool-use turn to be passed back unchanged and
// in order (platform docs "Thinking > Preserving thinking blocks" and
// claude-api shared/model-migration.md, "preserved thinking").
func thinkingBlocksOfTurn(msg anthropic.Message) []replayBlock {
	var t turnTracker
	for _, block := range msg.Content {
		switch v := block.AsAny().(type) {
		case anthropic.ThinkingBlock:
			t.thinking(replayBlock{Type: "thinking", Thinking: v.Thinking, Signature: v.Signature})
		case anthropic.RedactedThinkingBlock:
			t.thinking(replayBlock{Type: "redacted", Data: v.Data})
		case anthropic.TextBlock:
			t.sawText = true
		case anthropic.ToolUseBlock:
			t.tools++
		}
	}
	return t.blocks
}

func thinkingBlocksOfTurnBeta(msg anthropic.BetaMessage) []replayBlock {
	var t turnTracker
	for _, block := range msg.Content {
		switch v := block.AsAny().(type) {
		case anthropic.BetaThinkingBlock:
			t.thinking(replayBlock{Type: "thinking", Thinking: v.Thinking, Signature: v.Signature})
		case anthropic.BetaRedactedThinkingBlock:
			t.thinking(replayBlock{Type: "redacted", Data: v.Data})
		case anthropic.BetaTextBlock:
			t.sawText = true
		case anthropic.BetaToolUseBlock:
			t.tools++
		}
	}
	return t.blocks
}

// assistantPart is one slot of a rebuilt assistant message.
type assistantPart struct {
	kind  byte // 'T' thinking, 'X' text, 'U' tool_use
	index int  // replay block index for 'T', tool call index for 'U'
}

// assistantPartOrder lays out an assistant message as the model emitted it:
// leading thinking, the text, then for every tool call its preceding thinking
// followed by the tool_use, and any trailing thinking. Blocks stored without
// positions (older payloads) all land in the leading slot, as before.
func assistantPartOrder(rb []replayBlock, hasText bool, nTools int) []assistantPart {
	var head []assistantPart
	groups := make([][]assistantPart, nTools+1) // groups[k] precedes tool k; groups[nTools] trails
	for i, b := range rb {
		after := b.AfterText && hasText
		at := min(b.At, nTools)
		if at == 0 && !after {
			head = append(head, assistantPart{'T', i})
			continue
		}
		groups[at] = append(groups[at], assistantPart{'T', i})
	}
	out := head
	if hasText {
		out = append(out, assistantPart{'X', 0})
	}
	for k := 0; k < nTools; k++ {
		out = append(out, groups[k]...)
		out = append(out, assistantPart{'U', k})
	}
	if nTools == 0 {
		out = append(out, groups[0]...)
	} else {
		out = append(out, groups[nTools]...)
	}
	return out
}

// replayBlocksFor returns the thinking blocks to prepend to an assistant
// message, or nil when none are stored, the message was cut off by max_tokens
// (possibly truncated signature) or they were produced by another model.
func (a *anthropicClient) replayBlocksFor(msg message.Message) []replayBlock {
	if msg.FinishReason() == message.FinishReasonMaxTokens || thinkingDropped(msg.ID) {
		return nil
	}
	for _, tc := range msg.ToolCalls() {
		p, ok := decodeThinkingPayload(tc.ThoughtSignature)
		if !ok {
			continue
		}
		if !strings.EqualFold(p.Model, a.providerOptions.model.APIModel) {
			return nil
		}
		var out []replayBlock
		for _, b := range p.Blocks {
			if (b.Type == "thinking" && b.Signature != "") || (b.Type == "redacted" && b.Data != "") {
				out = append(out, b)
			}
		}
		return out
	}
	return nil
}

// attachThinking stores the payload on the first tool call so it is persisted
// with the assistant message (message.ToolCall.ThoughtSignature).
func attachThinking(calls []message.ToolCall, payload []byte) {
	if len(payload) > 0 && len(calls) > 0 {
		calls[0].ThoughtSignature = payload
	}
}

// thinkingReplayErrorRe matches the 400s the API returns when a replayed
// thinking block is invalid or the history-editing (preserved thinking) check
// fails.
var thinkingReplayErrorRe = regexp.MustCompile(`(?i)(invalid[^"]{0,40}signature|signature[^"]{0,60}(invalid|verif|not valid)|thinking[^"]{0,80}(prefix|mismatch|cannot be modified|modified|invalid|could not be verified)|prefix[ _-]?mismatch)`)

func isThinkingReplayError(err error) bool {
	var apierr *anthropic.Error
	if !errors.As(err, &apierr) || apierr.StatusCode != 400 {
		return false
	}
	return thinkingReplayErrorRe.MatchString(apierr.Error())
}

// ---- append-only history tracking (preserved thinking) -------------------

func messageFingerprint(m message.Message) string {
	h := sha256.New()
	h.Write([]byte(string(m.Role) + "\x00" + m.ID + "\x00" + m.Content().String()))
	for _, tc := range m.ToolCalls() {
		h.Write([]byte("\x00c" + tc.ID + tc.Name + tc.Input))
	}
	for _, tr := range m.ToolResults() {
		h.Write([]byte("\x00r" + tr.ToolCallID + tr.Content))
	}
	return hex.EncodeToString(h.Sum(nil)[:12])
}

// historyAppendOnly records the request's message fingerprints for the
// session and reports whether they extend the previous request's history
// unchanged. The first request seen for a session counts as append-only.
func (a *anthropicClient) historyAppendOnly(ctx context.Context, messages []message.Message) bool {
	key, _ := ctx.Value(toolsPkg.SessionIDContextKey).(string)
	cur := make([]string, len(messages))
	for i, m := range messages {
		cur[i] = messageFingerprint(m)
	}
	a.historyMu.Lock()
	defer a.historyMu.Unlock()
	if a.lastHistory == nil {
		a.lastHistory = map[string][]string{}
	}
	prev := a.lastHistory[key]
	a.lastHistory[key] = cur
	if len(prev) == 0 {
		return true
	}
	if len(cur) < len(prev) {
		return false
	}
	for i := range prev {
		if prev[i] != cur[i] {
			return false
		}
	}
	return true
}

// shouldReplayThinking decides whether this request carries replayed thinking
// blocks. Models with the history-editing check only get them when the
// history is append-only relative to the previous request.
func (a *anthropicClient) shouldReplayThinking(ctx context.Context, messages []message.Message) bool {
	p := a.plan()
	appendOnly := a.historyAppendOnly(ctx, messages)
	if !p.thinkingOn() {
		return false
	}
	if p.caps.PreservedThinking && !appendOnly {
		return false
	}
	return true
}

// replayMode says which assistant turns carry their stored thinking blocks.
//
// Rules (claude-api shared/model-migration.md "preserved thinking", Breaking
// change 3, and shared/preserved-thinking-migration/causes.md "keep list"):
// removing a leading run of thinking blocks (oldest first), a trailing run, or
// all of them keeps the remaining blocks valid; removing a block from the
// middle does not. An assistant turn whose tool_use still awaits its
// tool_result (the in-flight tool loop) should keep its thinking: with thinking
// enabled the API can reject that turn without it ("Expected thinking or
// redacted_thinking, but found tool_use"). So the degradation order is
// all -> in-flight turn only -> nothing, never "drop everything at once".
type replayMode int

const (
	// replayNone strips every thinking block.
	replayNone replayMode = iota
	// replayInFlight keeps the thinking of the assistant messages after the
	// last user message (the running tool loop) and strips the older ones: a
	// leading run, so the kept suffix stays valid.
	replayInFlight
	// replayAll replays everything that is stored.
	replayAll
)

// degraded returns the next, more conservative mode used after the API
// rejected replayed thinking.
func (m replayMode) degraded() replayMode {
	if m == replayAll {
		return replayInFlight
	}
	return replayNone
}

// degradeReplay steps the replay mode down until the rebuilt request carries
// fewer thinking blocks than before (a step that changes nothing would only
// repeat the rejected request). build converts the history for a mode and
// reports how many thinking blocks the result carries.
func degradeReplay[T any](mode replayMode, have int, build func(replayMode) ([]T, int)) (replayMode, []T) {
	for {
		mode = mode.degraded()
		msgs, n := build(mode)
		if n < have || mode == replayNone {
			return mode, msgs
		}
	}
}

// thinkingReplayMode is the replay mode for a new request: everything when the
// history is safe to replay, otherwise only the in-flight tool-loop turn (kept
// so thinking-enabled requests do not 400), and nothing when thinking is off.
func (a *anthropicClient) thinkingReplayMode(ctx context.Context, messages []message.Message) replayMode {
	if a.shouldReplayThinking(ctx, messages) {
		return replayAll
	}
	if a.plan().thinkingOn() {
		pinThinkingDrops(messages, replayInFlight)
		return replayInFlight
	}
	return replayNone
}

// droppedThinking records the assistant messages (by id) whose thinking
// blocks a request left out because the history was edited or the API
// rejected them. Once a leading run of thinking blocks has been left out it
// must stay out: putting the blocks back on the next append-only request
// (replayInFlight, then replayAll again) re-inserts blocks bound to an older
// prefix in the middle of the history, which restarts the prompt cache and,
// on preserved-thinking models, fails the history-editing check (400 or
// silent drops). Message ids are unique, so the set is process-wide and
// survives provider client re-creation.
var droppedThinking sync.Map // message id -> struct{}

func thinkingDropped(id string) bool {
	if id == "" {
		return false
	}
	_, ok := droppedThinking.Load(id)
	return ok
}

// pinThinkingDrops records the assistant turns whose thinking mode leaves
// out: the turns up to the last user message for replayInFlight, every turn
// for replayNone. replayAll pins nothing.
func pinThinkingDrops(messages []message.Message, mode replayMode) {
	if mode == replayAll {
		return
	}
	start := inFlightStart(messages)
	for i, m := range messages {
		if m.Role != message.Assistant || m.ID == "" {
			continue
		}
		if mode == replayNone || i <= start {
			droppedThinking.Store(m.ID, struct{}{})
		}
	}
}

// inFlightStart returns the index after which assistant messages belong to the
// running tool-use turn (everything after the last user message).
func inFlightStart(messages []message.Message) int {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == message.User {
			return i
		}
	}
	return -1
}

// replayBlocksForMode returns the thinking blocks to replay for messages[i].
func (a *anthropicClient) replayBlocksForMode(messages []message.Message, i int, mode replayMode) []replayBlock {
	switch mode {
	case replayAll:
	case replayInFlight:
		if i <= inFlightStart(messages) {
			return nil
		}
	default:
		return nil
	}
	return a.replayBlocksFor(messages[i])
}

// ---- cache breakpoints ---------------------------------------------------

func (a *anthropicClient) cacheParam() anthropic.CacheControlEphemeralParam {
	return anthropic.CacheControlEphemeralParam{Type: "ephemeral"}
}

// betaCacheParam is the breakpoint for the stable prefix (last tool, system
// prompt): 1 hour TTL when cacheTTL1h is set.
func (a *anthropicClient) betaCacheParam() anthropic.BetaCacheControlEphemeralParam {
	c := anthropic.BetaCacheControlEphemeralParam{Type: "ephemeral"}
	if a.options.cacheTTL1h {
		c.TTL = anthropic.BetaCacheControlEphemeralTTLTTL1h
	}
	return c
}

// betaTailCacheParam is the breakpoint for the moving message tail: always the
// default 5 minute TTL (see WithAnthropicCacheTTL1h).
func (a *anthropicClient) betaTailCacheParam() anthropic.BetaCacheControlEphemeralParam {
	return anthropic.BetaCacheControlEphemeralParam{Type: "ephemeral"}
}

// tailCacheMessageIndexes returns the indexes of the last two user-role
// messages. Together with the system block and the last tool they make up the
// four allowed breakpoints; user messages are chosen because their last block
// (text, image or tool_result) always accepts cache_control.
func tailCacheMessageIndexes(roles []string) []int {
	var idx []int
	for i := len(roles) - 1; i >= 0 && len(idx) < 2; i-- {
		if roles[i] == "user" {
			idx = append(idx, i)
		}
	}
	return idx
}

func (a *anthropicClient) markTailCache(msgs []anthropic.MessageParam) {
	if a.options.disableCache {
		return
	}
	roles := make([]string, len(msgs))
	for i, m := range msgs {
		roles[i] = string(m.Role)
	}
	for _, i := range tailCacheMessageIndexes(roles) {
		content := msgs[i].Content
		if len(content) == 0 {
			continue
		}
		cc := a.cacheParam()
		switch last := &content[len(content)-1]; {
		case last.OfText != nil:
			last.OfText.CacheControl = cc
		case last.OfImage != nil:
			last.OfImage.CacheControl = cc
		case last.OfToolResult != nil:
			last.OfToolResult.CacheControl = cc
		case last.OfToolUse != nil:
			last.OfToolUse.CacheControl = cc
		case last.OfDocument != nil:
			last.OfDocument.CacheControl = cc
		}
	}
}

func (a *anthropicClient) markTailCacheBeta(msgs []anthropic.BetaMessageParam) {
	if a.options.disableCache {
		return
	}
	roles := make([]string, len(msgs))
	for i, m := range msgs {
		roles[i] = string(m.Role)
	}
	for _, i := range tailCacheMessageIndexes(roles) {
		content := msgs[i].Content
		if len(content) == 0 {
			continue
		}
		cc := a.betaTailCacheParam()
		switch last := &content[len(content)-1]; {
		case last.OfText != nil:
			last.OfText.CacheControl = cc
		case last.OfImage != nil:
			last.OfImage.CacheControl = cc
		case last.OfToolResult != nil:
			last.OfToolResult.CacheControl = cc
		case last.OfToolUse != nil:
			last.OfToolUse.CacheControl = cc
		case last.OfDocument != nil:
			last.OfDocument.CacheControl = cc
		}
	}
}

// continuePrefill is appended when a request would end with an assistant
// message on a model that rejects prefill.
const continuePrefill = "Continue."
