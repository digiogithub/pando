package llmproxy

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/message"
)

func TestResponsesInputAndTools(t *testing.T) {
	input := json.RawMessage(`[
	 {"type":"message","role":"developer","content":[{"type":"input_text","text":"dev rules"}]},
	 {"type":"message","role":"user","content":[{"type":"input_text","text":"a"},{"type":"input_text","text":"b"}]},
	 {"type":"reasoning","summary":[]},
	 {"type":"message","role":"assistant","content":[{"type":"output_text","text":"running"}]},
	 {"type":"function_call","call_id":"c1","name":"spawn_agent","namespace":"multi_agent_v1","arguments":"{\"x\":1}"},
	 {"type":"function_call_output","call_id":"c1","output":"done"}
	]`)
	msgs, system := responsesInputToInternal(input)
	if system != "dev rules" || len(msgs) != 3 {
		t.Fatalf("system %q msgs %d", system, len(msgs))
	}
	if msgs[0].Content().Text != "a\n\nb" {
		t.Fatalf("user text %q", msgs[0].Content().Text)
	}
	calls := msgs[1].ToolCalls()
	if msgs[1].Role != message.Assistant || len(calls) != 1 || calls[0].Name != "multi_agent_v1__spawn_agent" {
		t.Fatalf("assistant: %+v", msgs[1])
	}
	if res := msgs[2].ToolResults(); len(res) != 1 || res[0].Content != "done" {
		t.Fatalf("tool result: %+v", msgs[2])
	}

	tools, refs := responsesTools([]json.RawMessage{
		json.RawMessage(`{"type":"function","name":"exec_command","parameters":{"type":"object","properties":{}}}`),
		json.RawMessage(`{"type":"namespace","name":"goals","tools":[{"type":"function","name":"create_goal","parameters":{"type":"object"}}]}`),
		json.RawMessage(`{"type":"custom","name":"apply_patch","description":"patch"}`),
		json.RawMessage(`{"type":"web_search"}`),
	})
	if len(tools) != 3 || refs["goals__create_goal"].namespace != "goals" || !refs["apply_patch"].custom {
		t.Fatalf("tools %d refs %+v", len(tools), refs)
	}
	item := responsesCallItem("fc_1", message.ToolCall{ID: "c9", Name: "apply_patch", Input: `{"input":"*** Begin Patch"}`}, refs, "completed")
	if item["type"] != "custom_tool_call" || item["input"] != "*** Begin Patch" {
		t.Fatalf("custom item %+v", item)
	}
}

func TestResponsesStreamEvents(t *testing.T) {
	prov := &fakeStreamProvider{events: []provider.ProviderEvent{
		{Type: provider.EventContentDelta, Content: "hel"},
		{Type: provider.EventContentDelta, Content: "lo"},
		{Type: provider.EventComplete, Response: &provider.ProviderResponse{
			ToolCalls: []message.ToolCall{{ID: "call_1", Name: "goals__create_goal", Input: `{"objective":"x"}`}},
			Usage:     provider.TokenUsage{InputTokens: 100, OutputTokens: 7, CacheReadTokens: 40},
		}},
	}}
	rs := &responsesStream{id: "resp_0123456789abcdef", model: models.Model{ID: "m"},
		refs: map[string]responsesToolRef{"goals__create_goal": {namespace: "goals", name: "create_goal"}}}
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/v1/responses", nil)
	rs.stream(r, rec, prov, nil, nil)
	body := rec.Body.String()
	for _, want := range []string{
		"event: response.created", "event: response.output_text.delta", `"delta":"hel"`,
		"event: response.output_text.done", `"text":"hello"`,
		`"type":"function_call"`, `"name":"create_goal"`, `"namespace":"goals"`, `"call_id":"call_1"`,
		"event: response.completed", `"input_tokens":140`, `"cached_tokens":40`, `"output_tokens":7`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s in:\n%s", want, body)
		}
	}
}
