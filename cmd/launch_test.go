package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
)

func TestClaudeLaunchEnvTranslatedModel(t *testing.T) {
	main := models.Model{ID: "ollama.qwen3-coder", Name: "Qwen3 Coder", Provider: models.ProviderOpenAICompatible, ContextWindow: 131072, DefaultMaxTokens: 16384, CanReason: true}
	small := models.Model{ID: "ollama.qwen3:4b", Provider: models.ProviderOpenAICompatible}
	env := claudeLaunchEnv("http://127.0.0.1:5000", "tok", claudeLaunchModels{
		main: main, opus: main, small: small,
		mainAccount: config.ProviderAccount{Type: models.ProviderOpenAICompatible},
	}, true)

	want := map[string]string{
		"ANTHROPIC_BASE_URL":                                    "http://127.0.0.1:5000",
		"ANTHROPIC_AUTH_TOKEN":                                  "tok",
		"ANTHROPIC_API_KEY":                                     "",
		"ANTHROPIC_MODEL":                                       "ollama.qwen3-coder",
		"ANTHROPIC_DEFAULT_SONNET_MODEL":                        "ollama.qwen3-coder",
		"ANTHROPIC_DEFAULT_SONNET_MODEL_NAME":                   "Qwen3 Coder",
		"ANTHROPIC_DEFAULT_SONNET_MODEL_SUPPORTED_CAPABILITIES": "effort,thinking",
		"ANTHROPIC_DEFAULT_HAIKU_MODEL":                         "ollama.qwen3:4b",
		"CLAUDE_CODE_MAX_CONTEXT_TOKENS":                        "131072",
		"CLAUDE_CODE_AUTO_COMPACT_WINDOW":                       "131072",
		"CLAUDE_CODE_MAX_OUTPUT_TOKENS":                         "16384",
		"CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS":                "1",
		"CLAUDE_CODE_GATEWAY_HINT_HEADERS":                      "1",
	}
	for k, v := range want {
		if got, ok := env[k]; !ok || got != v {
			t.Errorf("%s = %q (set %v), want %q", k, got, ok, v)
		}
	}
	if _, ok := env["ANTHROPIC_DEFAULT_HAIKU_MODEL_SUPPORTED_CAPABILITIES"]; ok {
		t.Error("non-reasoning haiku model advertised thinking")
	}
	if _, ok := env["CLAUDE_CODE_SUBAGENT_MODEL"]; ok {
		t.Error("subagent model set without --subagent-model")
	}
}

func TestMergeEnvOverrides(t *testing.T) {
	out := mergeEnv([]string{"ANTHROPIC_API_KEY=sk-real", "PATH=/bin"}, map[string]string{"ANTHROPIC_API_KEY": ""})
	joined := strings.Join(out, "\n")
	if strings.Contains(joined, "sk-real") || !strings.Contains(joined, "ANTHROPIC_API_KEY=") || !strings.Contains(joined, "PATH=/bin") {
		t.Errorf("mergeEnv = %v", out)
	}
}

func TestClaudeSettingsConflicts(t *testing.T) {
	cfgDir, cwd := t.TempDir(), t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfgDir)
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(`{"env":{"ANTHROPIC_BASE_URL":"x","OTHER":"y"},"apiKeyHelper":"echo k"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	w := claudeSettingsConflicts(cwd)
	if len(w) != 2 || !strings.Contains(w[0], "ANTHROPIC_BASE_URL") || strings.Contains(w[0], "OTHER") || !strings.Contains(w[1], "apiKeyHelper") {
		t.Errorf("warnings = %v", w)
	}
}
