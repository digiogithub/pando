package provider

import "testing"

func TestWithProviderOptionsAppend(t *testing.T) {
	var o providerClientOptions
	WithOpenAIOptions(WithOpenAIBaseURL("http://x/v1"))(&o)
	WithOpenAIOptions(WithOpenAIResponsesAPI(true), WithOpenAIVerbosity("low"))(&o)
	if len(o.openaiOptions) != 3 {
		t.Fatalf("openai options = %d, want 3 (append, not replace)", len(o.openaiOptions))
	}
	var oo openaiOptions
	for _, f := range o.openaiOptions {
		f(&oo)
	}
	if oo.baseURL != "http://x/v1" || oo.responsesAPI == nil || !*oo.responsesAPI {
		t.Fatalf("options lost: %+v", oo)
	}

	WithAnthropicOptions(WithAnthropicCacheTTL1h(true))(&o)
	WithAnthropicOptions(WithAnthropicContextManagement(AnthropicContextManagement{Enabled: true}))(&o)
	if len(o.anthropicOptions) != 2 {
		t.Fatalf("anthropic options = %d, want 2", len(o.anthropicOptions))
	}
}
