package prompt

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The legacy fallback must be the template text itself, so the two prompts of
// the context enricher cannot drift apart.
func TestContextEnricherAgentPromptMatchesTemplate(t *testing.T) {
	t.Parallel()
	got := ContextEnricherAgentPrompt("")
	assert.NotContains(t, got, "{{", "fallback must not carry template actions")
	assert.Contains(t, got, "memory_search")
	assert.Contains(t, got, "NO_RELEVANT_CONTEXT")
	assert.Contains(t, got, "<enriched_context>")
	for _, old := range []string{"hybrid_search_remembrances", "search_events", "kb_search_documents", "recall"} {
		assert.NotContains(t, got, old, "enricher prompt should not name the superseded tool %q", old)
	}
	assert.NotEqual(t, contextEnricherAgentPromptMinimal, got, "embedded template should be found")
}

func TestStripLeadingTemplateComment(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "body", stripLeadingTemplateComment("{{/* note */}}\nbody\n"))
	assert.Equal(t, "body", stripLeadingTemplateComment("body"))
}

// The read-only enricher must not get the shared knowledge-management section,
// which tells agents to save decisions with memory_write.
func TestContextEnricherSkipsRemembrancesCapability(t *testing.T) {
	t.Parallel()
	data := &PromptData{
		AgentName:       "context-enricher",
		Provider:        "anthropic",
		HasRemembrances: true,
		WorkingDir:      "/test",
		Platform:        "linux",
		Date:            "2026-12-24",
	}
	result, err := NewPromptBuilder("context-enricher", "anthropic", data, nil).Build(context.Background())
	require.NoError(t, err)
	assert.Contains(t, result, "context-retrieval agent")
	assert.False(t, strings.Contains(result, "# Knowledge Management"),
		"retrieval-only agent must not get the remembrances capability section")
}
