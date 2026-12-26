package models

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestGatewayReasoningEfforts(t *testing.T) {
	cases := []struct {
		provider  ModelProvider
		id        string
		want      []string
		supported bool
		def       string
	}{
		{ProviderXAI, "grok-3-mini", []string{"low", "high"}, true, "low"},
		{ProviderXAI, "grok-3-mini-fast", []string{"low", "high"}, true, "low"},
		{ProviderXAI, "grok-4-0709", nil, false, ""},
		{ProviderXAI, "grok-4-fast-reasoning", nil, false, ""},
		{ProviderXAI, "grok-4-1-fast-reasoning", nil, false, ""},
		{ProviderXAI, "grok-4.1-fast", nil, false, ""},
		{ProviderXAI, "grok-code-fast-1", nil, false, ""},
		{ProviderXAI, "grok-4.3", []string{"none", "low", "medium"}, true, "low"},
		{ProviderXAI, "grok-4.5", []string{"low", "medium", "high"}, true, "high"},
		{ProviderXAI, "grok-4.7", []string{"low", "medium", "high", "xhigh"}, true, "high"},
		{ProviderGROQ, "openai/gpt-oss-120b", []string{"low", "medium", "high"}, true, "medium"},
		{ProviderGROQ, "qwen/qwen3-32b", []string{"none", "default"}, true, "default"},
		{ProviderGROQ, "deepseek-r1-distill-llama-70b", nil, false, ""},
	}
	for _, tc := range cases {
		m := Model{Provider: tc.provider, APIModel: tc.id, CanReason: true}
		if got := ReasoningEffortsFor(m); !slices.Equal(got, tc.want) {
			t.Errorf("%s: efforts = %v, want %v", tc.id, got, tc.want)
		}
		if got := ReasoningEffortParamSupported(m); got != tc.supported {
			t.Errorf("%s: supported = %v, want %v", tc.id, got, tc.supported)
		}
		if tc.supported {
			if got := DefaultReasoningEffort(m); got != tc.def {
				t.Errorf("%s: default = %q, want %q", tc.id, got, tc.def)
			}
		}
	}
	// The provider table wins over a wrong catalog entry.
	m := Model{Provider: ProviderXAI, APIModel: "grok-4", CanReason: true, SupportsReasoningEffort: true, ReasoningEfforts: []string{"low", "high"}}
	if ReasoningEffortParamSupported(m) {
		t.Error("grok-4 must never get reasoning_effort")
	}
	// Unknown Groq model: only a catalog effort list vouches for it.
	if ReasoningEffortParamSupported(Model{Provider: ProviderGROQ, APIModel: "llama-3.3-70b-versatile", CanReason: true}) {
		t.Error("unknown groq model must not get reasoning_effort")
	}
}

func TestGroqListingReadsMaxCompletionTokensAndReasoning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"openai/gpt-oss-120b","created":1,"context_window":131072,"max_completion_tokens":65536},{"id":"llama-3.3-70b-versatile","context_window":131072,"max_completion_tokens":32768}]}`))
	}))
	defer srv.Close()
	prev := groqModelsURL
	groqModelsURL = srv.URL
	defer func() { groqModelsURL = prev }()

	got, err := fetchGroqModels(context.Background(), "k")
	if err != nil || len(got) != 2 {
		t.Fatalf("got %v err %v", got, err)
	}
	if got[0].MaxOutputTokens != 65536 || !got[0].CanReason || !got[0].SupportsReasoningEffort {
		t.Fatalf("gpt-oss entry = %+v", got[0])
	}
	if got[1].MaxOutputTokens != 32768 || got[1].CanReason {
		t.Fatalf("llama entry = %+v", got[1])
	}
}

func TestOpenRouterListingReportsToolSupport(t *testing.T) {
	got, err := parseOpenRouterStyleModels([]byte(`{"data":[
		{"id":"a/tools","supported_parameters":["tools","reasoning"]},
		{"id":"a/plain","supported_parameters":["temperature"]},
		{"id":"a/unknown"}]}`))
	if err != nil || len(got) != 3 {
		t.Fatalf("got %v err %v", got, err)
	}
	if got[0].SupportsTools == nil || !*got[0].SupportsTools {
		t.Error("tools model must report support")
	}
	if got[1].SupportsTools == nil || *got[1].SupportsTools {
		t.Error("plain model must report no tool support")
	}
	if got[2].SupportsTools != nil {
		t.Error("no supported_parameters means unknown")
	}
}
