package provider

// Provider-native ("server") tools for the Anthropic Messages API: web_search
// and web_fetch run on Anthropic's infrastructure and come back as content
// blocks of the same response (server_tool_use, web_search_tool_result,
// web_fetch_tool_result). Pando never executes them.
//
// Tool versions (platform docs "Web search tool" / "Web fetch tool" and the
// claude-api skill Server Tools table, checked 2026-12-23):
//   - Claude 4.6 and later: web_search_20260318 / web_fetch_20260318
//     (dynamic filtering + response_inclusion). Pando sends
//     allowed_callers:["direct"] so the model calls them directly: no
//     code-execution container to carry between requests, and the tools stay
//     eligible for ZDR.
//   - Claude 4.0-4.5: web_search_20250305 / web_fetch_20250910 (basic).
//
// History rules: search results carry encrypted_content and citations carry
// encrypted_index; both must be sent back exactly as received, so a turn that
// contains server blocks is stored verbatim (thinkingPayload.Raw, on the first
// tool call of the turn) and replayed block by block.
//
// Billing (Claude API): web search $10 per 1,000 searches plus tokens; web
// fetch has no extra charge. usage.server_tool_use.{web_search_requests,
// web_fetch_requests} report the counts.

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/packages/param"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/message"
)

// ServerToolCallType marks a message.ToolCall the provider executed itself
// (Anthropic server_tool_use, OpenAI web_search_call). The agent must not run
// it nor send a tool result for it; it is kept so the UI can show the call.
const ServerToolCallType = "server_tool_use"

// serverResultIDSuffix marks the carrier call of a server tool result whose
// server_tool_use arrived in an earlier response (pause_turn, or a search
// deferred behind client tool calls).
const serverResultIDSuffix = "#result"

// WebSearchCostPerRequest is the Claude API list price of one web search
// ($10 per 1,000). OpenAI's built-in web search is billed at a similar rate;
// it is used as an approximation there.
const WebSearchCostPerRequest = 0.01

// IsServerToolCall reports whether the provider executed the call itself.
func IsServerToolCall(tc message.ToolCall) bool {
	return tc.Type == ServerToolCallType
}

// ClientToolCalls returns the calls Pando must execute (server calls removed).
func ClientToolCalls(calls []message.ToolCall) []message.ToolCall {
	var out []message.ToolCall
	for _, c := range calls {
		if !IsServerToolCall(c) {
			out = append(out, c)
		}
	}
	return out
}

// ServerToolCost is the extra cost of the server tool calls in u.
func ServerToolCost(u TokenUsage) float64 {
	return float64(u.WebSearchRequests) * WebSearchCostPerRequest
}

// anthropicServerToolsSupported reports whether model is served by the
// first-party Anthropic client with a Claude 4.x / 5.x model (Bedrock has its
// own provider and gets no server tools).
func anthropicServerToolsSupported(model models.Model) bool {
	return model.Provider == models.ProviderAnthropic &&
		models.AnthropicCapabilitiesFor(model.APIModel).WebSearchToolType != ""
}

var nativeToolFilter atomic.Pointer[func(name string) bool]

// SetNativeToolFilter installs the check that keeps a provider's own search and
// fetch tools off when the host's tool policy removes Pando's tool of that name
// ("web_search", "fetch"). Nil removes it.
func SetNativeToolFilter(allowed func(name string) bool) {
	if allowed == nil {
		nativeToolFilter.Store(nil)
		return
	}
	nativeToolFilter.Store(&allowed)
}

// nativeServerTools is the configuration of the agent's native tools without
// those the filter rejects.
func nativeServerTools(agentName config.AgentName) config.NativeServerTools {
	n := config.NativeServerToolsForAgent(agentName)
	if allowed := nativeToolFilter.Load(); allowed != nil {
		n.WebSearch = n.WebSearch && (*allowed)("web_search")
		n.WebFetch = n.WebFetch && (*allowed)("fetch")
	}
	return n
}

// NativeWebSearchActive reports whether agentName's requests to model carry
// a provider-native web search tool, in which case Pando's own web_search is
// not advertised: two search tools make the model pick arbitrarily, double
// the cost, and the native one ranks better and returns citations. Pando's
// fetch stays (it reaches any URL, including local ones, which web_fetch
// refuses).
//
// It decides from the model alone: Anthropic Claude 4.x/5.x on the
// first-party API, or an OpenAI model that uses the Responses API. Prefer
// NativeWebSearchActiveFor when the provider instance is known: it also
// sees the endpoint (a custom OpenAI base URL never gets the Responses API).
func NativeWebSearchActive(agentName string, model models.Model) bool {
	n := nativeServerTools(config.AgentName(agentName))
	if !n.WebSearch {
		return false
	}
	return anthropicServerToolsSupported(model) ||
		(model.Provider == models.ProviderOpenAI && models.OpenAIModelUsesResponsesAPI(model.APIModel))
}

// nativeWebSearchReporter is implemented by provider clients (and the
// wrappers around them) that know whether their next request carries a
// provider-native web search tool.
type nativeWebSearchReporter interface {
	nativeWebSearchActive() bool
}

// NativeWebSearchActiveFor reports whether requests sent through p carry a
// provider-native web search tool. It asks the client itself when it can
// (Anthropic: first-party API + supported model; OpenAI: Responses API in use
// for this endpoint), and falls back to NativeWebSearchActive otherwise.
func NativeWebSearchActiveFor(p Provider, agentName string) bool {
	if p == nil {
		return false
	}
	if r, ok := p.(nativeWebSearchReporter); ok {
		return r.nativeWebSearchActive()
	}
	return NativeWebSearchActive(agentName, p.Model())
}

func (p *baseProvider[C]) nativeWebSearchActive() bool {
	if r, ok := any(p.client).(nativeWebSearchReporter); ok {
		return r.nativeWebSearchActive()
	}
	return false
}

func (ip *instrumentedProvider) nativeWebSearchActive() bool {
	return NativeWebSearchActiveFor(ip.inner, "")
}

func (a *anthropicClient) nativeWebSearchActive() bool {
	return a.nativeTools().WebSearch
}

// nativeTools returns the native server tool settings that apply to this
// client's requests, with unsupported tools switched off.
func (a *anthropicClient) nativeTools() config.NativeServerTools {
	if a.options.useBedrock {
		return config.NativeServerTools{}
	}
	n := nativeServerTools(config.AgentName(a.providerOptions.agent))
	caps := models.AnthropicCapabilitiesFor(a.providerOptions.model.APIModel)
	n.WebSearch = n.WebSearch && caps.WebSearchToolType != ""
	n.WebFetch = n.WebFetch && caps.WebFetchToolType != ""
	return n
}

// anthropicServerToolDefs builds the tools[] entries for the enabled native
// tools of apiModel.
func anthropicServerToolDefs(n config.NativeServerTools, apiModel string) []json.RawMessage {
	caps := models.AnthropicCapabilitiesFor(apiModel)
	var out []json.RawMessage
	add := func(typ, name string, fetch bool) {
		d := map[string]any{"type": typ, "name": name}
		if n.MaxUses > 0 {
			d["max_uses"] = n.MaxUses
		}
		// The API rejects both lists together; the allow list wins.
		if len(n.AllowedDomains) > 0 {
			d["allowed_domains"] = n.AllowedDomains
		} else if len(n.BlockedDomains) > 0 {
			d["blocked_domains"] = n.BlockedDomains
		}
		if typ == models.AnthropicWebSearchDynamic || typ == models.AnthropicWebFetchDynamic {
			d["allowed_callers"] = []string{"direct"}
		}
		if fetch {
			d["citations"] = map[string]any{"enabled": true}
		}
		if raw, err := json.Marshal(d); err == nil {
			out = append(out, raw)
		}
	}
	if n.WebSearch && caps.WebSearchToolType != "" {
		add(caps.WebSearchToolType, "web_search", false)
	}
	if n.WebFetch && caps.WebFetchToolType != "" {
		add(caps.WebFetchToolType, "web_fetch", true)
	}
	return out
}

func (a *anthropicClient) serverToolParams() []anthropic.ToolUnionParam {
	var out []anthropic.ToolUnionParam
	for _, raw := range anthropicServerToolDefs(a.nativeTools(), a.providerOptions.model.APIModel) {
		p := param.Override[anthropic.ToolParam](raw)
		out = append(out, anthropic.ToolUnionParam{OfTool: &p})
	}
	return out
}

func (a *anthropicClient) serverToolParamsBeta() []anthropic.BetaToolUnionParam {
	var out []anthropic.BetaToolUnionParam
	for _, raw := range anthropicServerToolDefs(a.nativeTools(), a.providerOptions.model.APIModel) {
		p := param.Override[anthropic.BetaToolParam](raw)
		out = append(out, anthropic.BetaToolUnionParam{OfTool: &p})
	}
	return out
}

// ---- raw content blocks ------------------------------------------------------

type rawHead struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	ToolUseID string          `json:"tool_use_id"`
	Input     json.RawMessage `json:"input"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Signature string          `json:"signature"`
	Data      string          `json:"data"`
	Content   json.RawMessage `json:"content"`
}

func headOf(raw json.RawMessage) rawHead {
	var h rawHead
	_ = json.Unmarshal(raw, &h)
	return h
}

// isServerResultType reports whether a block type is the result of a server
// tool (web_search_tool_result, web_fetch_tool_result, ...).
func isServerResultType(t string) bool {
	return t != "tool_result" && strings.HasSuffix(t, "_tool_result")
}

// hasServerBlocks reports whether a turn contains server tool blocks.
func hasServerBlocks(raw []json.RawMessage) bool {
	for _, b := range raw {
		t := headOf(b).Type
		if t == "server_tool_use" || isServerResultType(t) {
			return true
		}
	}
	return false
}

// serverToolNameForResult maps a result block type to the tool that made it.
func serverToolNameForResult(t string) string {
	return strings.TrimSuffix(t, "_tool_result")
}

// callsFromRaw lists the tool calls of a turn in content order: client
// tool_use blocks, server_tool_use blocks, and a carrier call for every server
// result whose server_tool_use is not in this turn.
func callsFromRaw(raw []json.RawMessage) []message.ToolCall {
	uses := map[string]bool{}
	for _, b := range raw {
		if h := headOf(b); h.Type == "server_tool_use" {
			uses[h.ID] = true
		}
	}
	var out []message.ToolCall
	for _, b := range raw {
		h := headOf(b)
		input := string(h.Input)
		if input == "" || input == "null" {
			input = "{}"
		}
		switch {
		case h.Type == "tool_use":
			out = append(out, message.ToolCall{ID: h.ID, Name: h.Name, Input: input, Type: "tool_use", Finished: true})
		case h.Type == "server_tool_use":
			out = append(out, message.ToolCall{ID: h.ID, Name: h.Name, Input: input, Type: ServerToolCallType, Finished: true})
		case isServerResultType(h.Type) && h.ToolUseID != "" && !uses[h.ToolUseID]:
			out = append(out, message.ToolCall{
				ID: h.ToolUseID + serverResultIDSuffix, Name: serverToolNameForResult(h.Type),
				Input: "{}", Type: ServerToolCallType, Finished: true,
			})
		}
	}
	return out
}

// withServerTurn replaces the response tool calls of a turn that contains
// server blocks by the full call list (client + server) and stores the raw
// content on the first call so the turn can be replayed verbatim. Turns
// without server blocks are returned unchanged.
func withServerTurn(model string, calls []message.ToolCall, raw []json.RawMessage) []message.ToolCall {
	if !hasServerBlocks(raw) {
		return calls
	}
	out := callsFromRaw(raw)
	if len(out) == 0 {
		return calls
	}
	p := thinkingPayload{V: 1, Model: model}
	for _, c := range calls {
		if q, ok := decodeThinkingPayload(c.ThoughtSignature); ok {
			p.Blocks = q.Blocks
			break
		}
	}
	p.Raw = raw
	if b, err := json.Marshal(p); err == nil {
		out[0].ThoughtSignature = b
	}
	return out
}

// rawTurnOf returns the raw payload stored for an assistant message.
func rawTurnOf(msg message.Message) (thinkingPayload, bool) {
	for _, tc := range msg.ToolCalls() {
		if p, ok := decodeThinkingPayload(tc.ThoughtSignature); ok {
			return p, len(p.Raw) > 0
		}
	}
	return thinkingPayload{}, false
}

// serverUsage reads usage.server_tool_use from a raw usage object.
func serverUsage(rawUsage string) (search, fetch int64) {
	if rawUsage == "" {
		return 0, 0
	}
	var u struct {
		ServerToolUse *struct {
			WebSearchRequests int64 `json:"web_search_requests"`
			WebFetchRequests  int64 `json:"web_fetch_requests"`
		} `json:"server_tool_use"`
	}
	if json.Unmarshal([]byte(rawUsage), &u) != nil || u.ServerToolUse == nil {
		return 0, 0
	}
	return u.ServerToolUse.WebSearchRequests, u.ServerToolUse.WebFetchRequests
}

// ---- stream recorder ---------------------------------------------------------

// rawTurnRecorder rebuilds the exact JSON of every content block from the raw
// stream events, independently of the SDK's typed accumulator (SDK v1.4.0 does
// not know web_fetch_tool_result and re-marshals blocks through its union
// type, which would drop fields such as encrypted_content).
type rawTurnRecorder struct {
	order  []int
	blocks map[int]*rawStreamBlock
	usage  string
}

type rawStreamBlock struct {
	start     json.RawMessage
	text      strings.Builder
	thinking  strings.Builder
	signature strings.Builder
	input     strings.Builder
	citations []json.RawMessage
}

func newRawTurnRecorder() *rawTurnRecorder {
	return &rawTurnRecorder{blocks: map[int]*rawStreamBlock{}}
}

func (r *rawTurnRecorder) reset() {
	r.order, r.blocks, r.usage = nil, map[int]*rawStreamBlock{}, ""
}

// feed consumes the raw JSON of one stream event.
func (r *rawTurnRecorder) feed(raw string) {
	var ev struct {
		Type         string          `json:"type"`
		Index        int             `json:"index"`
		ContentBlock json.RawMessage `json:"content_block"`
		Delta        struct {
			Type        string          `json:"type"`
			Text        string          `json:"text"`
			Thinking    string          `json:"thinking"`
			Signature   string          `json:"signature"`
			PartialJSON string          `json:"partial_json"`
			Citation    json.RawMessage `json:"citation"`
		} `json:"delta"`
		Usage   json.RawMessage `json:"usage"`
		Message struct {
			Usage json.RawMessage `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(raw), &ev) != nil {
		return
	}
	switch ev.Type {
	case "message_start":
		r.reset()
		if len(ev.Message.Usage) > 0 {
			r.usage = string(ev.Message.Usage)
		}
	case "message_delta":
		if s, f := serverUsage(string(ev.Usage)); s > 0 || f > 0 {
			r.usage = string(ev.Usage)
		}
	case "content_block_start":
		if _, ok := r.blocks[ev.Index]; !ok {
			r.order = append(r.order, ev.Index)
		}
		r.blocks[ev.Index] = &rawStreamBlock{start: append(json.RawMessage(nil), ev.ContentBlock...)}
	case "content_block_delta":
		b := r.blocks[ev.Index]
		if b == nil {
			return
		}
		switch ev.Delta.Type {
		case "text_delta":
			b.text.WriteString(ev.Delta.Text)
		case "thinking_delta":
			b.thinking.WriteString(ev.Delta.Thinking)
		case "signature_delta":
			b.signature.WriteString(ev.Delta.Signature)
		case "input_json_delta":
			b.input.WriteString(ev.Delta.PartialJSON)
		case "citations_delta":
			if len(ev.Delta.Citation) > 0 {
				b.citations = append(b.citations, ev.Delta.Citation)
			}
		}
	}
}

// content returns the finished content blocks in stream order.
func (r *rawTurnRecorder) content() []json.RawMessage {
	var out []json.RawMessage
	for _, idx := range r.order {
		b := r.blocks[idx]
		m := map[string]json.RawMessage{}
		if json.Unmarshal(b.start, &m) != nil {
			continue
		}
		var typ string
		_ = json.Unmarshal(m["type"], &typ)
		str := func(key string) string {
			var s string
			_ = json.Unmarshal(m[key], &s)
			return s
		}
		set := func(key string, v any) {
			if raw, err := json.Marshal(v); err == nil {
				m[key] = raw
			}
		}
		switch typ {
		case "text":
			set("text", str("text")+b.text.String())
			if len(b.citations) > 0 {
				set("citations", b.citations)
			} else if c, ok := m["citations"]; ok && (string(c) == "null" || string(c) == "[]") {
				delete(m, "citations")
			}
		case "thinking":
			set("thinking", str("thinking")+b.thinking.String())
			set("signature", str("signature")+b.signature.String())
		case "tool_use", "server_tool_use":
			if in := b.input.String(); in != "" && json.Valid([]byte(in)) {
				m["input"] = json.RawMessage(in)
			} else if len(m["input"]) == 0 || string(m["input"]) == "null" {
				m["input"] = json.RawMessage("{}")
			}
		}
		if raw, err := json.Marshal(m); err == nil {
			out = append(out, raw)
		}
	}
	return out
}

func (r *rawTurnRecorder) serverUsage() (int64, int64) {
	return serverUsage(r.usage)
}

// ---- history replay ----------------------------------------------------------

// serverReplayPlan holds what a request needs to replay server tool turns.
type serverReplayPlan struct {
	native    bool            // the request carries native server tools
	families  map[string]bool // server tool families the request declares
	serverIDs map[string]bool // ids of server calls (their tool results are skipped)
	uses      map[string]bool // server_tool_use ids present in replayable turns
	results   map[string]bool // result tool_use_ids present in replayable turns
	lastAsst  int             // index of the last assistant message
}

func (a *anthropicClient) serverReplay(messages []message.Message) serverReplayPlan {
	n := a.nativeTools()
	fam := map[string]bool{"web_search": n.WebSearch, "web_fetch": n.WebFetch,
		// Native tool search turns (server_tool_use + tool_search_tool_result)
		// replay through the same verbatim path as web search / fetch.
		"tool_search": a.nativeToolSearchActive()}
	p := serverReplayPlan{
		native:    n.Any() || fam["tool_search"],
		families:  fam,
		serverIDs: map[string]bool{},
		uses:      map[string]bool{},
		results:   map[string]bool{},
		lastAsst:  -1,
	}
	for i, m := range messages {
		if m.Role != message.Assistant {
			continue
		}
		p.lastAsst = i
		for _, tc := range m.ToolCalls() {
			if IsServerToolCall(tc) {
				p.serverIDs[tc.ID] = true
			}
		}
		if !p.native || m.FinishReason() == message.FinishReasonMaxTokens {
			continue
		}
		if pl, ok := rawTurnOf(m); ok {
			for _, b := range pl.Raw {
				h := headOf(b)
				switch {
				case h.Type == "server_tool_use":
					p.uses[h.ID] = true
				case isServerResultType(h.Type):
					p.results[h.ToolUseID] = true
				}
			}
		}
	}
	return p
}

// rawReplay returns the content blocks to send for messages[i] when it is a
// stored server tool turn, or nil to use the regular conversion. Thinking
// blocks follow the regular replay rules (mode, same model); a server call is
// dropped when its result is nowhere in the replayed history (unless the
// message is the last assistant turn: the result comes with the next
// response), and a result is dropped when its call is.
func (a *anthropicClient) rawReplay(plan serverReplayPlan, messages []message.Message, i int, mode replayMode) []json.RawMessage {
	msg := messages[i]
	if !plan.native || msg.FinishReason() == message.FinishReasonMaxTokens {
		return nil
	}
	pl, ok := rawTurnOf(msg)
	if !ok {
		return nil
	}
	// A turn with blocks of a server tool this request does not declare goes
	// through the regular conversion (text and client calls only).
	for _, b := range pl.Raw {
		if f := serverBlockFamily(headOf(b)); f != "" && !plan.familyEnabled(f) {
			return nil
		}
	}
	keepThinking := false
	switch mode {
	case replayAll:
		keepThinking = true
	case replayInFlight:
		keepThinking = i > inFlightStart(messages)
	}
	keepThinking = keepThinking && strings.EqualFold(pl.Model, a.providerOptions.model.APIModel) && !thinkingDropped(msg.ID)
	var out []json.RawMessage
	for _, b := range pl.Raw {
		h := headOf(b)
		switch {
		case h.Type == "thinking" || h.Type == "redacted_thinking":
			if !keepThinking {
				continue
			}
		case h.Type == "server_tool_use":
			if !plan.results[h.ID] && i != plan.lastAsst {
				continue
			}
		case isServerResultType(h.Type):
			if !plan.uses[h.ToolUseID] {
				continue
			}
		case h.Type == "text":
			if h.Text == "" && !strings.Contains(string(b), `"citations"`) {
				continue
			}
		}
		out = append(out, b)
	}
	return out
}

// serverBlockFamily returns the server tool family of a server block
// ("web_search", "web_fetch", "tool_search", ...), or "" for other blocks.
func serverBlockFamily(h rawHead) string {
	var name string
	switch {
	case h.Type == "server_tool_use":
		name = h.Name
	case isServerResultType(h.Type):
		name = serverToolNameForResult(h.Type)
	default:
		return ""
	}
	if strings.HasPrefix(name, "tool_search") {
		return "tool_search"
	}
	return name
}

// familyEnabled reports whether the request declares the server tool family.
// Unknown families (blocks of other server tools) follow the web tools.
func (plan serverReplayPlan) familyEnabled(f string) bool {
	if v, ok := plan.families[f]; ok {
		return v
	}
	return plan.families["web_search"] || plan.families["web_fetch"]
}

// rawToParams converts replayed raw blocks to SDK params. Thinking blocks stay
// typed (the thinking-replay degradation counts them); every other block is
// sent byte-for-byte through a raw override.
func rawToParams(raw []json.RawMessage) []anthropic.ContentBlockParamUnion {
	out := make([]anthropic.ContentBlockParamUnion, 0, len(raw))
	for _, b := range raw {
		h := headOf(b)
		switch h.Type {
		case "thinking":
			out = append(out, anthropic.NewThinkingBlock(h.Signature, h.Thinking))
		case "redacted_thinking":
			out = append(out, anthropic.NewRedactedThinkingBlock(h.Data))
		default:
			p := param.Override[anthropic.TextBlockParam](b)
			out = append(out, anthropic.ContentBlockParamUnion{OfText: &p})
		}
	}
	return out
}

func rawToParamsBeta(raw []json.RawMessage) []anthropic.BetaContentBlockParamUnion {
	out := make([]anthropic.BetaContentBlockParamUnion, 0, len(raw))
	for _, b := range raw {
		h := headOf(b)
		switch h.Type {
		case "thinking":
			out = append(out, anthropic.NewBetaThinkingBlock(h.Signature, h.Thinking))
		case "redacted_thinking":
			out = append(out, anthropic.NewBetaRedactedThinkingBlock(h.Data))
		default:
			p := param.Override[anthropic.BetaTextBlockParam](b)
			out = append(out, anthropic.BetaContentBlockParamUnion{OfText: &p})
		}
	}
	return out
}

// resumesPausedTurn reports whether the request resumes a pause_turn: the
// history then ends with the paused assistant message, which must be sent
// unchanged with no extra user turn (server tools guide, pause_turn).
func (plan serverReplayPlan) resumesPausedTurn(messages []message.Message) bool {
	// Persisted server tool results are display-only and never sent.
	for len(messages) > 0 && IsServerOnlyToolMessage(messages[len(messages)-1]) {
		messages = messages[:len(messages)-1]
	}
	if !plan.native || len(messages) == 0 {
		return false
	}
	last := messages[len(messages)-1]
	return last.Role == message.Assistant && last.FinishReason() == message.FinishReasonPauseTurn
}

// ---- UI summaries ----------------------------------------------------------

// ServerToolResultSummary returns a short, human-readable result for a server
// tool call of an assistant message (search hits, fetched URL, or the error
// code), for the UI. ok is false when the result is not in this message.
func ServerToolResultSummary(calls []message.ToolCall, callID string) (summary string, isError bool, ok bool) {
	var raw []json.RawMessage
	for _, tc := range calls {
		if p, decoded := decodeThinkingPayload(tc.ThoughtSignature); decoded {
			raw = p.Raw
			break
		}
	}
	id := strings.TrimSuffix(callID, serverResultIDSuffix)
	for _, b := range raw {
		h := headOf(b)
		if !isServerResultType(h.Type) || h.ToolUseID != id {
			continue
		}
		return summarizeServerResult(h)
	}
	return "", false, false
}

func summarizeServerResult(h rawHead) (string, bool, bool) {
	var errObj struct {
		Type      string `json:"type"`
		ErrorCode string `json:"error_code"`
	}
	if len(h.Content) > 0 && h.Content[0] == '{' {
		if json.Unmarshal(h.Content, &errObj) == nil && errObj.ErrorCode != "" {
			return fmt.Sprintf("%s error: %s", serverToolNameForResult(h.Type), errObj.ErrorCode), true, true
		}
	}
	switch h.Type {
	case "tool_search_tool_result":
		var res struct {
			ErrorCode string `json:"error_code"`
		}
		if json.Unmarshal(h.Content, &res) == nil && res.ErrorCode != "" {
			return "tool search error: " + res.ErrorCode, true, true
		}
		return toolSearchResultSummary(h.Content), false, true
	case "web_search_tool_result":
		var hits []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			PageAge string `json:"page_age"`
		}
		_ = json.Unmarshal(h.Content, &hits)
		if len(hits) == 0 {
			return "No results.", false, true
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "%d result(s):\n", len(hits))
		for _, r := range hits {
			fmt.Fprintf(&sb, "- %s — %s\n", r.Title, r.URL)
		}
		return strings.TrimRight(sb.String(), "\n"), false, true
	case "web_fetch_tool_result":
		var res struct {
			URL         string `json:"url"`
			RetrievedAt string `json:"retrieved_at"`
			Content     struct {
				Title string `json:"title"`
			} `json:"content"`
		}
		_ = json.Unmarshal(h.Content, &res)
		s := "Fetched " + res.URL
		if res.Content.Title != "" {
			s += " (" + res.Content.Title + ")"
		}
		return s, false, true
	}
	return "Executed by the provider.", false, true
}

// serverToolCallIDs returns the ids of every server tool call in history, so
// converters can skip the tool results the agent history synthesizes for them.
func serverToolCallIDs(messages []message.Message) map[string]bool {
	ids := map[string]bool{}
	for _, m := range messages {
		if m.Role != message.Assistant {
			continue
		}
		for _, tc := range m.ToolCalls() {
			if IsServerToolCall(tc) {
				ids[tc.ID] = true
			}
		}
	}
	return ids
}

// ---- persisted results --------------------------------------------------------

// ServerToolResultMetadata marks a persisted tool result whose call the
// provider executed itself. Such results exist only for display (reload,
// WebUI, TUI, ACP): every converter skips them, because the real result is
// part of the provider's assistant turn and is replayed from there.
const ServerToolResultMetadata = `{"server_tool":true}`

// IsServerToolResult reports whether tr is a persisted server tool result.
func IsServerToolResult(tr message.ToolResult) bool {
	return tr.Metadata == ServerToolResultMetadata
}

// ServerToolResults returns one compact tool result per server call in calls
// (search hits as title + url, the fetched url, or the error code), in call
// order. It never contains the raw provider payload.
func ServerToolResults(calls []message.ToolCall) []message.ToolResult {
	var out []message.ToolResult
	for _, tc := range calls {
		if !IsServerToolCall(tc) {
			continue
		}
		summary, isErr, ok := ServerToolResultSummary(calls, tc.ID)
		if !ok {
			summary, isErr = openAIServerCallSummary(tc)
		}
		out = append(out, message.ToolResult{
			ToolCallID: tc.ID,
			Name:       tc.Name,
			Content:    summary,
			IsError:    isErr,
			Metadata:   ServerToolResultMetadata,
			Input:      tc.Input,
		})
	}
	return out
}

// IsServerOnlyToolMessage reports whether msg is a tool message that holds
// only persisted server tool results (nothing the model still has to read).
func IsServerOnlyToolMessage(msg message.Message) bool {
	if msg.Role != message.Tool {
		return false
	}
	results := msg.ToolResults()
	if len(results) == 0 {
		return false
	}
	for _, tr := range results {
		if !IsServerToolResult(tr) {
			return false
		}
	}
	return true
}

// openAIServerCallSummary summarizes an OpenAI web_search_call from its
// action (the Responses API returns no result payload for it).
func openAIServerCallSummary(tc message.ToolCall) (string, bool) {
	var action struct {
		Type    string `json:"type"`
		Query   string `json:"query"`
		URL     string `json:"url"`
		Pattern string `json:"pattern"`
		Sources []struct {
			URL string `json:"url"`
		} `json:"sources"`
	}
	if json.Unmarshal([]byte(tc.Input), &action) != nil {
		return "Executed by the model provider.", false
	}
	var sb strings.Builder
	switch action.Type {
	case "search":
		if action.Query != "" {
			fmt.Fprintf(&sb, "Searched the web for %q.", action.Query)
		} else {
			sb.WriteString("Searched the web.")
		}
		for _, s := range action.Sources {
			if s.URL != "" {
				fmt.Fprintf(&sb, "\n- %s", s.URL)
			}
		}
	case "open_page":
		sb.WriteString("Opened " + action.URL)
	case "find_in_page", "find":
		fmt.Fprintf(&sb, "Searched %s for %q", action.URL, action.Pattern)
	default:
		sb.WriteString("Executed by the model provider.")
	}
	return sb.String(), false
}
