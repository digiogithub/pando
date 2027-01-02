package config

import (
	"testing"

	"github.com/digiogithub/pando/internal/llm/models"
)

func TestMatchesPassthrough(t *testing.T) {
	a := ProviderAccount{PassthroughModels: []string{"alchemai/*", "exact-id", " "}}
	for id, want := range map[string]bool{
		"alchemai/auto": true, "exact-id": true, "other/auto": false, "": false, "exact-id2": false,
	} {
		if got := a.MatchesPassthrough(id); got != want {
			t.Errorf("MatchesPassthrough(%q) = %v, want %v", id, got, want)
		}
	}
}

func TestValidateAgentPassthroughModel(t *testing.T) {
	isolateGlobalConfig(t)
	current.Store(&Config{
		Providers: map[models.ModelProvider]Provider{},
		Agents:    map[AgentName]Agent{},
		ProviderAccounts: []ProviderAccount{{
			ID: "alchemai", Type: models.ProviderOpenAI, APIKey: "k",
			PassthroughModels: []string{"alchemai/*"},
		}},
	})
	Get().Providers[models.ProviderOpenAI] = Provider{APIKey: "k"}

	agent := Agent{Model: "alchemai/auto", ReasoningEffort: "bogus", ThinkingMode: "weird"}
	Get().Agents[AgentCoder] = agent
	if err := validateAgent(Get(), AgentCoder, agent); err != nil {
		t.Fatal(err)
	}
	got := Get().Agents[AgentCoder]
	if got.Model != "alchemai/auto" {
		t.Fatalf("model reverted to %q", got.Model)
	}
	if got.ReasoningEffort != "bogus" || got.ThinkingMode != "weird" {
		t.Fatalf("reasoning checks not skipped: %+v", got)
	}
	m, ok := models.SupportedModels()["alchemai/auto"]
	if !ok || m.APIModel != "alchemai/auto" || m.AccountID != "alchemai" {
		t.Fatalf("catalogue entry = %+v ok=%v", m, ok)
	}
	// A zero context window read as "nothing fits": every session was too
	// large before a request went out.
	if m.ContextWindow != PassthroughContextWindow || m.DefaultMaxTokens != PassthroughMaxOutputTokens {
		t.Fatalf("passthrough size = %d/%d, want the fetched-model defaults", m.ContextWindow, m.DefaultMaxTokens)
	}

	// A disabled account no longer vouches for the id.
	Get().ProviderAccounts[0].Disabled = true
	if IsPassthroughModel("alchemai/other") {
		t.Fatal("disabled account must not match")
	}
}
