package agent

import (
	"context"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
)

func TestWithoutNativeDuplicateTools(t *testing.T) {
	prev := config.Get()
	t.Cleanup(func() { config.SetForTests(prev) })
	list := []tools.BaseTool{
		tools.NewWebSearchTool(nil), tools.NewFetchTool(nil),
	}
	claude := models.Model{APIModel: "claude-opus-5-5", Provider: models.ProviderAnthropic}

	config.SetForTests(&config.Config{})
	if got := withoutNativeDuplicateTools(list, "coder", stubModelProvider{claude}); len(got) != len(list) {
		t.Fatalf("flag off must keep every tool, got %d", len(got))
	}
	config.SetForTests(&config.Config{NativeServerTools: &config.NativeServerTools{WebSearch: true}})
	got := withoutNativeDuplicateTools(list, "coder", stubModelProvider{claude})
	if len(got) != 1 || got[0].Info().Name != tools.FetchToolName {
		t.Fatalf("want only fetch left, got %d tools", len(got))
	}
	if got := withoutNativeDuplicateTools(list, "coder", stubModelProvider{models.Model{APIModel: "gemini-3-pro", Provider: models.ProviderGemini}}); len(got) != len(list) {
		t.Fatal("models without a native search keep Pando's search tools")
	}
	// OpenAI Responses models run the built-in web_search: Pando's is hidden.
	gpt := models.Model{APIModel: "gpt-5", Provider: models.ProviderOpenAI}
	if got := withoutNativeDuplicateTools(list, "coder", stubModelProvider{gpt}); len(got) != 1 {
		t.Fatalf("OpenAI Responses model must hide web_search, got %d tools", len(got))
	}
	// A real OpenAI client decides from its endpoint: a custom base URL never
	// uses the Responses API, so nothing native is sent and nothing is hidden.
	custom, err := provider.NewProvider(models.ProviderOpenAI, provider.WithModel(gpt), provider.WithAPIKey("k"),
		provider.WithOpenAIOptions(provider.WithOpenAIBaseURL("http://127.0.0.1:1/v1")))
	if err != nil {
		t.Fatal(err)
	}
	if got := withoutNativeDuplicateTools(list, "coder", custom); len(got) != len(list) {
		t.Fatal("custom OpenAI endpoint (Chat Completions) must keep Pando's web_search")
	}
	official, err := provider.NewProvider(models.ProviderOpenAI, provider.WithModel(gpt), provider.WithAPIKey("k"))
	if err != nil {
		t.Fatal(err)
	}
	if got := withoutNativeDuplicateTools(list, "coder", official); len(got) != 1 {
		t.Fatal("official OpenAI endpoint with the Responses API must hide Pando's web_search")
	}
	config.SetForTests(&config.Config{})
	if got := withoutNativeDuplicateTools(list, "coder", official); len(got) != len(list) {
		t.Fatal("flag off: OpenAI keeps Pando's web_search")
	}
}

// stubModelProvider is a Provider that only reports its model (no native
// web search reporter: the model-based decision applies).
type stubModelProvider struct{ m models.Model }

func (s stubModelProvider) SendMessages(context.Context, []message.Message, []tools.BaseTool) (*provider.ProviderResponse, error) {
	return nil, nil
}
func (s stubModelProvider) StreamResponse(context.Context, []message.Message, []tools.BaseTool) <-chan provider.ProviderEvent {
	return nil
}
func (s stubModelProvider) Model() models.Model { return s.m }
