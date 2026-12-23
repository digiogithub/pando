package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/message"
)

func serverSearchCall(id string) message.ToolCall {
	return message.ToolCall{ID: id, Name: "web_search", Type: provider.ServerToolCallType, Finished: true,
		Input: `{"type":"search","query":"pando","sources":[{"type":"url","url":"https://example.com/a"}]}`}
}

// Results of provider-executed calls are stored as tool results so a reload
// shows every call closed, without changing the run.
func TestServerToolResultsPersisted(t *testing.T) {
	env := newAutoEnv(t, withAutoConfig(func(c *config.ModelAutoModeConfig) { c.Enabled = false }))
	sid := env.session("srv-persist", autoCoder)

	env.provs[autoCoder].respond = func(call int, _ []message.Message) []provider.ProviderEvent {
		switch call {
		case 0: // server search + a client call in the same turn
			return []provider.ProviderEvent{{Type: provider.EventComplete, Response: &provider.ProviderResponse{
				ToolCalls: []message.ToolCall{
					serverSearchCall("ws_1"),
					{ID: "c1", Name: "echo", Input: `{}`, Type: "function", Finished: true},
				},
				FinishReason: message.FinishReasonToolUse,
			}}}
		case 1: // server-only turn that ends the run
			return []provider.ProviderEvent{{Type: provider.EventComplete, Response: &provider.ProviderResponse{
				Content:      "answer",
				ToolCalls:    []message.ToolCall{serverSearchCall("ws_2")},
				FinishReason: message.FinishReasonEndTurn,
			}}}
		}
		return textReply("unexpected")
	}
	env.run(sid, "search for pando")

	if got := env.provs[autoCoder].callCount(); got != 2 {
		t.Fatalf("provider calls = %d, want 2 (stored server results must not trigger a request)", got)
	}
	if got := env.tool.runs(); got != 1 {
		t.Fatalf("client tool runs = %d, want 1 (server calls never run locally)", got)
	}

	// Reload: every tool call, server or client, has a stored result.
	msgs, _ := env.msgs.List(context.Background(), sid)
	results := map[string]message.ToolResult{}
	var toolMsgs []message.Message
	for _, m := range msgs {
		if m.Role == message.Tool {
			toolMsgs = append(toolMsgs, m)
			for _, r := range m.ToolResults() {
				results[r.ToolCallID] = r
			}
		}
	}
	for _, id := range []string{"ws_1", "c1", "ws_2"} {
		if _, ok := results[id]; !ok {
			t.Fatalf("no stored result for %s: %+v", id, results)
		}
	}
	if r := results["ws_1"]; !provider.IsServerToolResult(r) || !strings.Contains(r.Content, "https://example.com/a") {
		t.Fatalf("server result = %+v", r)
	}
	if provider.IsServerToolResult(results["c1"]) {
		t.Fatal("client result marked as server result")
	}
	if len(toolMsgs) != 2 || provider.IsServerOnlyToolMessage(toolMsgs[0]) || !provider.IsServerOnlyToolMessage(toolMsgs[1]) {
		t.Fatalf("tool messages = %+v", toolMsgs)
	}

	// The history normaliser keeps the real result (no "interrupted"
	// placeholder), and a session ending on server results needs no
	// continuation prompt after compaction.
	normalized := sanitizeToolCallHistory(msgs)
	for _, m := range normalized {
		for _, r := range m.ToolResults() {
			if r.ToolCallID == "ws_2" && r.Content == "Tool execution was interrupted" {
				t.Fatal("persisted server result replaced by the interrupted placeholder")
			}
		}
	}
	if summaryNeedsContinuationPrompt(msgs) {
		t.Fatal("server-only trailing results must not ask for a continuation")
	}
}
