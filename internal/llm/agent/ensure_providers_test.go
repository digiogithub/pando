package agent

import (
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
)

// TestEnsureProvidersBuildsOnceTheModelExists is CORE-26: an agent created
// while its configured model was unknown (a managed endpoint's cached config
// withholds the gateway account until Control confirms it) gets a provider as
// soon as the model exists, instead of answering "no model configured" for the
// rest of the process.
func TestEnsureProvidersBuildsOnceTheModelExists(t *testing.T) {
	const id = models.ModelID("gw-test/auto")
	t.Cleanup(func() { config.SetForTests(nil) })
	config.SetForTests(&config.Config{
		Agents: map[config.AgentName]config.Agent{config.AgentTask: {Model: id, MaxTokens: 1024}},
		Providers: map[models.ModelProvider]config.Provider{
			models.ProviderOpenAI: {APIKey: "k"},
		},
		ProviderAccounts: []config.ProviderAccount{{
			ID: "gw-test", Type: models.ProviderOpenAI, APIKey: "k", BaseURL: "http://127.0.0.1:1/v1",
		}},
	})
	a := &agent{agentName: config.AgentTask}

	a.ensureProviders()
	if a.provider != nil {
		t.Fatal("a provider was built for a model that does not exist yet")
	}

	models.SetSupportedModel(models.Model{
		ID: id, Name: string(id), Provider: models.ProviderOpenAI, APIModel: string(id),
		AccountID: "gw-test", ContextWindow: 128_000, DefaultMaxTokens: 4096,
	})
	a.ensureProviders()
	if a.provider == nil || a.provider.Model().ID != id {
		t.Fatalf("provider = %v, want one for %s once the model exists", a.provider, id)
	}

	// Already right: nothing is rebuilt.
	before := a.provider
	a.ensureProviders()
	if a.provider != before {
		t.Error("the provider was rebuilt although the model did not change")
	}
}
