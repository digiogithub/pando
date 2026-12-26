package models

import (
	"strings"
	"testing"
)

func TestVertexAIModelsUseCurrentAPIModels(t *testing.T) {
	for id, m := range VertexAIGeminiModels {
		if strings.Contains(m.APIModel, "preview-0") || strings.HasPrefix(m.APIModel, "gemini-2.") {
			t.Errorf("%s uses retired API model %q", id, m.APIModel)
		}
		if m.Provider != ProviderVertexAI || !m.CanReason || m.ContextWindow == 0 || m.DefaultMaxTokens == 0 {
			t.Errorf("%s incomplete: %+v", id, m)
		}
		if len(GeminiThinkingLevels(m.APIModel)) == 0 {
			t.Errorf("%s (%s) has no thinking levels", id, m.APIModel)
		}
		if _, ok := SupportedModels()[id]; !ok {
			t.Errorf("%s not registered", id)
		}
	}
	// Legacy ids resolve to the models Google routes them to.
	if got := VertexAIGeminiModels[VertexAIGemini25].APIModel; got != "gemini-3.8-flash" {
		t.Errorf("legacy 2.5 Pro -> %q", got)
	}
	if got := VertexAIGeminiModels[VertexAIGemini25Flash].APIModel; got != "gemini-3.5-flash-lite" {
		t.Errorf("legacy 2.5 Flash -> %q", got)
	}
}

func TestGeminiShutDownPreviewsAliasCurrentModels(t *testing.T) {
	for id, want := range map[ModelID]string{
		Gemini30ProPreview:       "gemini-3.1-pro-preview",
		Gemini31FlashLitePreview: "gemini-3.1-flash-lite",
		Gemini38Flash:            "gemini-3.8-flash",
		Gemini35FlashLite:        "gemini-3.5-flash-lite",
	} {
		if got := SupportedModels()[id].APIModel; got != want {
			t.Errorf("%s APIModel = %q, want %q", id, got, want)
		}
	}
}
