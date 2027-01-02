package config

import (
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/llm/models"
)

func TestDefaultJudgeModel_PrefersSmallModelOfCoderProvider(t *testing.T) {
	isolateGlobalConfig(t)
	prev := Get()
	t.Cleanup(func() { current.Store(prev) })
	current.Store(&Config{Agents: map[AgentName]Agent{}, Providers: map[models.ModelProvider]Provider{}})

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
	got := defaultJudgeModel(Get(), coder)
	if got.Provider != models.ProviderAnthropic || !strings.Contains(strings.ToLower(string(got.ID)), "haiku") {
		t.Fatalf("judge model = %s (%s), want an Anthropic Haiku", got.ID, got.Provider)
	}

	// A coder that is already small is kept.
	if again := defaultJudgeModel(Get(), got); again.ID != got.ID {
		t.Fatalf("small coder replaced by %s", again.ID)
	}
}

func TestDefaultJudgeModel_FallsBackToCoder(t *testing.T) {
	isolateGlobalConfig(t)
	prev := Get()
	t.Cleanup(func() { current.Store(prev) })
	current.Store(&Config{Agents: map[AgentName]Agent{}})
	coder := models.Model{ID: "custom.big", Provider: models.ModelProvider("no-such-provider")}
	if got := defaultJudgeModel(Get(), coder); got.ID != coder.ID {
		t.Fatalf("judge model = %s, want the coder model", got.ID)
	}
}

func TestSmallModelForProvider_CheapestOnTieAndNoGeminiAsMini(t *testing.T) {
	a := models.Model{ID: "p.a-mini", ContextWindow: 200000, CostPer1MOut: 4}
	b := models.Model{ID: "p.b-mini", ContextWindow: 200000, CostPer1MOut: 1.25}
	if !judgeModelBetter(b, a) || judgeModelBetter(a, b) {
		t.Fatal("on a context tie the cheaper model must win")
	}
	unknown := models.Model{ID: "p.c-mini", ContextWindow: 200000}
	if judgeModelBetter(unknown, a) {
		t.Fatal("an unknown (zero) price must rank after a known one")
	}
	big := models.Model{ID: "p.d-mini", ContextWindow: 1000000, CostPer1MOut: 10}
	if !judgeModelBetter(big, b) {
		t.Fatal("the larger context window (newer generation) ranks first")
	}
	if isSmallJudgeCandidate(models.Model{ID: "gemini.gemini-2.5-pro", APIModel: "gemini-2.5-pro"}) {
		t.Fatal("gemini-2.5-pro is not a small model")
	}
	for _, id := range []string{"gemini.gemini-2.5-flash", "openai.gpt-4o-mini", "anthropic.claude-haiku-4-5", "x.gemini-2.0-flash-lite"} {
		if !isSmallJudgeCandidate(models.Model{ID: models.ModelID(id)}) {
			t.Fatalf("%s should be a small model", id)
		}
	}
	if m, ok := smallModelForProvider(models.ProviderGemini); ok && !strings.Contains(string(m.ID), "flash") {
		t.Fatalf("gemini judge = %s, want a flash model", m.ID)
	}
}

func TestIsSmallModelMatchesWholeTokens(t *testing.T) {
	cases := map[string]bool{
		"gemini-2.5-pro":   false,
		"gemini-2.5-flash": true,
		"gpt-4o-mini":      true,
		"claude-haiku-4-5": true,
		"o4-mini":          true,
		"claude-opus-4-5":  false,
	}
	for id, want := range cases {
		if got := isSmallModel(models.Model{ID: models.ModelID(id), APIModel: id}); got != want {
			t.Errorf("isSmallModel(%q) = %v, want %v", id, got, want)
		}
	}
}
