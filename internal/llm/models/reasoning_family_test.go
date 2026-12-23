package models

import (
	"slices"
	"testing"
)

func TestReasoningEffortsForGPT6AndGemini(t *testing.T) {
	tests := []struct {
		name  string
		model Model
		want  []string
		def   string
	}{
		{"gpt-6.3 astra", Model{Provider: ProviderOpenAI, APIModel: "gpt-6.3-astra"}, []string{"low", "medium", "high", "xhigh", "max"}, "medium"},
		{"gpt-6 sol via openrouter", Model{Provider: ProviderOpenRouter, APIModel: "openai/gpt-6-sol"}, []string{"low", "medium", "high", "xhigh", "max"}, "medium"},
		{"gpt-5.4 unchanged", Model{Provider: ProviderOpenAI, APIModel: "gpt-5.4"}, []string{"none", "low", "medium", "high", "xhigh"}, "medium"},
		{"gemini 3 pro", Model{Provider: ProviderGemini, APIModel: "gemini-3-pro-preview"}, []string{"low", "high"}, "high"},
		{"gemini 3.1 pro", Model{Provider: ProviderGemini, APIModel: "gemini-3.1-pro-preview"}, []string{"low", "medium", "high"}, "high"},
		{"gemini 3 flash", Model{Provider: ProviderGemini, APIModel: "gemini-3-flash-preview"}, []string{"minimal", "low", "medium", "high"}, "high"},
		{"gemini 3.8 flash", Model{Provider: ProviderGemini, APIModel: "gemini-3.8-flash"}, []string{"low", "medium", "high"}, "high"},
		{"vertex gemini 3.1 flash lite", Model{Provider: ProviderVertexAI, APIModel: "gemini-3.1-flash-lite"}, []string{"minimal", "low", "medium", "high"}, "high"},
		{"gemini 2.5 pro budget", Model{Provider: ProviderGemini, APIModel: "gemini-2.5-pro"}, []string{"low", "medium", "high"}, "medium"},
		{"gemini 2.5 flash lite none", Model{Provider: ProviderGemini, APIModel: "gemini-2.5-flash-lite"}, nil, "medium"},
		{"gemini 2.0 none", Model{Provider: ProviderGemini, APIModel: "gemini-2.0-flash"}, nil, "medium"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ReasoningEffortsFor(tc.model); !slices.Equal(got, tc.want) {
				t.Fatalf("ReasoningEffortsFor = %v, want %v", got, tc.want)
			}
			if got := DefaultReasoningEffort(tc.model); got != tc.def {
				t.Fatalf("DefaultReasoningEffort = %q, want %q", got, tc.def)
			}
		})
	}
}

func TestReasoningEffortsFromFetchAreAuthoritative(t *testing.T) {
	m := Model{Provider: ProviderAnthropic, APIModel: "claude-new-x", ReasoningEfforts: []string{"low", "high"}}
	if got := NormalizeReasoningEffort(m, "HIGH"); got != "high" {
		t.Fatalf("NormalizeReasoningEffort = %q", got)
	}
	if got := NormalizeReasoningEffort(m, "medium"); got != "" {
		t.Fatalf("medium should be rejected, got %q", got)
	}
}
