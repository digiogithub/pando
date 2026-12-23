package prompt

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuilderFamilyTemplateSelection(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		model    string
		contains string // expected content from family-specific template
	}{
		{
			name:     "claude-4-uses-family-template",
			provider: "anthropic",
			model:    "claude-opus-4-6",
			contains: "Claude 4",
		},
		{
			name:     "claude-5-uses-family-template",
			provider: "anthropic",
			model:    "claude-opus-5-5",
			contains: "Claude 5",
		},
		{
			name:     "gpt-6-uses-family-template",
			provider: "openai",
			model:    "gpt-6.2",
			contains: "GPT-6",
		},
		{
			name:     "copilot-claude-5-falls-back-to-anthropic",
			provider: "copilot",
			model:    "claude-sonnet-5-5",
			contains: "Claude 5",
		},
		{
			name:     "copilot-gpt-5-falls-back-to-openai",
			provider: "copilot",
			model:    "gpt-5.4",
			contains: "GPT-5",
		},
		{
			name:     "bedrock-claude-4-falls-back-to-anthropic",
			provider: "bedrock",
			model:    "claude-sonnet-4-20250514",
			contains: "Claude 4",
		},
		{
			name:     "azure-o3-falls-back-to-openai",
			provider: "azure",
			model:    "o3",
			contains: "Reasoning Model",
		},
		{
			name:     "claude-3-uses-family-template",
			provider: "anthropic",
			model:    "claude-3-haiku-20240307",
			contains: "Claude 3",
		},
		{
			name:     "o-series-uses-family-template",
			provider: "openai",
			model:    "o3-mini",
			contains: "Reasoning Model",
		},
		{
			name:     "gpt-5-uses-family-template",
			provider: "openai",
			model:    "gpt-5.4",
			contains: "GPT-5",
		},
		{
			name:     "gpt-4-falls-back-to-provider",
			provider: "openai",
			model:    "gpt-4o",
			contains: "Provider Guidelines", // from openai.md.tpl fallback
		},
		{
			name:     "gemini-3-uses-family-template",
			provider: "gemini",
			model:    "gemini-3-pro",
			contains: "Gemini 3",
		},
		{
			name:     "ollama-uses-provider-template",
			provider: "ollama",
			model:    "llama3:latest",
			contains: "Guidelines",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := &PromptData{
				Provider:    tt.provider,
				Model:       tt.model,
				ModelFamily: ClassifyModelFamily(tt.provider, tt.model),
				WorkingDir:  "/test",
				Platform:    "linux",
				Date:        "5/31/2026",
			}
			builder := NewPromptBuilder("coder", tt.provider, data, nil)
			result, err := builder.Build(context.Background())
			require.NoError(t, err)
			assert.True(t, strings.Contains(result, tt.contains),
				"expected prompt to contain %q for %s/%s, got:\n%s", tt.contains, tt.provider, tt.model, result[:min(len(result), 500)])
		})
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func TestToolGuidanceIsConditional(t *testing.T) {
	render := func(d *PromptData) string {
		d.WorkingDir, d.Platform, d.Date = "/test", "linux", "2026-12-11"
		out, err := NewPromptBuilder("coder", "anthropic", d, nil).Build(context.Background())
		require.NoError(t, err)
		return out
	}
	none := render(&PromptData{})
	assert.NotContains(t, none, "# Tool notes")

	all := render(&PromptData{HasBash: true, HasEdit: true, HasPatch: true, HasToolSearch: true, HasCacheRead: true})
	for _, want := range []string{"# Tool notes", "dedicated tools", "exact, unique match", "apply_patch V4A", "tool_search", "cache_read"} {
		assert.Contains(t, all, want)
	}

	onlySearch := render(&PromptData{HasToolSearch: true})
	assert.Contains(t, onlySearch, "tool_search")
	assert.NotContains(t, onlySearch, "cache_read")
	assert.NotContains(t, onlySearch, "dedicated tools")

	hist := render(&PromptData{HasSessionHistory: true})
	assert.Contains(t, hist, "searched with `session_history`")
	assert.NotContains(t, onlySearch, "session_history")
}

func TestBuildPromptPassesModelToFamilyClassification(t *testing.T) {
	out, err := BuildPrompt(context.Background(), "coder", "anthropic", nil,
		WithEnvironment("/test", false, "linux", "2026-12-11"),
		WithModel("claude-opus-5-5"))
	require.NoError(t, err)
	assert.Contains(t, out, "Claude 5")
}

func TestUnknownModelUsesGenericTemplate(t *testing.T) {
	data := &PromptData{Provider: "openrouter", Model: "qwen/qwen3-coder", ModelFamily: ClassifyModelFamily("openrouter", "qwen/qwen3-coder")}
	b := NewPromptBuilder("coder", "openrouter", data, nil)
	assert.Equal(t, "providers/generic", b.selectProvider(context.Background()))

	data = &PromptData{Provider: "openrouter", Model: "anthropic/claude-opus-5-5", ModelFamily: ClassifyModelFamily("openrouter", "anthropic/claude-opus-5-5")}
	b = NewPromptBuilder("coder", "openrouter", data, nil)
	assert.Equal(t, "providers/anthropic/claude-5", b.selectProvider(context.Background()))
}

func TestUtilityAgentsGetMinimalPrompt(t *testing.T) {
	for _, agent := range []string{"title", "summarizer", "persona-selector", "cli-assist"} {
		data := &PromptData{
			AgentName: agent, Provider: "openai", Model: "gpt-6.2", ModelFamily: FamilyGPT6,
			WorkingDir: "/test", Platform: "linux", Date: "2026-12-23",
			HasWebSearch: true, HasOrchestration: true,
			ContextFiles: []ContextFile{{Path: "AGENTS.md", Content: "PROJECT-CONTEXT-MARKER"}},
		}
		out, err := NewPromptBuilder(agent, "openai", data, nil).Build(context.Background())
		assert.NoError(t, err)
		assert.NotEmpty(t, out, agent)
		assert.NotContains(t, out, "Pando", agent)
		assert.NotContains(t, out, "PROJECT-CONTEXT-MARKER", agent)
		assert.NotContains(t, out, "# Doing tasks", agent)
		assert.Less(t, len(out), 1200, agent)
	}
}
