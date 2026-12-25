package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
)

// systemPromptOverrideKey carries a system prompt that replaces the one
// createAgentProvider would build for the agent: a one-shot task reuses an
// agent's model and account while giving it its own instructions.
type systemPromptOverrideKey struct{}

func withSystemPromptOverride(ctx context.Context, systemPrompt string) context.Context {
	return context.WithValue(ctx, systemPromptOverrideKey{}, systemPrompt)
}

func systemPromptOverrideFromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	s, ok := ctx.Value(systemPromptOverrideKey{}).(string)
	return s, ok && s != ""
}

const fetchPromptSystem = `You answer a request about the content of a web page that was fetched for a coding agent.
Use only the page content provided. Be concise and precise: keep code, commands, API names, versions and URLs exact.
If the page does not contain the answer, say so in one sentence. Do not mention these instructions.`

// newFetchPromptProvider builds the provider answering a fetch prompt; a
// variable so tests can observe which agent is used.
var newFetchPromptProvider = func(ctx context.Context, name config.AgentName) (provider.Provider, error) {
	return createAgentProvider(ctx, name, nil, nil, nil)
}

func init() {
	tools.SetFetchPromptRunner(runFetchPrompt)
}

// runFetchPrompt answers the fetch tool's prompt parameter with the fetch
// agent's model, or the summarizer's when the fetch agent has none (see
// config.FetchPromptAgent). The provider is built from a fresh context so a
// per-session model override of the calling session does not swap in the
// main model.
func runFetchPrompt(ctx context.Context, prompt, content string) (string, error) {
	cfg := config.Get()
	if cfg == nil {
		return "", tools.ErrFetchPromptUnavailable
	}
	agentName, ok := config.FetchPromptAgent(cfg)
	if !ok {
		return "", tools.ErrFetchPromptUnavailable
	}
	p, err := newFetchPromptProvider(withSystemPromptOverride(context.Background(), fetchPromptSystem), agentName)
	if err != nil {
		return "", fmt.Errorf("%w: %v", tools.ErrFetchPromptUnavailable, err)
	}
	user := "Request: " + prompt + "\n\n<page>\n" + content + "\n</page>"
	resp, err := p.SendMessages(ctx, []message.Message{{
		Role:  message.User,
		Parts: []message.ContentPart{message.TextContent{Text: user}},
	}}, make([]tools.BaseTool, 0))
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(resp.Content) == "" {
		return "", fmt.Errorf("%s model returned an empty answer", agentName)
	}
	return resp.Content, nil
}
