package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/message"
)

func TestAnthropicFinishReasonMapping(t *testing.T) {
	a := &anthropicClient{}
	cases := map[string]message.FinishReason{
		"end_turn":                      message.FinishReasonEndTurn,
		"refusal":                       message.FinishReasonRefusal,
		"pause_turn":                    message.FinishReasonPauseTurn,
		"model_context_window_exceeded": message.FinishReasonContextExceeded,
		"something_new":                 message.FinishReasonUnknown,
	}
	for in, want := range cases {
		if got := a.finishReason(in); got != want {
			t.Errorf("finishReason(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestStopDetailsText(t *testing.T) {
	got := stopDetailsText(`{"stop_reason":"refusal","stop_details":{"type":"refusal","category":"bio","explanation":"declined"}}`)
	if got != "bio: declined" {
		t.Fatalf("got %q", got)
	}
	if stopDetailsText(`{"stop_reason":"end_turn"}`) != "" || stopDetailsText("") != "" || stopDetailsText("{") != "" {
		t.Fatal("no details must give an empty string")
	}
}

func refusalSSE(stopReason, details string) string {
	return "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"m\",\"content\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"" + stopReason + "\"" + details + "},\"usage\":{\"output_tokens\":1}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
}

func TestStreamSurfacesRefusalAndDetails(t *testing.T) {
	setTestConfig(t)
	body := refusalSSE("refusal", `,"stop_details":{"type":"refusal","category":"cyber","explanation":"not allowed"}`)
	cs := newCaptureServer(t, capturedResp{status: 200, body: body, sse: true})
	a := cs.client(t, "claude-opus-5-5", 0, anthropicOptions{reasoningEffort: "medium"})
	var resp *ProviderResponse
	for ev := range a.stream(context.Background(), []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "hi"}}}}, nil) {
		if ev.Type == EventError {
			t.Fatalf("stream error: %v", ev.Error)
		}
		if ev.Type == EventComplete {
			resp = ev.Response
		}
	}
	if resp == nil {
		t.Fatal("no complete event")
	}
	if resp.FinishReason != message.FinishReasonRefusal {
		t.Fatalf("finish = %q, want refusal", resp.FinishReason)
	}
	if !strings.Contains(resp.StopDetails, "cyber") || !strings.Contains(resp.StopDetails, "not allowed") {
		t.Fatalf("details = %q", resp.StopDetails)
	}
}

func TestOpenAIContentFilterIsRefusal(t *testing.T) {
	if got := (&openaiClient{}).finishReason("content_filter"); got != message.FinishReasonRefusal {
		t.Fatalf("chat content_filter = %q", got)
	}
	if got := responsesStatusFinishReason("incomplete", "content_filter"); got != message.FinishReasonRefusal {
		t.Fatalf("responses content_filter = %q", got)
	}
}
