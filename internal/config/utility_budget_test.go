package config

import (
	"testing"

	"github.com/digiogithub/pando/internal/llm/models"
)

func TestUtilityBudgetsOnAlwaysThinkingModels(t *testing.T) {
	always := models.Model{APIModel: "claude-opus-5-5", DefaultMaxTokens: 64_000, ContextWindow: 1_000_000}
	off := models.Model{APIModel: "claude-sonnet-4-5", DefaultMaxTokens: 64_000, ContextWindow: 200_000}

	want := map[AgentName]int64{
		AgentTitle: 4096, AgentPersonaSelector: 4096, AgentCLIAssist: 4096, AgentContextEnricher: 4096,
		AgentTask: 16_000, AgentSummarizer: 16_000,
	}
	for name, floor := range want {
		if got := ResolveAgentMaxTokens(name, Agent{}, always); got != floor {
			t.Errorf("%s on always-thinking model = %d, want %d", name, got, floor)
		}
		if got := ResolveAgentMaxTokens(name, Agent{}, off); got != AutoBudgetByRole(name) {
			t.Errorf("%s on thinking-off model = %d, want unchanged %d", name, got, AutoBudgetByRole(name))
		}
	}
	// Coder budget is unchanged by the utility floors.
	if got, want := ResolveAgentMaxTokens(AgentCoder, Agent{}, always), coderAutoBudget(always); got != want {
		t.Errorf("coder = %d, want %d", got, want)
	}
	// A manual override is respected.
	if got := ResolveAgentMaxTokens(AgentTitle, Agent{MaxTokens: 100}, always); got != 100 {
		t.Errorf("manual title budget = %d, want 100", got)
	}
	// The model's own output limit still wins.
	small := models.Model{APIModel: "claude-opus-5-5", DefaultMaxTokens: 8000}
	if got := ResolveAgentMaxTokens(AgentSummarizer, Agent{}, small); got != 8000 {
		t.Errorf("summarizer on 8000-output model = %d, want 8000", got)
	}
}

func TestAnthropicThinkingAlwaysOnSet(t *testing.T) {
	yes := []string{"claude-opus-5-5", "claude-sonnet-5-5", "claude-fable-5-2", "claude-haiku-5-5", "claude-opus-5-0"}
	no := []string{"claude-sonnet-4-5", "claude-opus-4-7", "claude-haiku-4-5", "claude-sonnet-5-0", "gpt-5"}
	for _, m := range yes {
		if !models.AnthropicThinkingAlwaysOn(m) {
			t.Errorf("%s should be always-thinking", m)
		}
	}
	for _, m := range no {
		if models.AnthropicThinkingAlwaysOn(m) {
			t.Errorf("%s should not be always-thinking", m)
		}
	}
}
