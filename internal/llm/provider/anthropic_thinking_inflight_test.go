package provider

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/message"
)

// twoToolLoopHistory is: user, [assistant t1 + thinking SIGOLD, result], user,
// [assistant t2 + thinking SIGNEW, result]: an older finished turn and a
// running tool loop.
func twoToolLoopHistory(model string) []message.Message {
	call := func(id, sig string) message.ToolCall {
		return message.ToolCall{ID: id, Name: "bash", Input: `{"command":"ls"}`, Finished: true,
			ThoughtSignature: encodeThinkingPayload(model, []replayBlock{{Type: "thinking", Thinking: "th-" + sig, Signature: sig}})}
	}
	res := func(id string) message.Message {
		return message.Message{Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: id, Name: "bash", Content: "out"}}}
	}
	return []message.Message{
		{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "do it"}}},
		{Role: message.Assistant, Parts: []message.ContentPart{call("t1", "SIGOLD")}},
		res("t1"),
		{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "and now?"}}},
		{Role: message.Assistant, Parts: []message.ContentPart{call("t2", "SIGNEW")}},
		res("t2"),
	}
}

func TestReplayInFlightKeepsRunningToolLoopThinkingOnly(t *testing.T) {
	model := "claude-opus-5-5"
	a := &anthropicClient{providerOptions: providerClientOptions{model: models.Model{APIModel: model}}}
	h := twoToolLoopHistory(model)
	// A completed earlier turn followed by a new user message: nothing in flight.
	done := append(append([]message.Message{}, h...),
		message.Message{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "next"}}})

	all := mustJSON(a.convertMessagesWith(h, replayAll))
	if !strings.Contains(all, "SIGOLD") || !strings.Contains(all, "SIGNEW") {
		t.Fatalf("replayAll must keep both: %s", all)
	}
	inflight := mustJSON(a.convertMessagesWith(h, replayInFlight))
	if strings.Contains(inflight, "SIGOLD") || !strings.Contains(inflight, "SIGNEW") {
		t.Fatalf("replayInFlight must keep only the running loop's thinking: %s", inflight)
	}
	if got := countThinking(a.convertMessagesWith(done, replayInFlight)); got != 0 {
		t.Fatalf("no turn is in flight after a new user message, got %d thinking blocks", got)
	}
	if got := countThinking(a.convertMessagesWith(h, replayNone)); got != 0 {
		t.Fatalf("replayNone left %d blocks", got)
	}
}

func TestSendRetryKeepsInFlightThinkingBeforeStrippingAll(t *testing.T) {
	setTestConfig(t)
	model := "claude-opus-5-5"
	bad := capturedResp{status: 400, body: `{"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.0: Invalid ` + "`signature`" + ` in ` + "`thinking`" + ` block"}}`}
	cs := newCaptureServer(t, bad, bad, capturedResp{status: 200, body: okMessageJSON})
	a := cs.client(t, model, 0, anthropicOptions{reasoningEffort: "medium"})
	if _, err := a.send(context.Background(), twoToolLoopHistory(model), nil); err != nil {
		t.Fatal(err)
	}
	if len(cs.bodies) != 3 {
		t.Fatalf("requests = %d, want 3 (all, in-flight only, none)", len(cs.bodies))
	}
	r0, r1, r2 := mustJSON(cs.bodies[0]), mustJSON(cs.bodies[1]), mustJSON(cs.bodies[2])
	if !strings.Contains(r0, "SIGOLD") || !strings.Contains(r0, "SIGNEW") {
		t.Fatalf("first request should replay everything: %s", r0)
	}
	if strings.Contains(r1, "SIGOLD") || !strings.Contains(r1, "SIGNEW") {
		t.Fatalf("second request must keep only the in-flight turn: %s", r1)
	}
	if strings.Contains(r2, "SIG") {
		t.Fatalf("third request must carry no thinking: %s", r2)
	}
}

func TestNonAppendOnlyHistoryStillSendsInFlightThinking(t *testing.T) {
	setTestConfig(t)
	model := "claude-opus-5-5"
	cs := newCaptureServer(t, capturedResp{status: 200, body: okMessageJSON})
	a := cs.client(t, model, 0, anthropicOptions{reasoningEffort: "medium"})
	ctx := context.Background()
	h := twoToolLoopHistory(model)
	a.shouldReplayThinking(ctx, h) // record history
	// Edit an earlier tool result: the history is no longer append-only.
	edited := twoToolLoopHistory(model)
	edited[2].Parts[0] = message.ToolResult{ToolCallID: "t1", Name: "bash", Content: "CHANGED"}
	if _, err := a.send(ctx, edited, nil); err != nil {
		t.Fatal(err)
	}
	body := mustJSON(cs.bodies[0])
	if strings.Contains(body, "SIGOLD") || !strings.Contains(body, "SIGNEW") {
		t.Fatalf("non-append-only: strip the old turn, keep the in-flight turn: %s", body)
	}
}

func TestInterleavedThinkingKeepsOriginalOrder(t *testing.T) {
	model := "claude-opus-5-5"
	var msg anthropic.Message
	raw := `{"id":"m","type":"message","role":"assistant","model":"m","content":[
		{"type":"thinking","thinking":"a","signature":"S0"},
		{"type":"text","text":"hello"},
		{"type":"tool_use","id":"t1","name":"a","input":{}},
		{"type":"thinking","thinking":"b","signature":"S1"},
		{"type":"tool_use","id":"t2","name":"b","input":{}}],
		"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}`
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		t.Fatal(err)
	}
	a := &anthropicClient{providerOptions: providerClientOptions{model: models.Model{APIModel: model}}}
	calls := a.toolCalls(msg)
	p, ok := decodeThinkingPayload(calls[0].ThoughtSignature)
	if !ok || len(p.Blocks) != 2 || p.Blocks[1].Signature != "S1" || p.Blocks[1].At != 1 || p.Blocks[0].At != 0 {
		t.Fatalf("payload must keep the interleaved block with its position: %+v ok=%v", p, ok)
	}
	asst := message.Message{Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "hello"}, calls[0], calls[1]}}
	user := message.Message{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "q"}}}
	out := a.convertMessagesWith([]message.Message{user, asst}, replayAll)
	var arr []struct {
		Content []map[string]any `json:"content"`
	}
	_ = json.Unmarshal([]byte(mustJSON(out)), &arr)
	var order []string
	for _, b := range arr[1].Content {
		order = append(order, b["type"].(string))
	}
	if got := strings.Join(order, ","); got != "thinking,text,tool_use,thinking,tool_use" {
		t.Fatalf("block order = %s", got)
	}
}

func TestBetaNoPrefillAppendsContinueAndMarksCache(t *testing.T) {
	a := &anthropicClient{providerOptions: providerClientOptions{model: models.Model{APIModel: "claude-opus-5-5"}}}
	h := []message.Message{
		{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "q"}}},
		{Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "partial"}}},
	}
	out := a.convertMessagesBeta(context.Background(), h)
	last := out[len(out)-1]
	if last.Role != anthropic.BetaMessageParamRoleUser {
		t.Fatalf("beta path sent a trailing assistant message: role=%s", last.Role)
	}
	raw := mustJSON(last)
	if !strings.Contains(raw, continuePrefill) || !strings.Contains(raw, "cache_control") {
		t.Fatalf("appended turn missing text or cache breakpoint: %s", raw)
	}
	legacy := &anthropicClient{providerOptions: providerClientOptions{model: models.Model{APIModel: "claude-3-7-sonnet-20250219"}}}
	lo := legacy.convertMessagesBeta(context.Background(), h)
	if lo[len(lo)-1].Role != anthropic.BetaMessageParamRoleAssistant {
		t.Fatal("legacy models keep prefill behaviour on the beta path")
	}
}
