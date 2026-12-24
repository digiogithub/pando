package server

import (
	"testing"

	rag "github.com/digiogithub/pando/internal/rag"
)

// MCP clients (Claude Code, Codex, subagents) get the same unified recall pair
// that Pando's own agents and the AGENTS.md template name.
func TestBuildRemembrancesLLMToolsIncludesUnifiedPair(t *testing.T) {
	names := map[string]bool{}
	for _, tool := range buildRemembrancesLLMTools(&rag.RemembrancesService{}) {
		names[tool.Info().Name] = true
	}
	for _, want := range []string{"memory_search", "memory_write", "kb_search_documents", "kb_add_document"} {
		if !names[want] {
			t.Errorf("remembrances tools missing %q", want)
		}
	}
}
