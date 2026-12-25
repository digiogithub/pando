package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
)

func TestRunFetchPromptWithoutSummarizer(t *testing.T) {
	prev := config.Get()
	config.SetForTests(&config.Config{WorkingDir: t.TempDir(), Agents: map[config.AgentName]config.Agent{}})
	t.Cleanup(func() { config.SetForTests(prev) })

	_, err := runFetchPrompt(context.Background(), "q", "content")
	if !errors.Is(err, tools.ErrFetchPromptUnavailable) {
		t.Fatalf("want ErrFetchPromptUnavailable, got %v", err)
	}
}

func TestSystemPromptOverrideContext(t *testing.T) {
	if _, ok := systemPromptOverrideFromContext(context.Background()); ok {
		t.Fatal("no override expected on a bare context")
	}
	if _, ok := systemPromptOverrideFromContext(withSystemPromptOverride(context.Background(), "")); ok {
		t.Fatal("an empty override must be ignored")
	}
	if s, ok := systemPromptOverrideFromContext(withSystemPromptOverride(context.Background(), "sys")); !ok || s != "sys" {
		t.Fatalf("got %q %v", s, ok)
	}
}

type fetchPromptStubProvider struct{ answer string }

func (p fetchPromptStubProvider) SendMessages(context.Context, []message.Message, []tools.BaseTool) (*provider.ProviderResponse, error) {
	return &provider.ProviderResponse{Content: p.answer}, nil
}

func (p fetchPromptStubProvider) StreamResponse(context.Context, []message.Message, []tools.BaseTool) <-chan provider.ProviderEvent {
	return nil
}

func (p fetchPromptStubProvider) Model() models.Model { return models.Model{} }

func TestRunFetchPromptUsesDedicatedAgent(t *testing.T) {
	prev := config.Get()
	t.Cleanup(func() { config.SetForTests(prev) })
	prevNew := newFetchPromptProvider
	t.Cleanup(func() { newFetchPromptProvider = prevNew })

	var used config.AgentName
	newFetchPromptProvider = func(ctx context.Context, name config.AgentName) (provider.Provider, error) {
		used = name
		if s, ok := systemPromptOverrideFromContext(ctx); !ok || s != fetchPromptSystem {
			t.Errorf("fetch prompt system override missing, got %q", s)
		}
		return fetchPromptStubProvider{answer: "answer"}, nil
	}

	agents := map[config.AgentName]config.Agent{
		config.AgentSummarizer: {Model: models.Claude4Sonnet},
	}
	config.SetForTests(&config.Config{WorkingDir: t.TempDir(), Agents: agents})
	if out, err := runFetchPrompt(context.Background(), "q", "content"); err != nil || out != "answer" {
		t.Fatalf("got %q %v", out, err)
	}
	if used != config.AgentSummarizer {
		t.Fatalf("without a fetch model the summarizer answers, used %q", used)
	}

	agents[config.AgentFetch] = config.Agent{Model: models.Claude35Haiku}
	if _, err := runFetchPrompt(context.Background(), "q", "content"); err != nil {
		t.Fatal(err)
	}
	if used != config.AgentFetch {
		t.Fatalf("a configured fetch model must be used, used %q", used)
	}
}
