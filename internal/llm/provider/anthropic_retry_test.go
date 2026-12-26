package provider

import (
	"context"
	"testing"

	"github.com/digiogithub/pando/internal/message"
)

const anthropicMessageStart = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"m\",\"content\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"

const anthropicOverloadedEvent = "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n"

func anthropicStreamText(t *testing.T, a *anthropicClient) (string, *ProviderResponse, error) {
	t.Helper()
	var text string
	var resp *ProviderResponse
	var err error
	msgs := []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "hi"}}}}
	for ev := range a.stream(context.Background(), msgs, nil) {
		switch ev.Type {
		case EventContentDelta:
			text += ev.Content
		case EventComplete:
			resp = ev.Response
		case EventError:
			err = ev.Error
		}
	}
	return text, resp, err
}

// An SSE overloaded_error before any delta reaches anthropic-sdk-go as a plain
// error, not *anthropic.Error; it must still be retried.
func TestAnthropicStreamRetriesOverloadedEventBeforeOutput(t *testing.T) {
	setTestConfig(t)
	cs := newCaptureServer(t,
		capturedResp{status: 200, body: anthropicMessageStart + anthropicOverloadedEvent, sse: true},
		capturedResp{status: 200, body: okSSE, sse: true},
	)
	a := cs.client(t, "claude-opus-5-5", 0, anthropicOptions{reasoningEffort: "medium"})
	a.providerOptions.maxRetries = 2
	text, resp, err := anthropicStreamText(t, a)
	if err != nil || resp == nil || text != "ok" {
		t.Fatalf("text=%q resp=%v err=%v", text, resp, err)
	}
	if len(cs.bodies) != 2 {
		t.Fatalf("requests = %d, want 2", len(cs.bodies))
	}
}

// After a text delta, the same event must surface as an error: a retry would
// stream the text a second time.
func TestAnthropicStreamDoesNotRetryAfterOutput(t *testing.T) {
	setTestConfig(t)
	partial := anthropicMessageStart +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"par\"}}\n\n" +
		anthropicOverloadedEvent
	cs := newCaptureServer(t,
		capturedResp{status: 200, body: partial, sse: true},
		capturedResp{status: 200, body: okSSE, sse: true},
	)
	a := cs.client(t, "claude-opus-5-5", 0, anthropicOptions{reasoningEffort: "medium"})
	a.providerOptions.maxRetries = 2
	text, _, err := anthropicStreamText(t, a)
	if err == nil || text != "par" {
		t.Fatalf("text=%q err=%v", text, err)
	}
	if len(cs.bodies) != 1 {
		t.Fatalf("requests = %d, want 1", len(cs.bodies))
	}
}
