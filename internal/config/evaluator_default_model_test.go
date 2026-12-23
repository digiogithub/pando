package config

import (
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/llm/models"
)

func TestDefaultJudgeModel_PrefersSmallModelOfCoderProvider(t *testing.T) {
	isolateGlobalConfig(t)
	prev := cfg
	t.Cleanup(func() { cfg = prev })
	cfg = &Config{Agents: map[AgentName]Agent{}, Providers: map[models.ModelProvider]Provider{}}

	var coder models.Model
	for _, m := range models.SupportedModels() {
		if m.Provider == models.ProviderAnthropic && !isSmallModel(m) && !isNonChatModel(m) {
			coder = m
			break
		}
	}
	if coder.ID == "" {
		t.Skip("no anthropic flagship model in the catalog")
	}
	got := defaultJudgeModel(coder)
	if got.Provider != models.ProviderAnthropic || !strings.Contains(strings.ToLower(string(got.ID)), "haiku") {
		t.Fatalf("judge model = %s (%s), want an Anthropic Haiku", got.ID, got.Provider)
	}

	// A coder that is already small is kept.
	if again := defaultJudgeModel(got); again.ID != got.ID {
		t.Fatalf("small coder replaced by %s", again.ID)
	}
}

func TestDefaultJudgeModel_FallsBackToCoder(t *testing.T) {
	isolateGlobalConfig(t)
	prev := cfg
	t.Cleanup(func() { cfg = prev })
	cfg = &Config{Agents: map[AgentName]Agent{}}
	coder := models.Model{ID: "custom.big", Provider: models.ModelProvider("no-such-provider")}
	if got := defaultJudgeModel(coder); got.ID != coder.ID {
		t.Fatalf("judge model = %s, want the coder model", got.ID)
	}
}
