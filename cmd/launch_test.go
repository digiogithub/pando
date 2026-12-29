package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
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

func TestPickSmallModelPrefersSameProviderFamily(t *testing.T) {
	all := []models.Model{
		{ID: "copilot.claude-sonnet-4.5", Name: "Claude Sonnet 4.5", Provider: models.ProviderCopilot},
		{ID: "copilot.claude-haiku-4.5", Name: "Claude Haiku 4.5", Provider: models.ProviderCopilot},
		{ID: "copilot.gpt-5-mini", Name: "GPT-5 mini", Provider: models.ProviderCopilot},
		{ID: "copilot.gemini-3-pro", Name: "Gemini 3 Pro", Provider: models.ProviderCopilot},
		{ID: "anthropic.claude-haiku-4.5", Name: "Claude Haiku 4.5", Provider: models.ProviderAnthropic},
		{ID: "copilot.text-embedding-3-small", Name: "Embedding small", Provider: models.ProviderCopilot},
	}
	if got := pickSmallModel(all[0], all); got == nil || got.ID != "copilot.claude-haiku-4.5" {
		t.Fatalf("claude main: got %v", got)
	}
	gpt := models.Model{ID: "copilot.gpt-5.2", Name: "GPT-5.2", Provider: models.ProviderCopilot}
	if got := pickSmallModel(gpt, all); got == nil || got.ID != "copilot.gpt-5-mini" {
		t.Fatalf("gpt main: got %v", got)
	}
	gem := models.Model{ID: "copilot.gemini-3-pro", Name: "Gemini 3 Pro", Provider: models.ProviderCopilot}
	if got := pickSmallModel(gem, all); got != nil && strings.Contains(string(got.ID), "gemini") {
		t.Fatalf("gemini pro must not count as small: got %v", got.ID)
	}
	if got := pickSmallModel(models.Model{ID: "x", Provider: models.ProviderOllama}, all); got != nil {
		t.Fatalf("other provider: got %v", got.ID)
	}
}

func TestRunningPandoProxyDetectsHealth(t *testing.T) {
	pandoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok","version":"x","providers":2,"models":10}`))
	}))
	defer pandoSrv.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer other.Close()
	port := func(u string) int {
		p, _ := strconv.Atoi(u[strings.LastIndex(u, ":")+1:])
		return p
	}
	if !runningPandoProxy(port(pandoSrv.URL)) {
		t.Fatal("pando proxy not detected")
	}
	if runningPandoProxy(port(other.URL)) {
		t.Fatal("foreign server detected as pando proxy")
	}
}

func TestOpenCodeLaunchEnv(t *testing.T) {
	main := models.Model{ID: "copilot.gpt-5.2", Name: "GPT-5.2", Provider: models.ProviderCopilot, ContextWindow: 200000, DefaultMaxTokens: 32000, CanReason: true}
	small := models.Model{ID: "copilot.gpt-5-mini", Provider: models.ProviderCopilot}
	env := openCodeLaunchEnv("http://127.0.0.1:5000", "tok", claudeLaunchModels{main: main, small: small}, true)
	var cfg struct {
		Provider map[string]struct {
			NPM     string `json:"npm"`
			Options struct {
				BaseURL string `json:"baseURL"`
				APIKey  string `json:"apiKey"`
			} `json:"options"`
			Models map[string]struct {
				Limit     map[string]int64 `json:"limit"`
				Reasoning bool             `json:"reasoning"`
				ToolCall  bool             `json:"tool_call"`
			} `json:"models"`
		} `json:"provider"`
		Model      string `json:"model"`
		SmallModel string `json:"small_model"`
	}
	if err := json.Unmarshal([]byte(env["OPENCODE_CONFIG_CONTENT"]), &cfg); err != nil {
		t.Fatal(err)
	}
	p := cfg.Provider["pando"]
	if p.NPM != "@ai-sdk/openai-compatible" || p.Options.BaseURL != "http://127.0.0.1:5000/v1" || p.Options.APIKey != "tok" {
		t.Fatalf("provider: %+v", p)
	}
	if m := p.Models["copilot.gpt-5.2"]; m.Limit["context"] != 200000 || !m.Reasoning || !m.ToolCall {
		t.Fatalf("main model entry: %+v", m)
	}
	if cfg.Model != "pando/copilot.gpt-5.2" || cfg.SmallModel != "pando/copilot.gpt-5-mini" {
		t.Fatalf("model refs: %q %q", cfg.Model, cfg.SmallModel)
	}
}

func TestCodexLaunchArgs(t *testing.T) {
	main := models.Model{ID: "copilot.gpt-5.2", ContextWindow: 200000}
	args := strings.Join(codexLaunchArgs("http://127.0.0.1:5000", claudeLaunchModels{main: main}), " ")
	for _, want := range []string{
		`model_provider="pando"`, `model_providers.pando.base_url="http://127.0.0.1:5000/v1"`,
		`model_providers.pando.env_key="PANDO_PROXY_TOKEN"`, `model_providers.pando.wire_api="responses"`,
		`model="copilot.gpt-5.2"`, `model_context_window=200000`,
	} {
		if !strings.Contains(args, want) {
			t.Fatalf("missing %s in %s", want, args)
		}
	}
}
