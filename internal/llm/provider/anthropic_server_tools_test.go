package provider

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/message"
)

// Fixtures follow the platform docs "Web search tool" / "Web fetch tool"
// response and streaming examples (2026-12-23).

const serverSearchResultBlock = `{"type":"web_search_tool_result","tool_use_id":"srvtoolu_01","content":[{"type":"web_search_result","url":"https://en.wikipedia.org/wiki/Claude_Shannon","title":"Claude Shannon - Wikipedia","encrypted_content":"EqgfCioIARgBIiQ3YTAw","page_age":"April 30, 2025"}]}`

const serverSearchMessageJSON = `{"id":"msg_a930390d3a","type":"message","role":"assistant","model":"claude-opus-5-5","content":[` +
	`{"type":"text","text":"I'll search for when Claude Shannon was born."},` +
	`{"type":"server_tool_use","id":"srvtoolu_01","name":"web_search","input":{"query":"claude shannon birth date"}},` +
	serverSearchResultBlock + `,` +
	`{"type":"text","text":"Claude Shannon was born on April 30, 1916","citations":[{"type":"web_search_result_location","url":"https://en.wikipedia.org/wiki/Claude_Shannon","title":"Claude Shannon - Wikipedia","encrypted_index":"Eo8BCioIAhgB","cited_text":"Claude Elwood Shannon (April 30, 1916"}]}` +
	`],"stop_reason":"end_turn","usage":{"input_tokens":6039,"output_tokens":931,"server_tool_use":{"web_search_requests":1}}}`

func sseEvent(typ, data string) string {
	return "event: " + typ + "\ndata: " + data + "\n\n"
}

var serverSearchSSE = sseEvent("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":10,"output_tokens":1}}}`) +
	sseEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`) +
	sseEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Searching."}}`) +
	sseEvent("content_block_stop", `{"type":"content_block_stop","index":0}`) +
	sseEvent("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"server_tool_use","id":"srvtoolu_01","name":"web_search","input":{}}}`) +
	sseEvent("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"query\":\"claude shannon"}}`) +
	sseEvent("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":" birth date\"}"}}`) +
	sseEvent("content_block_stop", `{"type":"content_block_stop","index":1}`) +
	sseEvent("content_block_start", `{"type":"content_block_start","index":2,"content_block":`+serverSearchResultBlock+`}`) +
	sseEvent("content_block_stop", `{"type":"content_block_stop","index":2}`) +
	sseEvent("content_block_start", `{"type":"content_block_start","index":3,"content_block":{"type":"text","text":""}}`) +
	sseEvent("content_block_delta", `{"type":"content_block_delta","index":3,"delta":{"type":"citations_delta","citation":{"type":"web_search_result_location","url":"https://en.wikipedia.org/wiki/Claude_Shannon","title":"Claude Shannon - Wikipedia","encrypted_index":"Eo8BCioIAhgB","cited_text":"Claude Elwood Shannon"}}}`) +
	sseEvent("content_block_delta", `{"type":"content_block_delta","index":3,"delta":{"type":"text_delta","text":"Born 1916."}}`) +
	sseEvent("content_block_stop", `{"type":"content_block_stop","index":3}`) +
	sseEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":50,"server_tool_use":{"web_search_requests":1}}}`) +
	sseEvent("message_stop", `{"type":"message_stop"}`)

func setNativeConfig(t *testing.T, global *config.NativeServerTools, agents map[config.AgentName]config.Agent) {
	t.Helper()
	prev := config.Get()
	config.SetForTests(&config.Config{NativeServerTools: global, Agents: agents})
	t.Cleanup(func() { config.SetForTests(prev) })
}

func serverToolsClient(model string) *anthropicClient {
	return &anthropicClient{
		providerOptions: providerClientOptions{
			model:     models.Model{APIModel: model, Provider: models.ProviderAnthropic},
			maxTokens: 8000,
			agent:     string(config.AgentCoder),
		},
		options: anthropicOptions{reasoningEffort: "medium"},
	}
}

func toolsOfBody(t *testing.T, a *anthropicClient) []map[string]any {
	t.Helper()
	cs := newCaptureServer(t, capturedResp{status: 200, body: okMessageJSON})
	a.client = anthropic.NewClient(option.WithBaseURL(cs.URL), option.WithAPIKey("k"), option.WithMaxRetries(0))
	if _, err := a.client.Messages.New(context.Background(), a.preparedMessages(userMsg("hi"), a.convertTools(nil)), a.thinkingRequestOptions()...); err != nil {
		t.Fatalf("request failed: %v", err)
	}
	raw, _ := cs.bodies[0]["tools"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, r := range raw {
		out = append(out, r.(map[string]any))
	}
	return out
}

func TestNativeServerToolsRequestByModelAndFlag(t *testing.T) {
	on := &config.NativeServerTools{WebSearch: true, WebFetch: true, MaxUses: 3, AllowedDomains: []string{"example.com"}, BlockedDomains: []string{"bad.com"}}
	setNativeConfig(t, on, nil)

	tools := toolsOfBody(t, serverToolsClient("claude-opus-5-5"))
	if len(tools) != 2 {
		t.Fatalf("tools = %v, want web_search + web_fetch", tools)
	}
	ws, wf := tools[0], tools[1]
	if ws["type"] != "web_search_20260318" || ws["name"] != "web_search" || ws["max_uses"] != float64(3) {
		t.Fatalf("web_search def = %v", ws)
	}
	if _, ok := ws["blocked_domains"]; ok {
		t.Fatalf("allowed and blocked domains must not be sent together: %v", ws)
	}
	if callers, _ := ws["allowed_callers"].([]any); len(callers) != 1 || callers[0] != "direct" {
		t.Fatalf("allowed_callers = %v, want [direct]", ws["allowed_callers"])
	}
	if wf["type"] != "web_fetch_20260318" || wf["name"] != "web_fetch" {
		t.Fatalf("web_fetch def = %v", wf)
	}
	if c, _ := wf["citations"].(map[string]any); c["enabled"] != true {
		t.Fatalf("web_fetch citations = %v", wf["citations"])
	}

	// Claude 4.0-4.5: basic versions, no allowed_callers.
	tools = toolsOfBody(t, serverToolsClient("claude-sonnet-4-5-20250929"))
	if len(tools) != 2 || tools[0]["type"] != "web_search_20250305" || tools[1]["type"] != "web_fetch_20250910" {
		t.Fatalf("4.5 tools = %v", tools)
	}
	if _, ok := tools[0]["allowed_callers"]; ok {
		t.Fatalf("basic tool must not get allowed_callers: %v", tools[0])
	}

	// No capability: Claude 3.x, unknown models, Bedrock.
	for _, m := range []string{"claude-3-7-sonnet-20250219", "some-unknown-model"} {
		if tools := toolsOfBody(t, serverToolsClient(m)); len(tools) != 0 {
			t.Fatalf("%s got server tools %v", m, tools)
		}
	}
	bedrock := serverToolsClient("claude-opus-5-5")
	bedrock.options.useBedrock = true
	if tools := toolsOfBody(t, bedrock); len(tools) != 0 {
		t.Fatalf("bedrock got server tools %v", tools)
	}

	// Flag off (default), and a per-agent block that replaces the global one.
	setNativeConfig(t, nil, nil)
	if tools := toolsOfBody(t, serverToolsClient("claude-opus-5-5")); len(tools) != 0 {
		t.Fatalf("default config sent server tools %v", tools)
	}
	setNativeConfig(t, on, map[config.AgentName]config.Agent{config.AgentCoder: {NativeServerTools: &config.NativeServerTools{WebFetch: true}}})
	tools = toolsOfBody(t, serverToolsClient("claude-opus-5-5"))
	if len(tools) != 1 || tools[0]["name"] != "web_fetch" {
		t.Fatalf("per-agent override tools = %v, want only web_fetch", tools)
	}
}

func TestNativeWebSearchActive(t *testing.T) {
	setNativeConfig(t, &config.NativeServerTools{WebSearch: true}, nil)
	claude := models.Model{APIModel: "claude-opus-5-5", Provider: models.ProviderAnthropic}
	if !NativeWebSearchActive("coder", claude) {
		t.Fatal("want active for Claude 5.5 on Anthropic")
	}
	if NativeWebSearchActive("coder", models.Model{APIModel: "claude-opus-5-5", Provider: models.ProviderBedrock}) {
		t.Fatal("bedrock must not be active")
	}
	if !NativeWebSearchActive("coder", models.Model{APIModel: "gpt-5", Provider: models.ProviderOpenAI}) {
		t.Fatal("OpenAI Responses models run the built-in web_search")
	}
	if NativeWebSearchActive("coder", models.Model{APIModel: "gpt-4.1", Provider: models.ProviderOpenAI}) {
		t.Fatal("Chat Completions models get no native search")
	}
}

func TestServerToolSendParsing(t *testing.T) {
	setNativeConfig(t, &config.NativeServerTools{WebSearch: true}, nil)
	cs := newCaptureServer(t, capturedResp{status: 200, body: serverSearchMessageJSON})
	a := serverToolsClient("claude-opus-5-5")
	a.client = anthropic.NewClient(option.WithBaseURL(cs.URL), option.WithAPIKey("k"), option.WithMaxRetries(0))
	msgs := []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "When was Shannon born?"}}}}
	resp, err := a.send(context.Background(), msgs, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Usage.WebSearchRequests != 1 {
		t.Fatalf("web search requests = %d, want 1", resp.Usage.WebSearchRequests)
	}
	if len(resp.ToolCalls) != 1 || !IsServerToolCall(resp.ToolCalls[0]) || resp.ToolCalls[0].Name != "web_search" {
		t.Fatalf("tool calls = %+v", resp.ToolCalls)
	}
	if !strings.Contains(resp.ToolCalls[0].Input, "claude shannon birth date") {
		t.Fatalf("input = %s", resp.ToolCalls[0].Input)
	}
	if len(ClientToolCalls(resp.ToolCalls)) != 0 {
		t.Fatal("server call reported as a client call")
	}
	sum, isErr, ok := ServerToolResultSummary(resp.ToolCalls, "srvtoolu_01")
	if !ok || isErr || !strings.Contains(sum, "Claude Shannon - Wikipedia") {
		t.Fatalf("summary = %q err=%v ok=%v", sum, isErr, ok)
	}
	if got := ServerToolCost(resp.Usage); got != 0.01 {
		t.Fatalf("cost = %v, want 0.01", got)
	}
}

func TestServerToolStreamParsing(t *testing.T) {
	setNativeConfig(t, &config.NativeServerTools{WebSearch: true}, nil)
	cs := newCaptureServer(t, capturedResp{status: 200, body: serverSearchSSE, sse: true})
	a := serverToolsClient("claude-opus-5-5")
	a.client = anthropic.NewClient(option.WithBaseURL(cs.URL), option.WithAPIKey("k"), option.WithMaxRetries(0))
	msgs := []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "q"}}}}

	var starts []*message.ToolCall
	var final *ProviderResponse
	for ev := range a.stream(context.Background(), msgs, nil) {
		switch ev.Type {
		case EventToolUseStart:
			starts = append(starts, ev.ToolCall)
		case EventError:
			t.Fatal(ev.Error)
		case EventComplete:
			final = ev.Response
		}
	}
	if len(starts) != 1 || starts[0].Type != ServerToolCallType || starts[0].ID != "srvtoolu_01" {
		t.Fatalf("tool use starts = %+v", starts)
	}
	if final == nil || final.Usage.WebSearchRequests != 1 {
		t.Fatalf("final = %+v", final)
	}
	if final.FinishReason != message.FinishReasonEndTurn {
		t.Fatalf("finish = %v", final.FinishReason)
	}
	if len(final.ToolCalls) != 1 || final.ToolCalls[0].Input != `{"query":"claude shannon birth date"}` {
		t.Fatalf("tool calls = %+v", final.ToolCalls)
	}
	p, ok := decodeThinkingPayload(final.ToolCalls[0].ThoughtSignature)
	if !ok || len(p.Raw) != 4 {
		t.Fatalf("raw payload = %+v ok=%v", p, ok)
	}
	if !strings.Contains(string(p.Raw[2]), `"encrypted_content":"EqgfCioIARgBIiQ3YTAw"`) {
		t.Fatalf("search result not kept verbatim: %s", p.Raw[2])
	}
	if !strings.Contains(string(p.Raw[3]), `"encrypted_index":"Eo8BCioIAhgB"`) || !strings.Contains(string(p.Raw[3]), `"text":"Born 1916."`) {
		t.Fatalf("cited text block = %s", p.Raw[3])
	}
}

// assistantFromResponse stores a response the way the agent does.
func assistantFromResponse(resp *ProviderResponse, finish message.FinishReason) message.Message {
	parts := []message.ContentPart{message.TextContent{Text: resp.Content}}
	for _, tc := range resp.ToolCalls {
		parts = append(parts, tc)
	}
	parts = append(parts, message.Finish{Reason: finish})
	return message.Message{Role: message.Assistant, Parts: parts}
}

func parseResponse(t *testing.T, a *anthropicClient, body string) *ProviderResponse {
	t.Helper()
	cs := newCaptureServer(t, capturedResp{status: 200, body: body})
	a.client = anthropic.NewClient(option.WithBaseURL(cs.URL), option.WithAPIKey("k"), option.WithMaxRetries(0))
	resp, err := a.send(context.Background(), []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "q"}}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func marshalMessages(t *testing.T, msgs []anthropic.MessageParam) []map[string]any {
	t.Helper()
	raw, err := json.Marshal(msgs)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestServerToolHistoryReplayRoundTrip(t *testing.T) {
	setNativeConfig(t, &config.NativeServerTools{WebSearch: true}, nil)
	a := serverToolsClient("claude-opus-5-5")
	resp := parseResponse(t, a, serverSearchMessageJSON)

	history := []message.Message{
		{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "When was Shannon born?"}}},
		assistantFromResponse(resp, message.FinishReasonEndTurn),
		// What sanitizeToolCallHistory synthesizes for a call without a result.
		{Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "srvtoolu_01", Content: "Tool execution was interrupted", IsError: true}}},
		{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "And where?"}}},
	}
	out := marshalMessages(t, a.convertMessages(history))
	if len(out) != 3 {
		t.Fatalf("messages = %d, want user/assistant/user: %v", len(out), out)
	}
	got, _ := json.Marshal(out[1]["content"])
	var want struct {
		Content []any `json:"content"`
	}
	_ = json.Unmarshal([]byte(serverSearchMessageJSON), &want)
	wantJSON, _ := json.Marshal(want.Content)
	if string(got) != string(wantJSON) {
		t.Fatalf("assistant content not replayed verbatim:\n got %s\nwant %s", got, wantJSON)
	}
	if strings.Contains(mustJSON(out[2]), "tool_result") {
		t.Fatalf("synthesized server tool result was sent: %v", out[2])
	}

	// Beta path replays the same blocks.
	betaOut, _ := json.Marshal(a.convertMessagesBeta(context.Background(), history))
	if !strings.Contains(string(betaOut), `"encrypted_content":"EqgfCioIARgBIiQ3YTAw"`) || strings.Contains(string(betaOut), `"type":"tool_result"`) {
		t.Fatalf("beta replay = %s", betaOut)
	}

	// Native tools switched off later: plain text, no server blocks.
	setNativeConfig(t, nil, nil)
	plain := marshalMessages(t, a.convertMessages(history))
	if s := mustJSON(plain); strings.Contains(s, "server_tool_use") || strings.Contains(s, "web_search_tool_result") || strings.Contains(s, "tool_use\"") {
		t.Fatalf("fallback replay leaked server blocks: %s", s)
	}
}

// A search deferred behind a client tool call: the server_tool_use stays
// unanswered in its turn and the result opens a later response.
func TestServerToolDeferredResultAcrossTurns(t *testing.T) {
	setNativeConfig(t, &config.NativeServerTools{WebSearch: true}, nil)
	a := serverToolsClient("claude-opus-5-5")
	turn1 := `{"id":"m1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[` +
		`{"type":"server_tool_use","id":"srvtoolu_01","name":"web_search","input":{"query":"q"}},` +
		`{"type":"tool_use","id":"toolu_c","name":"view","input":{"path":"a"}}` +
		`],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}`
	turn2 := `{"id":"m2","type":"message","role":"assistant","model":"claude-opus-5-5","content":[` +
		serverSearchResultBlock + `,{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1,"server_tool_use":{"web_search_requests":1}}}`

	r1 := parseResponse(t, a, turn1)
	if c := ClientToolCalls(r1.ToolCalls); len(c) != 1 || c[0].ID != "toolu_c" {
		t.Fatalf("client calls = %+v", r1.ToolCalls)
	}
	user := message.Message{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "q"}}}
	tool := message.Message{Role: message.Tool, Parts: []message.ContentPart{
		message.ToolResult{ToolCallID: "toolu_c", Content: "file"},
		message.ToolResult{ToolCallID: "srvtoolu_01", Content: "Tool execution was interrupted", IsError: true},
	}}
	hist := []message.Message{user, assistantFromResponse(r1, message.FinishReasonToolUse), tool}
	s := mustJSON(marshalMessages(t, a.convertMessages(hist)))
	if !strings.Contains(s, `"id":"srvtoolu_01"`) || !strings.Contains(s, `"tool_use_id":"toolu_c"`) || strings.Contains(s, `"tool_use_id":"srvtoolu_01"`) {
		t.Fatalf("pending server call or client result wrong: %s", s)
	}

	r2 := parseResponse(t, a, turn2)
	if len(r2.ToolCalls) != 1 || r2.ToolCalls[0].ID != "srvtoolu_01#result" {
		t.Fatalf("result carrier = %+v", r2.ToolCalls)
	}
	hist = append(hist, assistantFromResponse(r2, message.FinishReasonEndTurn), user)
	s = mustJSON(marshalMessages(t, a.convertMessages(hist)))
	if !strings.Contains(s, `"id":"srvtoolu_01"`) || !strings.Contains(s, `"type":"web_search_tool_result"`) {
		t.Fatalf("matched call/result pair not replayed: %s", s)
	}
}

func TestServerToolOrphanCallDropped(t *testing.T) {
	setNativeConfig(t, &config.NativeServerTools{WebSearch: true}, nil)
	a := serverToolsClient("claude-opus-5-5")
	turn := `{"id":"m1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[` +
		`{"type":"text","text":"Let me search."},{"type":"server_tool_use","id":"srvtoolu_09","name":"web_search","input":{"query":"q"}}` +
		`],"stop_reason":"pause_turn","usage":{"input_tokens":1,"output_tokens":1}}`
	r := parseResponse(t, a, turn)
	user := message.Message{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "q"}}}
	paused := assistantFromResponse(r, message.FinishReasonPauseTurn)

	// Resuming the paused turn: sent unchanged, no "Continue." user turn even
	// though Opus 5.5 rejects prefill.
	out := marshalMessages(t, a.convertMessages([]message.Message{user, paused}))
	if len(out) != 2 || !strings.Contains(mustJSON(out[1]), "srvtoolu_09") {
		t.Fatalf("paused resume = %s", mustJSON(out))
	}
	// Once a later turn exists, the unanswered call is dropped (it would 400).
	out = marshalMessages(t, a.convertMessages([]message.Message{user, paused, user,
		{Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "ok"}, message.Finish{Reason: message.FinishReasonEndTurn}}}, user}))
	if strings.Contains(mustJSON(out), "srvtoolu_09") {
		t.Fatalf("orphan server call replayed: %s", mustJSON(out))
	}
}

func TestRawTurnRecorderWebFetch(t *testing.T) {
	r := newRawTurnRecorder()
	for _, ev := range []string{
		`{"type":"message_start","message":{"usage":{"input_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"srvtoolu_f","name":"web_fetch"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"url\":\"https://example.com/article\"}"}}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"web_fetch_tool_result","tool_use_id":"srvtoolu_f","content":{"type":"web_fetch_result","url":"https://example.com/article","content":{"type":"document","source":{"type":"text","media_type":"text/plain","data":"Article content..."},"title":"Article Title"},"retrieved_at":"2025-08-25T10:30:00Z"}}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3,"server_tool_use":{"web_fetch_requests":1}}}`,
	} {
		r.feed(ev)
	}
	raw := r.content()
	if len(raw) != 2 || !strings.Contains(string(raw[0]), `"input":{"url":"https://example.com/article"}`) {
		t.Fatalf("raw = %s", raw)
	}
	if _, f := r.serverUsage(); f != 1 {
		t.Fatalf("web fetch requests = %d", f)
	}
	calls := withServerTurn("claude-opus-5-5", nil, raw)
	sum, isErr, ok := ServerToolResultSummary(calls, "srvtoolu_f")
	if !ok || isErr || sum != "Fetched https://example.com/article (Article Title)" {
		t.Fatalf("summary = %q", sum)
	}
	errResult := json.RawMessage(`{"type":"web_fetch_tool_result","tool_use_id":"srvtoolu_e","content":{"type":"web_fetch_tool_result_error","error_code":"url_not_accessible"}}`)
	calls = withServerTurn("claude-opus-5-5", nil, []json.RawMessage{json.RawMessage(`{"type":"server_tool_use","id":"srvtoolu_e","name":"web_fetch","input":{}}`), errResult})
	if sum, isErr, _ := ServerToolResultSummary(calls, "srvtoolu_e"); !isErr || !strings.Contains(sum, "url_not_accessible") {
		t.Fatalf("error summary = %q", sum)
	}
}

func TestOpenAIResponsesNativeWebSearch(t *testing.T) {
	setNativeConfig(t, &config.NativeServerTools{WebSearch: true, MaxUses: 4, BlockedDomains: []string{"bad.com"}}, nil)
	o := &openaiClient{providerOptions: providerClientOptions{model: gpt5Model(), agent: string(config.AgentCoder)}}
	body, err := o.buildResponsesBody([]message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "q"}}}}, nil, newRSFeatures())
	if err != nil {
		t.Fatal(err)
	}
	var b map[string]any
	_ = json.Unmarshal(body, &b)
	tools, _ := b["tools"].([]any)
	if len(tools) != 1 || mustJSON(tools[0]) != `{"filters":{"blocked_domains":["bad.com"]},"type":"web_search"}` || b["max_tool_calls"] != float64(4) {
		t.Fatalf("body tools = %v max_tool_calls=%v", b["tools"], b["max_tool_calls"])
	}

	run := &rsRun{completed: true}
	run.resp.Status = "completed"
	run.resp.Output = []json.RawMessage{
		json.RawMessage(`{"type":"web_search_call","id":"ws_1","status":"completed","action":{"type":"search","query":"q"}}`),
		json.RawMessage(`{"type":"message","id":"msg_1","content":[{"type":"output_text","text":"answer"}]}`),
	}
	run.content = "answer"
	resp := o.finalizeResponses(run, "")
	if resp.FinishReason == message.FinishReasonToolUse || resp.Usage.WebSearchRequests != 1 {
		t.Fatalf("finish=%v usage=%+v", resp.FinishReason, resp.Usage)
	}
	if len(resp.ToolCalls) != 1 || !IsServerToolCall(resp.ToolCalls[0]) {
		t.Fatalf("calls = %+v", resp.ToolCalls)
	}
	// Never replayed as a function call.
	in := o.convertMessagesToResponses([]message.Message{assistantFromResponse(resp, message.FinishReasonEndTurn)}, "k")
	if strings.Contains(mustJSON(in), "function_call") {
		t.Fatalf("server call replayed: %s", mustJSON(in))
	}

	setNativeConfig(t, nil, nil)
	body, _ = o.buildResponsesBody(nil, nil, newRSFeatures())
	if strings.Contains(string(body), "web_search") {
		t.Fatalf("web_search sent while off: %s", body)
	}
}
