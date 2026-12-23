package provider

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/message"
)

// persistedServerResults mirrors what the agent stores after a server turn:
// a tool message with one display-only result per server call.
func persistedServerResults(t *testing.T, asst message.Message) message.Message {
	t.Helper()
	results := ServerToolResults(asst.ToolCalls())
	parts := make([]message.ContentPart, 0, len(results))
	for _, r := range results {
		parts = append(parts, r)
	}
	// Simulate a save + reload: only the JSON-visible fields survive.
	raw, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	var reloaded []message.ToolResult
	if err := json.Unmarshal(raw, &reloaded); err != nil {
		t.Fatal(err)
	}
	parts = parts[:0]
	for _, r := range reloaded {
		parts = append(parts, r)
	}
	return message.Message{Role: message.Tool, Parts: parts}
}

func TestServerToolResultsPersistedAndSkippedOnReplay(t *testing.T) {
	setNativeConfig(t, &config.NativeServerTools{WebSearch: true}, nil)
	a := serverToolsClient("claude-opus-5-5")
	asst := assistantFromResponse(parseResponse(t, a, serverSearchMessageJSON), message.FinishReasonEndTurn)

	toolMsg := persistedServerResults(t, asst)
	results := toolMsg.ToolResults()
	if len(results) != 1 {
		t.Fatalf("results = %+v", results)
	}
	r := results[0]
	if r.ToolCallID != "srvtoolu_01" || r.Name != "web_search" || r.IsError || !IsServerToolResult(r) {
		t.Fatalf("result = %+v", r)
	}
	if !strings.Contains(r.Content, "Claude Shannon - Wikipedia") || !strings.Contains(r.Content, "https://") {
		t.Fatalf("summary lacks hits: %q", r.Content)
	}
	if strings.Contains(r.Content, "encrypted") {
		t.Fatalf("raw payload leaked into the stored result: %q", r.Content)
	}
	if !IsServerOnlyToolMessage(toolMsg) {
		t.Fatal("tool message holding only server results must be recognised")
	}

	// Rendering after reload: the call finds its result by id (TUI/WebUI/ACP
	// all pair tool calls with role=tool results by tool_call_id).
	found := false
	for _, tc := range asst.ToolCalls() {
		for _, res := range toolMsg.ToolResults() {
			if res.ToolCallID == tc.ID {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("server call has no persisted result after reload")
	}

	// Replay stays byte-exact: the stored results change nothing sent.
	user := message.Message{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "When was Shannon born?"}}}
	next := message.Message{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "And where?"}}}
	without := mustJSON(marshalMessages(t, a.convertMessages([]message.Message{user, asst, next})))
	with := mustJSON(marshalMessages(t, a.convertMessages([]message.Message{user, asst, toolMsg, next})))
	if with != without {
		t.Fatalf("persisted server results changed the request:\n with %s\n without %s", with, without)
	}
	bWithout, _ := json.Marshal(a.convertMessagesBeta(context.Background(), []message.Message{user, asst, next}))
	bWith, _ := json.Marshal(a.convertMessagesBeta(context.Background(), []message.Message{user, asst, toolMsg, next}))
	if string(bWith) != string(bWithout) {
		t.Fatalf("beta request changed:\n with %s\n without %s", bWith, bWithout)
	}

	// A stored result must not break pause_turn resumption.
	paused := asst
	paused.Parts = append([]message.ContentPart{}, asst.Parts...)
	for i, p := range paused.Parts {
		if _, ok := p.(message.Finish); ok {
			paused.Parts[i] = message.Finish{Reason: message.FinishReasonPauseTurn}
		}
	}
	if !a.serverReplay([]message.Message{user, paused, toolMsg}).resumesPausedTurn([]message.Message{user, paused, toolMsg}) {
		t.Fatal("trailing persisted server results must not hide a paused turn")
	}

	// Other providers skip them as well.
	o := &openaiClient{providerOptions: providerClientOptions{model: gpt5Model(), agent: string(config.AgentCoder)}}
	if s := mustJSON(o.convertMessagesToResponses([]message.Message{user, asst, toolMsg, next}, "k")); strings.Contains(s, "function_call_output") || strings.Contains(s, "srvtoolu_01") {
		t.Fatalf("responses replayed a server result: %s", s)
	}
	if s := mustJSON(o.convertMessages([]message.Message{user, asst, toolMsg, next})); strings.Contains(s, "srvtoolu_01") {
		t.Fatalf("chat completions replayed a server result: %s", s)
	}
}

func TestServerToolResultsErrorAndOpenAI(t *testing.T) {
	setNativeConfig(t, &config.NativeServerTools{WebSearch: true}, nil)
	a := serverToolsClient("claude-opus-5-5")
	errTurn := `{"id":"m","type":"message","role":"assistant","model":"claude-opus-5-5","content":[` +
		`{"type":"server_tool_use","id":"srvtoolu_e","name":"web_search","input":{"query":"q"}},` +
		`{"type":"web_search_tool_result","tool_use_id":"srvtoolu_e","content":{"type":"web_search_tool_result_error","error_code":"max_uses_exceeded"}}` +
		`],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
	asst := assistantFromResponse(parseResponse(t, a, errTurn), message.FinishReasonEndTurn)
	res := ServerToolResults(asst.ToolCalls())
	if len(res) != 1 || !res[0].IsError || !strings.Contains(res[0].Content, "max_uses_exceeded") {
		t.Fatalf("error result = %+v", res)
	}

	calls := []message.ToolCall{
		{ID: "ws_1", Name: "web_search", Type: ServerToolCallType, Input: `{"type":"search","query":"pando","sources":[{"type":"url","url":"https://example.com/a"}]}`},
		{ID: "ws_2", Name: "web_search", Type: ServerToolCallType, Input: `{"type":"open_page","url":"https://example.com/b"}`},
		{ID: "fc_1", Name: "view", Type: "function", Input: `{}`},
	}
	res = ServerToolResults(calls)
	if len(res) != 2 {
		t.Fatalf("want only server results, got %+v", res)
	}
	if !strings.Contains(res[0].Content, `"pando"`) || !strings.Contains(res[0].Content, "https://example.com/a") {
		t.Fatalf("openai search summary = %q", res[0].Content)
	}
	if res[1].Content != "Opened https://example.com/b" {
		t.Fatalf("openai open_page summary = %q", res[1].Content)
	}
}
