package project

import (
	"testing"

	acpsdk "github.com/madeindigio/acp-go-sdk"
)

func TestSessionRuntimeFromNewSession(t *testing.T) {
	model, persona := sessionRuntimeFromNewSession(acpsdk.NewSessionResponse{})
	if model != "" || persona != "" {
		t.Fatalf("empty response = (%q, %q)", model, persona)
	}
	model, persona = sessionRuntimeFromNewSession(acpsdk.NewSessionResponse{
		Models: &acpsdk.SessionModelState{CurrentModelId: acpsdk.ModelId("anthropic.claude-x")},
		Meta:   map[string]any{"currentPersonaId": "reviewer", "availablePersonas": []any{}},
	})
	if model != "anthropic.claude-x" || persona != "reviewer" {
		t.Fatalf("runtime = (%q, %q)", model, persona)
	}
	// Non-string persona meta is ignored.
	_, persona = sessionRuntimeFromNewSession(acpsdk.NewSessionResponse{Meta: map[string]any{"currentPersonaId": 3}})
	if persona != "" {
		t.Fatalf("non-string persona = %q", persona)
	}
}
