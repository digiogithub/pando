package provider

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/message"
)

func TestRequestAutoRouteSkipsSystemUpdates(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Prompt string `json:"prompt"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = body.Prompt
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session_token":  "t",
			"expires_at":     time.Now().Add(time.Hour).Unix(),
			"selected_model": map[string]any{"id": "pando-test-unlisted-model", "name": "Picked"},
		})
	}))
	t.Cleanup(server.Close)
	c := newTestCopilotClient(t, server.URL, autoModel(), "")
	notice := message.Message{Role: message.User, Parts: []message.ContentPart{
		message.TextContent{Text: "<system-update>\nContext usage: 75%.\n</system-update>"}}}
	if _, err := c.requestAutoRoute(sessionContext("s-skip"), []message.Message{userMessage("fix the bug"), notice}); err != nil {
		t.Fatalf("requestAutoRoute: %v", err)
	}
	if got != "fix the bug" {
		t.Fatalf("routing prompt = %q, want the real user prompt", got)
	}
}
