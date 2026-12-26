package evaluator

import (
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
)

// The judge resolves its provider account like the agents do, so an
// account-scoped endpoint (openai-compatible, remote Ollama) keeps its
// BaseURL and headers instead of a bare API key from the providers map.
func TestResolveJudgeAccount_UsesProviderAccounts(t *testing.T) {
	prev := config.Get()
	t.Cleanup(func() { config.SetForTests(prev) })
	config.SetForTests(&config.Config{
		ProviderAccounts: []config.ProviderAccount{
			{ID: "gw", Type: models.ProviderOpenAICompatible, APIKey: "k", BaseURL: "https://gw.example/v1", ExtraHeaders: map[string]string{"X-Team": "a"}},
			{ID: "ollama-remote", Type: models.ProviderOllama, BaseURL: "http://gpu-box:11434"},
		},
	})

	m := models.Model{ID: "gw.judge", Provider: models.ProviderOpenAICompatible, APIModel: "judge", AccountID: "gw"}
	acc, err := resolveJudgeAccount(m, m.Provider)
	if err != nil || acc.BaseURL != "https://gw.example/v1" || acc.ExtraHeaders["X-Team"] != "a" {
		t.Fatalf("account = %+v, %v", acc, err)
	}
	acc, err = resolveJudgeAccount(models.Model{ID: "llama3", Provider: models.ProviderOllama}, models.ProviderOllama)
	if err != nil || acc.BaseURL != "http://gpu-box:11434" {
		t.Fatalf("ollama account = %+v, %v", acc, err)
	}
	if _, err := resolveJudgeAccount(models.Model{ID: "x", Provider: models.ProviderGemini}, models.ProviderGemini); err == nil {
		t.Fatal("unconfigured provider must fail")
	}

	j, err := newJudge(config.EvaluatorConfig{Model: "custom-judge", Provider: string(models.ProviderOllama)})
	if err != nil || j == nil {
		t.Fatalf("judge on a remote Ollama account: %v", err)
	}
	if got := j.p.Model().Provider; got != models.ProviderOllama {
		t.Fatalf("judge provider = %s", got)
	}
}
