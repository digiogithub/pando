package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/tools"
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
