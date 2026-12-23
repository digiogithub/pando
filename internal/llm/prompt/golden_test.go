package prompt

import (
	"context"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var updateGolden = flag.Bool("update", false, "regenerate the golden prompt files in testdata/golden")

type goldenCase struct {
	file     string
	provider models.ModelProvider
	model    string
	template string // expected provider/family template
}

var goldenCases = []goldenCase{
	{"anthropic_claude-opus-5-5", models.ProviderAnthropic, "claude-opus-5-5", "providers/anthropic/claude-5"},
	{"anthropic_claude-sonnet-4-6", models.ProviderAnthropic, "claude-sonnet-4-6", "providers/anthropic/claude-4"},
	{"openai_gpt-6.2", models.ProviderOpenAI, "gpt-6.2", "providers/openai/gpt-6"},
	{"openai_gpt-5.4", models.ProviderOpenAI, "gpt-5.4", "providers/openai/gpt-5"},
	{"openai_o3", models.ProviderOpenAI, "o3", "providers/openai/o-series"},
	{"copilot_claude-sonnet-5-5", models.ProviderCopilot, "claude-sonnet-5-5", "providers/anthropic/claude-5"},
	{"copilot_gpt-5.4", models.ProviderCopilot, "gpt-5.4", "providers/openai/gpt-5"},
	{"gemini_gemini-3-pro", models.ProviderGemini, "gemini-3-pro", "providers/gemini/gemini-3"},
	{"ollama_qwen", models.ProviderOllama, "qwen", "providers/generic"},
}

func buildGolden(t *testing.T, c goldenCase) string {
	t.Helper()
	out, err := BuildPrompt(context.Background(), config.AgentCoder, c.provider, nil,
		// Fixed inputs: the output must not depend on the machine or the day.
		WithEnvironment("/work/project", true, "linux", "2026-12-11"),
		WithGitInfo("main", "", ""),
		WithTools([]string{"bash", "edit", "view", "patch", "tool_search", "cache_read", "session_history"}),
		WithModel(c.model),
	)
	require.NoError(t, err)
	return out
}

func TestWirePromptGolden(t *testing.T) {
	// Keep user-level template overrides out of the test.
	t.Setenv("HOME", t.TempDir())
	for _, c := range goldenCases {
		t.Run(c.file, func(t *testing.T) {
			family := ClassifyModelFamily(string(c.provider), c.model)
			data := &PromptData{Provider: string(c.provider), Model: c.model, ModelFamily: family}
			b := NewPromptBuilder("coder", string(c.provider), data, nil)
			assert.Equal(t, c.template, b.selectProvider(context.Background()))

			got := buildGolden(t, c)
			assert.Equal(t, got, buildGolden(t, c), "two builds with identical inputs must be byte-identical")

			path := filepath.Join("testdata", "golden", c.file+".txt")
			if *updateGolden {
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
				require.NoError(t, os.WriteFile(path, []byte(got+"\n"), 0o644))
			}
			want, err := os.ReadFile(path)
			require.NoError(t, err, "missing golden file; run: go test ./internal/llm/prompt -run Golden -update")
			assert.Equal(t, strings.TrimSuffix(string(want), "\n"), got)
		})
	}
}
