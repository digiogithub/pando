package prompt

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/digiogithub/pando/internal/llm/models"
)

func TestBuildPromptCompactProfile(t *testing.T) {
	longContext := strings.Repeat("x", 10_000)
	full, err := BuildPrompt(context.Background(), "coder", "ollama", nil,
		WithEnvironment("/test", false, "linux", "2026-12-26"),
		WithTools([]string{"bash", "edit", "view", "tool_search", "fetch", "cache_read"}),
		WithContextFiles([]ContextFile{{Path: "AGENTS.md", Content: longContext}}),
		WithCompactProfile(false))
	require.NoError(t, err)

	compact, err := BuildPrompt(context.Background(), "coder", "ollama", nil,
		WithEnvironment("/test", false, "linux", "2026-12-26"),
		WithTools([]string{"bash", "edit", "view", "tool_search", "fetch", "cache_read"}),
		WithContextFiles([]ContextFile{{Path: "AGENTS.md", Content: longContext}}),
		WithSkills("## Available Skills\n- demo", nil),
		WithCompactProfile(true))
	require.NoError(t, err)

	assert.Less(t, len(compact), len(full)-5000, "compact prompt should be much shorter")
	assert.Contains(t, compact, "<tool_call>")
	assert.Contains(t, compact, "tool_search")
	assert.Contains(t, compact, "Working directory: /test")
	assert.Contains(t, compact, "truncated for the compact profile")
	assert.Contains(t, compact, "Available Skills")
	assert.NotContains(t, compact, "cache_read", "non-core tool guidance must be left out")
}

func TestBuildPromptCompactProfileAutoFromModelWindow(t *testing.T) {
	models.RegisterDynamicModel(models.Model{ID: "ollama.tiny-test", Provider: models.ProviderOllama, APIModel: "tiny-test", ContextWindow: 8192})
	models.RegisterDynamicModel(models.Model{ID: "ollama.huge-test", Provider: models.ProviderOllama, APIModel: "huge-test", ContextWindow: 262144})
	t.Cleanup(func() { models.ForgetModelsOfProviders(models.ProviderOllama) })

	small, err := BuildPrompt(context.Background(), "coder", models.ProviderOllama, nil, WithModel("tiny-test"))
	require.NoError(t, err)
	assert.Contains(t, small, "<tool_call>")

	big, err := BuildPrompt(context.Background(), "coder", models.ProviderOllama, nil, WithModel("huge-test"))
	require.NoError(t, err)
	assert.NotContains(t, big, "<tool_call>{\"name\": \"TOOL\"")

	// Utility agents keep their own minimal prompt.
	title, err := BuildPrompt(context.Background(), "title", models.ProviderOllama, nil, WithModel("tiny-test"))
	require.NoError(t, err)
	assert.NotContains(t, title, "<tool_call>")
}

func TestTruncateWithNoteKeepsUTF8(t *testing.T) {
	s := strings.Repeat("é", 10)
	out := truncateWithNote(s, 5)
	assert.True(t, strings.HasPrefix(out, "éé"))
	assert.NotContains(t, out[:4], "�")
}
