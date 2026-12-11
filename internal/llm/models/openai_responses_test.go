package models

import "testing"

func TestOpenAIModelUsesResponsesAPI(t *testing.T) {
	yes := []string{"gpt-5", "gpt-5.1", "gpt-5-mini", "gpt-6-sol", "o1", "o3", "o3-mini", "o4-mini", "o1-pro", "gpt-5-codex", "codex-mini-latest", "openai.gpt-5", "OpenAI/GPT-5.2"}
	no := []string{"gpt-4o", "gpt-4.1", "gpt-4.5-preview", "o1-mini", "o1-preview", "", "ollama-model", "omni-moderation"}
	for _, m := range yes {
		if !OpenAIModelUsesResponsesAPI(m) {
			t.Errorf("%q should use the Responses API", m)
		}
	}
	for _, m := range no {
		if OpenAIModelUsesResponsesAPI(m) {
			t.Errorf("%q should not use the Responses API", m)
		}
	}
}

func TestOpenAIModelSupportsVerbosity(t *testing.T) {
	if !OpenAIModelSupportsVerbosity("gpt-5.1") || !OpenAIModelSupportsVerbosity("gpt-6-sol") {
		t.Error("gpt-5/gpt-6 should support verbosity")
	}
	for _, m := range []string{"gpt-5-codex", "gpt-5-chat-latest", "o3", "gpt-4o"} {
		if OpenAIModelSupportsVerbosity(m) {
			t.Errorf("%q should not support verbosity", m)
		}
	}
}
