package agent

import (
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/tools"
)


func TestWithoutNativeDuplicateTools(t *testing.T) {
	prev := config.Get()
	t.Cleanup(func() { config.SetForTests(prev) })
	list := []tools.BaseTool{
		tools.NewBraveSearchTool(nil), tools.NewExaSearchTool(nil), tools.NewPerplexitySearchTool(nil), tools.NewFetchTool(nil),
	}
	claude := models.Model{APIModel: "claude-opus-5-5", Provider: models.ProviderAnthropic}

	config.SetForTests(&config.Config{})
	if got := withoutNativeDuplicateTools(list, "coder", claude); len(got) != len(list) {
		t.Fatalf("flag off must keep every tool, got %d", len(got))
	}
	config.SetForTests(&config.Config{NativeServerTools: &config.NativeServerTools{WebSearch: true}})
	got := withoutNativeDuplicateTools(list, "coder", claude)
	if len(got) != 1 || got[0].Info().Name != tools.FetchToolName {
		t.Fatalf("want only fetch left, got %d tools", len(got))
	}
	if got := withoutNativeDuplicateTools(list, "coder", models.Model{APIModel: "gpt-5", Provider: models.ProviderOpenAI}); len(got) != len(list) {
		t.Fatal("non-Anthropic models keep Pando's search tools")
	}
}
