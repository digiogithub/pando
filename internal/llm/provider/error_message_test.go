package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	anthropicoption "github.com/anthropics/anthropic-sdk-go/option"
	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
)

// TestPresentError runs the real SDK clients against a server that refuses.
func TestPresentError(t *testing.T) {
	long := strings.Repeat("x", 2000)
	cases := map[string]struct {
		status     int
		body, want string
	}{
		"error object":    {400, `{"error":{"message":"The model is not\n allowed","type":"invalid","code":"x"}}`, "The model is not allowed (400 Bad Request)"},
		"message at root": {403, `{"statusCode":403,"message":"No budget left"}`, "No budget left (403 Forbidden)"},
		"error as text":   {400, `{"error":"bad key"}`, "bad key (400 Bad Request)"},
		"no message":      {400, `{"detail":[1,2]}`, "the model provider answered 400 Bad Request"},
		"not JSON":        {400, `<html>secret-proxy.internal</html>`, "the model provider answered 400 Bad Request"},
		"too long":        {400, `{"error":{"message":"` + long + `"}}`, strings.Repeat("x", maxErrorMessage) + "… (400 Bad Request)"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			oc := openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("k"), option.WithMaxRetries(0))
			stream := oc.Chat.Completions.NewStreaming(context.Background(), openai.ChatCompletionNewParams{Model: "m"})
			for stream.Next() {
			}
			ac := anthropic.NewClient(anthropicoption.WithBaseURL(srv.URL), anthropicoption.WithAPIKey("k"), anthropicoption.WithMaxRetries(0))
			_, aerr := ac.Messages.New(context.Background(), anthropic.MessageNewParams{Model: "m", MaxTokens: 1})

			for sdk, err := range map[string]error{"openai": stream.Err(), "anthropic": aerr} {
				if err == nil {
					t.Fatalf("%s: no error", sdk)
				}
				got := PresentError(err)
				if got.Error() != tc.want {
					t.Errorf("%s: %q, want %q", sdk, got, tc.want)
				}
				if again := PresentError(err); again.Error() != tc.want {
					t.Errorf("%s: a second call gives %q", sdk, again)
				}
				wrapped := fmt.Errorf("first: %w; then: %w. Log in again", fmt.Errorf("a: %w", err), err)
				if w := PresentError(wrapped); w.Error() != "first: a: "+tc.want+"; then: "+tc.want+". Log in again" {
					t.Errorf("%s: what surrounds the answer is lost: %q", sdk, w)
				}
				if !errors.Is(got, err) || ClassifyError(got) != ClassifyError(err) {
					t.Errorf("%s: the original error is lost", sdk)
				}
			}
		})
	}

	plain := errors.New("context canceled by test")
	if PresentError(plain) != plain || PresentError(nil) != nil {
		t.Error("an error that is not an HTTP answer must not change")
	}
}
