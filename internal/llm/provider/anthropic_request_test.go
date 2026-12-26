package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	toolsPkg "github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
)

// captureServer records request bodies and answers with the queued responses
// (status, body). The last response repeats.
type captureServer struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []map[string]any
	resps  []capturedResp
}

type capturedResp struct {
	status int
	body   string
	sse    bool
}

const okMessageJSON = `{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`

const okSSE = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"m\",\"content\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n" +
	"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n" +
	"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
	"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

func newCaptureServer(t *testing.T, resps ...capturedResp) *captureServer {
	t.Helper()
	cs := &captureServer{resps: resps}
	cs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		cs.mu.Lock()
		cs.bodies = append(cs.bodies, body)
		idx := len(cs.bodies) - 1
		if idx >= len(cs.resps) {
			idx = len(cs.resps) - 1
		}
		resp := cs.resps[idx]
		cs.mu.Unlock()
		if resp.sse {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		w.Header().Set("x-should-retry", "false")
		w.WriteHeader(resp.status)
		_, _ = w.Write([]byte(resp.body))
	}))
	t.Cleanup(cs.Close)
	return cs
}

func (cs *captureServer) client(t *testing.T, model string, ctxWindow int64, opts anthropicOptions) *anthropicClient {
	t.Helper()
	return &anthropicClient{
		providerOptions: providerClientOptions{
			model:     models.Model{APIModel: model, ContextWindow: ctxWindow},
			maxTokens: 8000,
		},
		options: opts,
		client: anthropic.NewClient(
			option.WithBaseURL(cs.URL),
			option.WithAPIKey("k"),
			option.WithMaxRetries(0),
		),
	}
}

func setTestConfig(t *testing.T) {
	t.Helper()
	prev := config.Get()
	config.SetForTests(&config.Config{})
	t.Cleanup(func() { config.SetForTests(prev) })
}

// requestBody builds the same params and options send() uses and returns the
// JSON the API would receive.
func requestBody(t *testing.T, a *anthropicClient, msgs []anthropic.MessageParam) map[string]any {
	t.Helper()
	cs := newCaptureServer(t, capturedResp{status: 200, body: okMessageJSON})
	a.client = anthropic.NewClient(option.WithBaseURL(cs.URL), option.WithAPIKey("k"), option.WithMaxRetries(0))
	_, err := a.client.Messages.New(context.Background(), a.preparedMessages(msgs, nil), a.thinkingRequestOptions()...)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	return cs.bodies[0]
}

func userMsg(text string) []anthropic.MessageParam {
	return []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(text))}
}

func TestRequestBodyClaude5AdaptiveEffortNoSampling(t *testing.T) {
	a := &anthropicClient{
		providerOptions: providerClientOptions{model: models.Model{APIModel: "claude-opus-5-5"}, maxTokens: 8000},
		options:         anthropicOptions{reasoningEffort: "xhigh"},
	}
	body := requestBody(t, a, userMsg("hi"))
	th, _ := body["thinking"].(map[string]any)
	if th["type"] != "adaptive" || th["display"] != "summarized" {
		t.Fatalf("thinking = %v, want adaptive/summarized", body["thinking"])
	}
	oc, _ := body["output_config"].(map[string]any)
	if oc["effort"] != "xhigh" {
		t.Fatalf("output_config = %v, want effort xhigh", body["output_config"])
	}
	for _, k := range []string{"temperature", "top_p", "top_k", "context_management"} {
		if _, ok := body[k]; ok {
			t.Fatalf("body must not contain %q on Claude 5 by default", k)
		}
	}
}

func TestRequestBodyOpus46ClampsXHighEffort(t *testing.T) {
	a := &anthropicClient{
		providerOptions: providerClientOptions{model: models.Model{APIModel: "claude-opus-4-6"}, maxTokens: 8000},
		options:         anthropicOptions{reasoningEffort: "xhigh"},
	}
	body := requestBody(t, a, userMsg("hi"))
	if oc, _ := body["output_config"].(map[string]any); oc["effort"] != "high" {
		t.Fatalf("output_config = %v, want effort high (4.6 has no xhigh)", body["output_config"])
	}
	if body["temperature"] != float64(1) {
		t.Fatalf("temperature = %v, want 1 on 4.6", body["temperature"])
	}
}

func TestRequestBodyLegacyModelKeepsManualBudget(t *testing.T) {
	for _, model := range []string{"claude-3-7-sonnet-20250219", "claude-sonnet-4-5-20250929", "some-unknown-model"} {
		a := &anthropicClient{
			providerOptions: providerClientOptions{model: models.Model{APIModel: model}, maxTokens: 10000},
			options:         anthropicOptions{reasoningEffort: "high"},
		}
		body := requestBody(t, a, userMsg("hi"))
		th, _ := body["thinking"].(map[string]any)
		if th["type"] != "enabled" || th["budget_tokens"] != float64(8000) {
			t.Fatalf("%s thinking = %v, want enabled budget 8000", model, body["thinking"])
		}
		if _, ok := body["output_config"]; ok {
			t.Fatalf("%s must not get output_config", model)
		}
	}
}

func TestRequestBodyContextManagement(t *testing.T) {
	a := &anthropicClient{
		providerOptions: providerClientOptions{model: models.Model{APIModel: "claude-sonnet-4-6", ContextWindow: 200000}, maxTokens: 8000},
		options:         anthropicOptions{reasoningEffort: "medium", contextManagement: AnthropicContextManagement{Enabled: true, ClearAtLeastTokens: 5000}},
	}
	body := requestBody(t, a, userMsg("hi"))
	cm, _ := body["context_management"].(map[string]any)
	edits, _ := cm["edits"].([]any)
	if len(edits) != 1 {
		t.Fatalf("context_management = %v", body["context_management"])
	}
	edit := edits[0].(map[string]any)
	if edit["type"] != "clear_tool_uses_20250919" {
		t.Fatalf("edit type = %v", edit["type"])
	}
	if tr := edit["trigger"].(map[string]any); tr["type"] != "input_tokens" || tr["value"] != float64(140000) {
		t.Fatalf("trigger = %v, want input_tokens 140000 (70%% of 200k)", tr)
	}
	if k := edit["keep"].(map[string]any); k["type"] != "tool_uses" || k["value"] != float64(5) {
		t.Fatalf("keep = %v", k)
	}
	if c := edit["clear_at_least"].(map[string]any); c["type"] != "input_tokens" || c["value"] != float64(5000) {
		t.Fatalf("clear_at_least = %v", c)
	}
	if ex, _ := edit["exclude_tools"].([]any); len(ex) == 0 {
		t.Fatalf("exclude_tools missing: %v", edit)
	}

	// Not sent for a model without support, or on Bedrock.
	a.providerOptions.model.APIModel = "claude-3-7-sonnet-20250219"
	if _, ok := requestBody(t, a, userMsg("hi"))["context_management"]; ok {
		t.Fatal("context_management sent to unsupported model")
	}
	a.providerOptions.model.APIModel = "claude-sonnet-4-6"
	a.options.useBedrock = true
	if _, ok := requestBody(t, a, userMsg("hi"))["context_management"]; ok {
		t.Fatal("context_management sent on Bedrock")
	}
}

func toolTurnHistory() []message.Message {
	user := message.Message{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "do it"}}}
	asst := message.Message{Role: message.Assistant, Parts: []message.ContentPart{
		message.TextContent{Text: "calling"},
		message.ToolCall{ID: "t1", Name: "bash", Input: `{"command":"ls"}`, Finished: true},
	}}
	res := message.Message{Role: message.Tool, Parts: []message.ContentPart{
		message.ToolResult{ToolCallID: "t1", Name: "bash", Content: "out"},
	}}
	return []message.Message{user, asst, res}
}

func countCacheControl(v any) int {
	n := 0
	switch x := v.(type) {
	case map[string]any:
		if _, ok := x["cache_control"]; ok {
			n++
		}
		for _, c := range x {
			n += countCacheControl(c)
		}
	case []any:
		for _, c := range x {
			n += countCacheControl(c)
		}
	}
	return n
}

func TestCacheBreakpointCoversToolResultTail(t *testing.T) {
	a := &anthropicClient{providerOptions: providerClientOptions{model: models.Model{APIModel: "claude-sonnet-4-6"}, systemMessage: "sys"}}
	msgs := a.convertMessages(toolTurnHistory())
	raw, _ := json.Marshal(msgs)
	var arr []map[string]any
	_ = json.Unmarshal(raw, &arr)
	last := arr[len(arr)-1]["content"].([]any)
	tr := last[len(last)-1].(map[string]any)
	if tr["type"] != "tool_result" || tr["cache_control"] == nil {
		t.Fatalf("last tool_result block lacks cache_control: %v", tr)
	}
	first := arr[0]["content"].([]any)[0].(map[string]any)
	if first["cache_control"] == nil {
		t.Fatalf("first user turn is the second-last user message and must carry a breakpoint: %v", first)
	}
	// system + last tool + at most two tail = 4.
	params := a.preparedMessages(msgs, a.convertTools([]toolsPkgBaseTool{testToolForCache()}))
	pr, _ := json.Marshal(params)
	var body map[string]any
	_ = json.Unmarshal(pr, &body)
	if n := countCacheControl(body); n > 4 {
		t.Fatalf("%d cache breakpoints, max is 4", n)
	}
}

func TestCacheTTL1hUsesBetaAndTTL(t *testing.T) {
	a := &anthropicClient{
		providerOptions: providerClientOptions{model: models.Model{APIModel: "claude-sonnet-4-6"}, systemMessage: "sys"},
		options:         anthropicOptions{cacheTTL1h: true},
	}
	if !a.useBetaAPI() {
		t.Fatal("cacheTTL1h must route through the beta endpoint")
	}
	params := a.preparedMessagesBeta(a.convertMessagesBeta(context.Background(), toolTurnHistory()), nil)
	raw, _ := json.Marshal(params)
	s := string(raw)
	if got := strings.Count(s, `"ttl":"1h"`); got != 1 {
		t.Fatalf("ttl 1h count = %d, want 1 (system only; the tail stays 5m): %s", got, s)
	}
	if got := strings.Count(s, `"cache_control"`); got != 3 {
		t.Fatalf("cache_control count = %d, want 3 (system + 2 tail): %s", got, s)
	}
	if !strings.Contains(a.requestBetaHeader(anthropicFilesBeta), anthropicFilesBeta) {
		t.Fatal("beta header lost the files flag")
	}
}

func TestCacheDisabledMarksNothing(t *testing.T) {
	a := &anthropicClient{
		providerOptions: providerClientOptions{model: models.Model{APIModel: "claude-sonnet-4-6"}},
		options:         anthropicOptions{disableCache: true},
	}
	raw, _ := json.Marshal(a.convertMessages(toolTurnHistory()))
	if strings.Contains(string(raw), "cache_control") {
		t.Fatalf("cache_control present with disableCache: %s", raw)
	}
}

func thinkingHistory(model string, finish message.FinishReason) []message.Message {
	h := toolTurnHistory()
	payload := encodeThinkingPayload(model, []replayBlock{
		{Type: "thinking", Thinking: "plan", Signature: "SIG1"},
		{Type: "thinking", Thinking: "truncated", Signature: ""},
		{Type: "redacted", Data: "REDACTED"},
		{Type: "redacted", Data: ""},
	})
	h[1].Parts[1] = message.ToolCall{ID: "t1", Name: "bash", Input: `{"command":"ls"}`, Finished: true, ThoughtSignature: payload}
	if finish != "" {
		h[1].Parts = append(h[1].Parts, message.Finish{Reason: finish})
	}
	return h
}

func TestThinkingReplayOrderAndFiltering(t *testing.T) {
	model := "claude-opus-5-5"
	a := &anthropicClient{providerOptions: providerClientOptions{model: models.Model{APIModel: model}}}

	msgs := a.convertMessagesWith(thinkingHistory(model, ""), replayAll)
	raw, _ := json.Marshal(msgs[1])
	var asst struct {
		Content []map[string]any `json:"content"`
	}
	_ = json.Unmarshal(raw, &asst)
	if len(asst.Content) != 4 {
		t.Fatalf("assistant blocks = %d, want thinking,redacted,text,tool_use: %s", len(asst.Content), raw)
	}
	if asst.Content[0]["type"] != "thinking" || asst.Content[0]["signature"] != "SIG1" || asst.Content[0]["thinking"] != "plan" {
		t.Fatalf("block0 = %v", asst.Content[0])
	}
	if asst.Content[1]["type"] != "redacted_thinking" || asst.Content[1]["data"] != "REDACTED" {
		t.Fatalf("block1 = %v", asst.Content[1])
	}
	if asst.Content[2]["type"] != "text" || asst.Content[3]["type"] != "tool_use" {
		t.Fatalf("order wrong: %s", raw)
	}

	if containsThinking(a.convertMessagesWith(thinkingHistory(model, ""), replayNone)) {
		t.Fatal("replay=false must strip thinking")
	}
	if containsThinking(a.convertMessagesWith(thinkingHistory("claude-opus-5", ""), replayAll)) {
		t.Fatal("thinking from another model must not be replayed")
	}
	if containsThinking(a.convertMessagesWith(thinkingHistory(model, message.FinishReasonMaxTokens), replayAll)) {
		t.Fatal("max_tokens-truncated turn must not replay thinking")
	}
	if !containsThinking(msgs) {
		t.Fatal("containsThinking false for replayed history")
	}
}

func TestEncodeThinkingPayloadDropsEmptySignatures(t *testing.T) {
	if got := encodeThinkingPayload("m", []replayBlock{{Type: "thinking", Thinking: "x"}}); got != nil {
		t.Fatalf("payload with only unsigned block = %s, want nil", got)
	}
	if _, ok := decodeThinkingPayload([]byte("gemini-signature-bytes")); ok {
		t.Fatal("foreign signature decoded as anthropic payload")
	}
}

func TestThinkingBlocksBeforeToolCapturedFromResponse(t *testing.T) {
	var msg anthropic.Message
	raw := `{"id":"m","type":"message","role":"assistant","model":"x","content":[
		{"type":"thinking","thinking":"hm","signature":"S"},
		{"type":"redacted_thinking","data":"D"},
		{"type":"tool_use","id":"t1","name":"a","input":{}},
		{"type":"tool_use","id":"t2","name":"b","input":{}}],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}`
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		t.Fatal(err)
	}
	a := &anthropicClient{providerOptions: providerClientOptions{model: models.Model{APIModel: "claude-opus-5-5"}}}
	calls := a.toolCalls(msg)
	if len(calls) != 2 {
		t.Fatalf("calls = %d", len(calls))
	}
	p, ok := decodeThinkingPayload(calls[0].ThoughtSignature)
	if !ok || len(p.Blocks) != 2 || p.Blocks[0].Signature != "S" || p.Blocks[1].Data != "D" || p.Model != "claude-opus-5-5" {
		t.Fatalf("first call payload = %+v ok=%v", p, ok)
	}
	if len(calls[1].ThoughtSignature) != 0 {
		t.Fatal("only the first tool call carries the thinking payload")
	}
	if got := thinkingBlocksBeforeTool(msg, "t2"); got != nil {
		t.Fatalf("second tool use must not get thinking, got %v", got)
	}
}

func TestPreservedThinkingRequiresAppendOnlyHistory(t *testing.T) {
	model := "claude-opus-5-5"
	a := &anthropicClient{
		providerOptions: providerClientOptions{model: models.Model{APIModel: model}, maxTokens: 8000},
		options:         anthropicOptions{reasoningEffort: "medium"},
	}
	ctx := context.Background()
	h := toolTurnHistory()
	if !a.shouldReplayThinking(ctx, h[:1]) {
		t.Fatal("first request must replay")
	}
	if !a.shouldReplayThinking(ctx, h) {
		t.Fatal("append-only extension must replay")
	}
	trimmed := append([]message.Message{}, h[1:]...)
	if a.shouldReplayThinking(ctx, trimmed) {
		t.Fatal("trimmed history must not replay thinking on a preserved-thinking model")
	}
	// Edited tool result.
	edited := toolTurnHistory()
	edited[2].Parts[0] = message.ToolResult{ToolCallID: "t1", Name: "bash", Content: "changed"}
	a.shouldReplayThinking(ctx, h)
	if a.shouldReplayThinking(ctx, edited) {
		t.Fatal("edited tool result must not replay thinking")
	}

	// Models without the history check replay regardless.
	b := &anthropicClient{
		providerOptions: providerClientOptions{model: models.Model{APIModel: "claude-sonnet-4-6"}, maxTokens: 8000},
		options:         anthropicOptions{reasoningEffort: "medium"},
	}
	b.shouldReplayThinking(ctx, h)
	if !b.shouldReplayThinking(ctx, trimmed) {
		t.Fatal("4.6 has no history check; replay expected")
	}
}

func TestIsThinkingReplayError(t *testing.T) {
	cases := []struct {
		body string
		want bool
	}{
		{`{"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.0: Invalid ` + "`signature`" + ` in ` + "`thinking`" + ` block"}}`, true},
		{`{"type":"error","error":{"type":"invalid_request_error","message":"thinking block prefix mismatch: earlier history was edited"}}`, true},
		{`{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens must be greater than thinking.budget_tokens"}}`, false},
	}
	for _, tc := range cases {
		cs := newCaptureServer(t, capturedResp{status: 400, body: tc.body})
		a := cs.client(t, "claude-opus-5-5", 0, anthropicOptions{})
		_, err := a.client.Messages.New(context.Background(), a.preparedMessages(userMsg("x"), nil))
		if err == nil {
			t.Fatal("expected error")
		}
		if got := isThinkingReplayError(err); got != tc.want {
			t.Fatalf("isThinkingReplayError(%s) = %v, want %v", tc.body, got, tc.want)
		}
	}
}

func TestSendRetriesOnceWithoutThinkingOnInvalidSignature(t *testing.T) {
	setTestConfig(t)
	model := "claude-opus-5-5"
	cs := newCaptureServer(t,
		capturedResp{status: 400, body: `{"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.0: Invalid ` + "`signature`" + ` in ` + "`thinking`" + ` block"}}`},
		capturedResp{status: 200, body: okMessageJSON},
	)
	a := cs.client(t, model, 0, anthropicOptions{reasoningEffort: "medium"})
	resp, err := a.send(context.Background(), thinkingHistory(model, ""), nil)
	if err != nil || resp == nil || resp.Content != "ok" {
		t.Fatalf("send = %v, %v", resp, err)
	}
	if len(cs.bodies) != 2 {
		t.Fatalf("requests = %d, want 2", len(cs.bodies))
	}
	if !strings.Contains(mustJSON(cs.bodies[0]), `"signature":"SIG1"`) {
		t.Fatal("first request should replay thinking")
	}
	if strings.Contains(mustJSON(cs.bodies[1]), `"thinking":"plan"`) || strings.Contains(mustJSON(cs.bodies[1]), "redacted_thinking") {
		t.Fatalf("retry still carries thinking blocks: %s", mustJSON(cs.bodies[1]))
	}
}

func TestSendDoesNotRetryUnrelated400(t *testing.T) {
	setTestConfig(t)
	model := "claude-opus-5-5"
	cs := newCaptureServer(t, capturedResp{status: 400, body: `{"type":"error","error":{"type":"invalid_request_error","message":"something else"}}`})
	a := cs.client(t, model, 0, anthropicOptions{reasoningEffort: "medium"})
	if _, err := a.send(context.Background(), thinkingHistory(model, ""), nil); err == nil {
		t.Fatal("expected error")
	}
	if len(cs.bodies) != 1 {
		t.Fatalf("requests = %d, want 1", len(cs.bodies))
	}
}

func TestStreamRetriesOnceWithoutThinking(t *testing.T) {
	setTestConfig(t)
	model := "claude-opus-5-5"
	cs := newCaptureServer(t,
		capturedResp{status: 400, body: `{"type":"error","error":{"type":"invalid_request_error","message":"Invalid ` + "`signature`" + ` in ` + "`thinking`" + ` block"}}`},
		capturedResp{status: 200, body: okSSE, sse: true},
	)
	a := cs.client(t, model, 0, anthropicOptions{reasoningEffort: "medium"})
	var content string
	var streamErr error
	for ev := range a.stream(context.Background(), thinkingHistory(model, ""), nil) {
		switch ev.Type {
		case EventContentDelta:
			content += ev.Content
		case EventError:
			streamErr = ev.Error
		}
	}
	if streamErr != nil || content != "ok" {
		t.Fatalf("stream content=%q err=%v", content, streamErr)
	}
	if len(cs.bodies) != 2 || strings.Contains(mustJSON(cs.bodies[1]), "redacted_thinking") {
		t.Fatalf("expected a second request without thinking, got %d requests", len(cs.bodies))
	}
}

func TestTrailingAssistantAvoidedOnNoPrefillModels(t *testing.T) {
	a := &anthropicClient{providerOptions: providerClientOptions{model: models.Model{APIModel: "claude-opus-5-5"}}}
	h := []message.Message{
		{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "q"}}},
		{Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "partial"}}},
	}
	out := a.convertMessages(h)
	if out[len(out)-1].Role != anthropic.MessageParamRoleUser {
		t.Fatalf("last role = %s, want user", out[len(out)-1].Role)
	}
	legacy := &anthropicClient{providerOptions: providerClientOptions{model: models.Model{APIModel: "claude-3-7-sonnet-20250219"}}}
	out = legacy.convertMessages(h)
	if out[len(out)-1].Role != anthropic.MessageParamRoleAssistant {
		t.Fatal("legacy models keep prefill behaviour")
	}
}

func mustJSON(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

type toolsPkgBaseTool = toolsPkg.BaseTool

func testToolForCache() toolsPkg.BaseTool {
	return testTool{info: toolsPkg.ToolInfo{
		Name: "t", Description: "d",
		Parameters: map[string]any{"type": "object", "properties": map[string]any{}},
	}}
}

// Sonnet 5.5 rejects thinking {type:"disabled"}: with thinking off in the
// configuration Pando sends {type:"between_tools"} and nothing else in it.
func TestRequestBodySonnet55ThinkingOffUsesBetweenTools(t *testing.T) {
	a := &anthropicClient{
		providerOptions: providerClientOptions{model: models.Model{APIModel: "claude-sonnet-5-5"}, maxTokens: 8000},
	}
	body := requestBody(t, a, userMsg("hi"))
	th, _ := body["thinking"].(map[string]any)
	if len(th) != 1 || th["type"] != "between_tools" {
		t.Fatalf("thinking = %v, want only {type: between_tools}", body["thinking"])
	}

	a.options.reasoningEffort = "medium"
	body = requestBody(t, a, userMsg("hi"))
	if th, _ := body["thinking"].(map[string]any); th["type"] != "adaptive" {
		t.Fatalf("thinking on: thinking = %v, want adaptive", body["thinking"])
	}

	// Other always-on models keep omitting thinking when it is off.
	o := &anthropicClient{
		providerOptions: providerClientOptions{model: models.Model{APIModel: "claude-opus-5-5"}, maxTokens: 8000},
	}
	if _, ok := requestBody(t, o, userMsg("hi"))["thinking"]; ok {
		t.Fatal("Opus 5.5 with thinking off must not send a thinking field")
	}
}

// With the 1h TTL, only the stable prefix (last tool + system) is written to
// the 1h cache; the moving message tail stays on the 5m TTL.
func TestCacheTTL1hStablePrefixOnly(t *testing.T) {
	a := &anthropicClient{
		providerOptions: providerClientOptions{model: models.Model{APIModel: "claude-sonnet-4-6"}, systemMessage: "sys"},
		options:         anthropicOptions{cacheTTL1h: true},
	}
	params := a.preparedMessagesBeta(
		a.convertMessagesBeta(context.Background(), toolTurnHistory()),
		a.convertToolsBeta([]toolsPkg.BaseTool{testToolForCache()}),
	)
	raw, _ := json.Marshal(params)
	var body struct {
		Tools    []map[string]any  `json:"tools"`
		System   []map[string]any  `json:"system"`
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	ttl := func(block map[string]any) any {
		cc, _ := block["cache_control"].(map[string]any)
		return cc["ttl"]
	}
	if got := ttl(body.Tools[len(body.Tools)-1]); got != "1h" {
		t.Fatalf("last tool ttl = %v, want 1h", got)
	}
	if got := ttl(body.System[len(body.System)-1]); got != "1h" {
		t.Fatalf("system ttl = %v, want 1h", got)
	}
	tail, _ := json.Marshal(body.Messages)
	if strings.Contains(string(tail), `"ttl"`) {
		t.Fatalf("message tail must use the default 5m TTL: %s", tail)
	}
	if n := strings.Count(string(tail), "cache_control"); n != 2 {
		t.Fatalf("tail breakpoints = %d, want 2", n)
	}
}
