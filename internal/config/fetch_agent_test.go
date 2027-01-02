package config

import (
	"testing"

	"github.com/digiogithub/pando/internal/llm/models"
)

func TestFetchPromptAgentResolution(t *testing.T) {
	if _, ok := FetchPromptAgent(nil); ok {
		t.Fatal("nil config must report no agent")
	}
	c := &Config{Agents: map[AgentName]Agent{}}
	if _, ok := FetchPromptAgent(c); ok {
		t.Fatal("no fetch or summarizer model: no agent expected")
	}
	c.Agents[AgentSummarizer] = Agent{Model: models.Claude4Sonnet}
	if got, ok := FetchPromptAgent(c); !ok || got != AgentSummarizer {
		t.Fatalf("without a fetch model the summarizer answers, got %q %v", got, ok)
	}
	c.Agents[AgentFetch] = Agent{Model: models.Claude35Haiku}
	if got, ok := FetchPromptAgent(c); !ok || got != AgentFetch {
		t.Fatalf("a configured fetch model wins, got %q %v", got, ok)
	}
}

func TestFetchAgentIsKnownUtility(t *testing.T) {
	if !IsKnownAgent(AgentFetch) {
		t.Fatal("fetch must be a known agent (listed by the TUI and Web UI)")
	}
	if !IsUtilityRole(AgentFetch) {
		t.Fatal("fetch must be a utility role")
	}
}

// TestFetchAgentDefaultsFollowSummarizer: on load the fetch agent takes the
// summarizer model, not the coder's, and selecting a coder model never pins it.
func TestFetchAgentDefaultsFollowSummarizer(t *testing.T) {
	isolateGlobalConfig(t)
	previous := Get()
	t.Cleanup(func() { current.Store(previous) })

	current.Store(&Config{
		Providers: map[models.ModelProvider]Provider{
			models.ProviderAnthropic: {APIKey: "sk-ant-test"},
		},
		Agents: map[AgentName]Agent{
			AgentCoder:      {Model: models.Claude4Sonnet},
			AgentSummarizer: {Model: models.Claude35Haiku},
		},
	})

	propagateCoderModel(models.Claude4Sonnet, false)
	if got := Get().Agents[AgentFetch].Model; got != "" {
		t.Fatalf("propagating the coder model must leave fetch unset, got %q", got)
	}
	if got, _ := FetchPromptAgent(Get()); got != AgentSummarizer {
		t.Fatalf("unset fetch must resolve to the summarizer, got %q", got)
	}

	ensureAgentDefaults(Get())
	if got := Get().Agents[AgentFetch].Model; got != models.Claude35Haiku {
		t.Fatalf("fetch should default to the summarizer model, got %q", got)
	}

	// No summarizer model: fall back to the coder model like other agents.
	delete(Get().Agents, AgentSummarizer)
	delete(Get().Agents, AgentFetch)
	if !setDefaultModelForAgent(Get(), AgentFetch) || Get().Agents[AgentFetch].Model != models.Claude4Sonnet {
		t.Fatalf("without a summarizer model fetch inherits the coder, got %q", Get().Agents[AgentFetch].Model)
	}
}
