package agent

import (
	"testing"

	"github.com/digiogithub/pando/internal/rag"
)

// The enricher searches through memory_search; the tools it supersedes would
// only add schema tokens and redundant round trips to a time-boxed loop.
func TestContextEnricherAgentToolsUseMemorySearch(t *testing.T) {
	names := map[string]bool{}
	for _, tool := range ContextEnricherAgentTools(&rag.RemembrancesService{}, nil) {
		names[tool.Info().Name] = true
	}
	for _, want := range []string{"memory_search", "kb_get_document", "code_find_symbol", "view", "grep"} {
		if !names[want] {
			t.Errorf("enricher tools missing %q", want)
		}
	}
	for _, old := range []string{"kb_search_documents", "search_events", "hybrid_search_remembrances", "recall", "memory_write", "kb_add_document"} {
		if names[old] {
			t.Errorf("enricher tools should not include %q", old)
		}
	}
}
