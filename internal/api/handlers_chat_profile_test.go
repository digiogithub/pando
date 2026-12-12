package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/config"
)

func TestChatRejectsUnknownProfile(t *testing.T) {
	s := &Server{}
	for name, handler := range map[string]http.HandlerFunc{"chat": s.handleChat, "stream": s.handleChatStream} {
		rec := httptest.NewRecorder()
		handler(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"prompt":"hi","profile":"vioce"}`)))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "unknown profile") {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	if !validChatProfile("") || !validChatProfile("voice") {
		t.Fatal("empty and voice must be valid")
	}
}

func TestVoiceModelDefaultAndOverride(t *testing.T) {
	prev := config.Get()
	t.Cleanup(func() { config.SetForTests(prev) })
	config.SetForTests(&config.Config{})
	if got := config.VoiceModel(); got != config.DefaultVoiceModel {
		t.Fatalf("default = %s", got)
	}
	config.SetForTests(&config.Config{Voice: config.VoiceConfig{Model: "openai.gpt-x"}})
	if got := config.VoiceModel(); got != "openai.gpt-x" {
		t.Fatalf("override = %s", got)
	}
}
