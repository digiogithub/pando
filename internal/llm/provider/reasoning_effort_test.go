package provider

import (
	"testing"

	"github.com/digiogithub/pando/internal/llm/models"
	"google.golang.org/genai"
)

func TestClampReasoningEffortAcceptsMax(t *testing.T) {
	tests := map[string]string{
		"none": "none", "minimal": "minimal", "low": "low", "medium": "medium",
		"high": "high", "xhigh": "xhigh", "max": "max", "": "medium", "ultra": "medium",
	}
	for in, want := range tests {
		if got := clampReasoningEffort(in); got != want {
			t.Errorf("clampReasoningEffort(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGeminiThinkingConfigMapsEffort(t *testing.T) {
	tests := []struct {
		name, model, effort string
		level               genai.ThinkingLevel
		budget              int32
		wantNil             bool
	}{
		{"3 pro default high", "gemini-3-pro-preview", "", genai.ThinkingLevelHigh, 0, false},
		{"3 pro low", "gemini-3-pro-preview", "low", genai.ThinkingLevelLow, 0, false},
		{"3 pro medium clamps down to low", "gemini-3-pro-preview", "medium", genai.ThinkingLevelLow, 0, false},
		{"3 pro max clamps to high", "gemini-3-pro-preview", "max", genai.ThinkingLevelHigh, 0, false},
		{"3.1 pro medium", "gemini-3.1-pro-preview", "medium", genai.ThinkingLevelMedium, 0, false},
		{"3 flash minimal", "gemini-3-flash-preview", "minimal", genai.ThinkingLevelMinimal, 0, false},
		{"3 flash none -> minimal", "gemini-3-flash-preview", "none", genai.ThinkingLevelMinimal, 0, false},
		{"3.8 flash minimal -> low", "gemini-3.8-flash", "minimal", genai.ThinkingLevelLow, 0, false},
		{"2.5 pro default dynamic budget", "gemini-2.5-pro", "", "", -1, false},
		{"2.5 flash low budget", "gemini-2.5-flash", "low", "", 4096, false},
		{"2.5 flash medium budget", "gemini-2.5-flash", "medium", "", 8192, false},
		{"2.5 flash high budget is model max", "models/gemini-2.5-flash", "high", "", 24576, false},
		{"2.5 pro high budget is model max", "gemini-2.5-pro", "high", "", 32768, false},
		{"2.5 pro none keeps minimum", "gemini-2.5-pro", "none", "", 128, false},
		{"2.5 flash-lite none", "gemini-2.5-flash-lite", "high", "", 0, true},
		{"2.0 none", "gemini-2.0-flash", "high", "", 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := geminiThinkingConfig(tc.model, tc.effort)
			if tc.wantNil {
				if got != nil {
					t.Fatalf("got %+v, want nil", got)
				}
				return
			}
			if got == nil || !got.IncludeThoughts {
				t.Fatalf("got %+v", got)
			}
			if tc.budget != 0 {
				if got.ThinkingBudget == nil || *got.ThinkingBudget != tc.budget || got.ThinkingLevel != "" {
					t.Fatalf("budget = %v level = %q, want %d", got.ThinkingBudget, got.ThinkingLevel, tc.budget)
				}
				return
			}
			if got.ThinkingLevel != tc.level || got.ThinkingBudget != nil {
				t.Fatalf("level = %q budget = %v, want %q", got.ThinkingLevel, got.ThinkingBudget, tc.level)
			}
		})
	}
}

func TestReasoningEffortOptionsPerProvider(t *testing.T) {
	tests := []struct {
		name       string
		model      models.Model
		effort     string
		wantOpenAI string
		wantGemini string
	}{
		{"openrouter reasoning", models.Model{Provider: models.ProviderOpenRouter, CanReason: true}, "high", "high", ""},
		{"openrouter non-reasoning", models.Model{Provider: models.ProviderOpenRouter}, "high", "", ""},
		{"xai", models.Model{Provider: models.ProviderXAI, CanReason: true}, "low", "low", ""},
		{"groq", models.Model{Provider: models.ProviderGROQ, CanReason: true}, "none", "none", ""},
		{"openai-compatible gpt-6 max", models.Model{Provider: models.ProviderOpenAICompatible, CanReason: true}, "max", "max", ""},
		{"gemini", models.Model{Provider: models.ProviderGemini}, "medium", "", "medium"},
		{"vertex", models.Model{Provider: models.ProviderVertexAI}, "low", "", "low"},
		{"openai handled elsewhere", models.Model{Provider: models.ProviderOpenAI, CanReason: true}, "high", "", ""},
		{"anthropic handled elsewhere", models.Model{Provider: models.ProviderAnthropic, CanReason: true}, "high", "", ""},
		{"empty effort", models.Model{Provider: models.ProviderGemini}, "", "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var opts providerClientOptions
			for _, o := range ReasoningEffortOptions(tc.model, tc.effort) {
				o(&opts)
			}
			var oai openaiOptions
			for _, o := range opts.openaiOptions {
				o(&oai)
			}
			var gem geminiOptions
			for _, o := range opts.geminiOptions {
				o(&gem)
			}
			if oai.reasoningEffort != tc.wantOpenAI {
				t.Errorf("openai effort = %q, want %q", oai.reasoningEffort, tc.wantOpenAI)
			}
			if gem.reasoningEffort != tc.wantGemini {
				t.Errorf("gemini effort = %q, want %q", gem.reasoningEffort, tc.wantGemini)
			}
		})
	}
}
