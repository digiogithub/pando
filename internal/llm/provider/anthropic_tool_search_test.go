package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	toolsPkg "github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
)

type stubTool struct{ name string }

func (s stubTool) Info() toolsPkg.ToolInfo {
	return toolsPkg.ToolInfo{Name: s.name, Description: "d " + s.name, Parameters: map[string]any{"x": map[string]any{"type": "string"}}}
}
func (s stubTool) Run(context.Context, toolsPkg.ToolCall) (toolsPkg.ToolResponse, error) {
	return toolsPkg.NewTextResponse("ok"), nil
}

func toolsJSON(t *testing.T, v any) []map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestConvertToolsDefersAndAddsNativeSearchTool(t *testing.T) {
	setNativeConfig(t, nil, nil)
	a := serverToolsClient("claude-opus-5-5")
	ctx := WithDeferredTools(context.Background(), []string{"mcp_b", "mcp_c"})
	list := []toolsPkg.BaseTool{stubTool{"view"}, stubTool{"mcp_b"}, stubTool{"bash"}, stubTool{"mcp_c"}}

	for name, got := range map[string][]map[string]any{
		"classic": toolsJSON(t, a.convertToolsFor(ctx, list)),
		"beta":    toolsJSON(t, a.convertToolsBetaFor(ctx, list)),
	} {
		if len(got) != 5 {
			t.Fatalf("%s: tools = %d, want 4 client + search: %v", name, len(got), got)
		}
		for _, tl := range got[:4] {
			deferred := tl["name"] == "mcp_b" || tl["name"] == "mcp_c"
			if (tl["defer_loading"] == true) != deferred {
				t.Fatalf("%s: %v defer_loading wrong", name, tl)
			}
			if _, cached := tl["cache_control"]; cached != (tl["name"] == "bash") {
				t.Fatalf("%s: cache breakpoint must be on the last loaded tool only: %v", name, tl)
			}
		}
		if got[4]["type"] != anthropicToolSearchType || got[4]["name"] != anthropicToolSearchName || got[4]["defer_loading"] != nil {
			t.Fatalf("%s: search tool = %v", name, got[4])
		}
	}
}

func TestConvertToolsIgnoresDeferralWithoutCapability(t *testing.T) {
	setNativeConfig(t, nil, nil)
	ctx := WithDeferredTools(context.Background(), []string{"mcp_b"})
	list := []toolsPkg.BaseTool{stubTool{"view"}, stubTool{"mcp_b"}}
	cases := map[string]*anthropicClient{
		"sonnet-4.5": serverToolsClient("claude-sonnet-4-5"),
		"bedrock": func() *anthropicClient {
			a := serverToolsClient("claude-opus-5-5")
			a.options.useBedrock = true
			return a
		}(),
	}
	t.Setenv(nativeToolSearchEnv, "")
	for name, a := range cases {
		got := toolsJSON(t, a.convertToolsFor(ctx, list))
		if s := mustJSON(got); strings.Contains(s, "defer_loading") || strings.Contains(s, "tool_search_tool") {
			t.Fatalf("%s: must not defer: %s", name, s)
		}
	}
	t.Setenv(nativeToolSearchEnv, "0")
	if s := mustJSON(toolsJSON(t, serverToolsClient("claude-opus-5-5").convertToolsFor(ctx, list))); strings.Contains(s, "defer_loading") {
		t.Fatalf("kill switch ignored: %s", s)
	}
}

const toolSearchTurnJSON = `{"id":"msg_ts","type":"message","role":"assistant","model":"claude-opus-5-5","content":[
{"type":"text","text":"Searching."},
{"type":"server_tool_use","id":"srvtoolu_01","name":"tool_search_tool_bm25","input":{"query":"github issues"}},
{"type":"tool_search_tool_result","tool_use_id":"srvtoolu_01","content":{"type":"tool_search_tool_search_result","tool_references":[{"type":"tool_reference","tool_name":"mcp_b"}]}},
{"type":"tool_use","id":"toolu_02","name":"mcp_b","input":{"x":"1"}}],
"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":5}}`

func TestToolSearchTurnReplaysVerbatim(t *testing.T) {
	setNativeConfig(t, nil, nil)
	a := serverToolsClient("claude-opus-5-5")
	resp := parseResponse(t, a, toolSearchTurnJSON)
	calls := ClientToolCalls(resp.ToolCalls)
	if len(calls) != 1 || calls[0].Name != "mcp_b" {
		t.Fatalf("client calls = %+v", calls)
	}
	summary, isErr, ok := ServerToolResultSummary(resp.ToolCalls, "srvtoolu_01")
	if !ok || isErr || !strings.Contains(summary, "mcp_b") {
		t.Fatalf("summary = %q %v %v", summary, isErr, ok)
	}
	history := []message.Message{
		{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "open an issue"}}},
		assistantFromResponse(resp, message.FinishReasonToolUse),
		{Role: message.Tool, Parts: []message.ContentPart{
			message.ToolResult{ToolCallID: "srvtoolu_01", Content: "server", Metadata: ServerToolResultMetadata},
			message.ToolResult{ToolCallID: "toolu_02", Name: "mcp_b", Content: "done"},
		}},
	}
	out := mustJSON(marshalMessages(t, a.convertMessages(history)))
	for _, want := range []string{`"type":"server_tool_use"`, `"type":"tool_search_tool_result"`, `"tool_name":"mcp_b"`, `"tool_use_id":"toolu_02"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("replay misses %s: %s", want, out)
		}
	}
	if strings.Contains(out, `"type":"tool_result","tool_use_id":"srvtoolu_01"`) || strings.Count(out, `"type":"tool_result"`) != 1 {
		t.Fatalf("no tool_result may answer the srvtoolu id: %s", out)
	}

	// Native tool search off (kill switch): the turn falls back to text and
	// client calls only.
	t.Setenv(nativeToolSearchEnv, "off")
	plain := mustJSON(marshalMessages(t, a.convertMessages(history)))
	if strings.Contains(plain, "server_tool_use") || strings.Contains(plain, "tool_search_tool_result") || !strings.Contains(plain, `"toolu_02"`) {
		t.Fatalf("fallback replay = %s", plain)
	}
}

// requestWith sends one request with the given context and returns the body
// and the anthropic-beta header.
func requestWith(t *testing.T, a *anthropicClient, ctx context.Context, beta bool) (map[string]any, string) {
	t.Helper()
	var header string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header = r.Header.Get("anthropic-beta")
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(okMessageJSON))
	}))
	t.Cleanup(srv.Close)
	a.betaHeader = anthropicBaseBetaHeader(a.providerOptions.model.APIModel)
	a.client = anthropic.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("k"), option.WithMaxRetries(0),
		option.WithHeader("anthropic-beta", a.betaHeader))
	if beta {
		if _, err := a.client.Beta.Messages.New(ctx, a.preparedMessagesBeta(nil, nil), a.requestOptions(ctx, true)...); err != nil {
			t.Fatal(err)
		}
	} else if _, err := a.client.Messages.New(ctx, a.preparedMessages(userMsg("hi"), nil), a.requestOptions(ctx, false)...); err != nil {
		t.Fatal(err)
	}
	return body, header
}

func TestServerToolClearingOnPreservedThinkingModels(t *testing.T) {
	setNativeConfig(t, nil, nil)
	spec := ServerToolClearing{TriggerTokens: 120000, KeepToolUses: 8, ClearAtLeastTokens: 40000}
	ctx := WithServerToolClearing(context.Background(), spec)

	a := serverToolsClient("claude-opus-5-5")
	if !a.serverToolClearingActive() {
		t.Fatal("Opus 5.5 runs preserved thinking: server clearing must be active")
	}
	for _, beta := range []bool{false, true} {
		body, header := requestWith(t, a, ctx, beta)
		cm, _ := body["context_management"].(map[string]any)
		edits, _ := cm["edits"].([]any)
		if len(edits) != 1 {
			t.Fatalf("beta=%v: context_management = %v", beta, body["context_management"])
		}
		e := edits[0].(map[string]any)
		if e["type"] != clearToolUsesEditType || e["trigger"].(map[string]any)["value"].(float64) != 120000 ||
			e["keep"].(map[string]any)["value"].(float64) != 8 || e["clear_at_least"].(map[string]any)["value"].(float64) != 40000 {
			t.Fatalf("beta=%v: edit = %v", beta, e)
		}
		if !hasBetaFlag(header, anthropicContextManagementBeta) || strings.Contains(header, "redact-thinking") {
			t.Fatalf("beta=%v: header = %q", beta, header)
		}
		if beta && !hasBetaFlag(header, anthropicFilesBeta) {
			t.Fatalf("beta path lost the files flag: %q", header)
		}
	}

	// Models without preserved thinking keep client-side clearing.
	b := serverToolsClient("claude-opus-4-8")
	if b.serverToolClearingActive() {
		t.Fatal("Opus 4.8 must keep client-side clearing")
	}
	if body, header := requestWith(t, b, ctx, false); body["context_management"] != nil || hasBetaFlag(header, anthropicContextManagementBeta) {
		t.Fatalf("Opus 4.8: unexpected context management %v / %q", body["context_management"], header)
	}

	// An explicitly configured account wins over the per-request spec.
	c := serverToolsClient("claude-opus-5-5")
	c.options.contextManagement = AnthropicContextManagement{Enabled: true, KeepToolUses: 3, TriggerTokens: 5000}
	body, _ := requestWith(t, c, ctx, false)
	e := body["context_management"].(map[string]any)["edits"].([]any)[0].(map[string]any)
	if e["keep"].(map[string]any)["value"].(float64) != 3 {
		t.Fatalf("account config must win: %v", e)
	}
}

func TestBaseBetaHeaderDropsRedactThinking(t *testing.T) {
	for _, m := range []string{"claude-opus-5-5", "claude-sonnet-4-5", "claude-fable-5-2"} {
		if h := anthropicBaseBetaHeader(m); strings.Contains(h, "redact-thinking") {
			t.Fatalf("%s: redact-thinking conflicts with display summarized: %s", m, h)
		}
	}
}

// After a history edit drops the older turns' thinking, later append-only
// requests must not put it back (no replayInFlight -> replayAll flip-flop).
func TestDroppedThinkingStaysDropped(t *testing.T) {
	setTestConfig(t)
	model := "claude-opus-5-5"
	cs := newCaptureServer(t, capturedResp{status: 200, body: okMessageJSON})
	a := cs.client(t, model, 0, anthropicOptions{reasoningEffort: "medium"})
	ctx := context.WithValue(context.Background(), toolsPkg.SessionIDContextKey, "pin-session")
	withIDs := func(h []message.Message) []message.Message {
		for i := range h {
			h[i].ID = "pin-msg-" + string(rune('a'+i))
		}
		return h
	}
	h := withIDs(twoToolLoopHistory(model))
	if _, err := a.send(ctx, h, nil); err != nil {
		t.Fatal(err)
	}
	// A shorter history (compaction / edit): not append-only.
	edited := withIDs(twoToolLoopHistory(model))
	edited[2].Parts[0] = message.ToolResult{ToolCallID: "t1", Name: "bash", Content: "CHANGED"}
	if _, err := a.send(ctx, edited, nil); err != nil {
		t.Fatal(err)
	}
	// Append-only continuation of the edited history.
	next := append(append([]message.Message{}, edited...),
		message.Message{ID: "pin-msg-z", Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "more"}}})
	if _, err := a.send(ctx, next, nil); err != nil {
		t.Fatal(err)
	}
	if len(cs.bodies) != 3 {
		t.Fatalf("requests = %d", len(cs.bodies))
	}
	if b := mustJSON(cs.bodies[0]); !strings.Contains(b, "SIGOLD") {
		t.Fatalf("first request replays everything: %s", b)
	}
	for i := 1; i < 3; i++ {
		b := mustJSON(cs.bodies[i])
		if strings.Contains(b, "SIGOLD") || !strings.Contains(b, "SIGNEW") {
			t.Fatalf("request %d must keep the old thinking out and the newer in: %s", i, b)
		}
	}
}

func TestToolSearchStreamKeepsServerBlocks(t *testing.T) {
	setNativeConfig(t, nil, nil)
	sse := sseEvent("message_start", `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":1,"output_tokens":1}}}`) +
		sseEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"srvtoolu_9","name":"tool_search_tool_bm25","input":{}}}`) +
		sseEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"query\":\"issues\"}"}}`) +
		sseEvent("content_block_stop", `{"type":"content_block_stop","index":0}`) +
		sseEvent("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_search_tool_result","tool_use_id":"srvtoolu_9","content":{"type":"tool_search_tool_search_result","tool_references":[{"type":"tool_reference","tool_name":"mcp_b"}]}}}`) +
		sseEvent("content_block_stop", `{"type":"content_block_stop","index":1}`) +
		sseEvent("content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_9","name":"mcp_b","input":{}}}`) +
		sseEvent("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"x\":\"1\"}"}}`) +
		sseEvent("content_block_stop", `{"type":"content_block_stop","index":2}`) +
		sseEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}`) +
		sseEvent("message_stop", `{"type":"message_stop"}`)
	cs := newCaptureServer(t, capturedResp{status: 200, body: sse, sse: true})
	a := serverToolsClient("claude-opus-5-5")
	a.client = anthropic.NewClient(option.WithBaseURL(cs.URL), option.WithAPIKey("k"), option.WithMaxRetries(0))
	msgs := []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "q"}}}}
	ctx := WithDeferredTools(context.Background(), []string{"mcp_b"})
	var final *ProviderResponse
	for ev := range a.stream(ctx, msgs, []toolsPkg.BaseTool{stubTool{"view"}, stubTool{"mcp_b"}}) {
		if ev.Type == EventError {
			t.Fatal(ev.Error)
		}
		if ev.Type == EventComplete {
			final = ev.Response
		}
	}
	if final == nil {
		t.Fatal("no completion")
	}
	client := ClientToolCalls(final.ToolCalls)
	if len(client) != 1 || client[0].Name != "mcp_b" || client[0].Input != `{"x":"1"}` {
		t.Fatalf("client calls = %+v", client)
	}
	p, ok := decodeThinkingPayload(final.ToolCalls[0].ThoughtSignature)
	if !ok || len(p.Raw) != 3 || !strings.Contains(string(p.Raw[1]), `"tool_name":"mcp_b"`) {
		t.Fatalf("raw turn = %+v ok=%v", p, ok)
	}
	if s := mustJSON(cs.bodies[0]["tools"]); !strings.Contains(s, `"defer_loading":true`) || !strings.Contains(s, anthropicToolSearchType) {
		t.Fatalf("request tools = %s", s)
	}
}
