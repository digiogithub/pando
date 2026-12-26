package provider

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

func TestAnthropicHeadersIdentifyPando(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"m","type":"message","role":"assistant","model":"x","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	defer srv.Close()

	opts := append([]option.RequestOption{option.WithBaseURL(srv.URL), option.WithAPIKey("k"), option.WithMaxRetries(0)}, anthropicHeaders("b1")...)
	client := anthropic.NewClient(opts...)
	if _, err := client.Messages.New(t.Context(), anthropic.MessageNewParams{
		Model:     "x",
		MaxTokens: 8,
		Messages:  []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock("hi"))},
	}); err != nil {
		t.Fatal(err)
	}
	if ua := got.Get("User-Agent"); !strings.HasPrefix(ua, "pando/") {
		t.Errorf("User-Agent = %q, want pando/...", ua)
	}
	for _, h := range []string{"x-app", "X-Claude-Code-Session-Id"} {
		if v := got.Get(h); v != "" {
			t.Errorf("unexpected Claude Code header %s = %q", h, v)
		}
	}
	if b := got.Get("anthropic-beta"); b != "b1" {
		t.Errorf("anthropic-beta = %q", b)
	}
}
