package cliassist

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/message"
)

// FetchCommand sends a system+user prompt to the cli-assist model and returns the cleaned command string.
func FetchCommand(ctx context.Context, cfg *config.Config, systemPrompt, userPrompt string) (string, error) {
	// Determine model ID to use. Prefer the model configured for the cli-assist
	// agent — this is what the TUI / web-UI settings and the `--model` override
	// write — then the legacy [cliAssist] Model section, and finally fall back to
	// the coder agent's model.
	modelID := cfg.Agents[config.AgentCLIAssist].Model
	if modelID == "" {
		modelID = cfg.CLIAssist.Model
	}
	if modelID == "" {
		if coderAgent, ok := cfg.Agents[config.AgentCoder]; ok {
			modelID = coderAgent.Model
		}
	}
	if modelID == "" {
		return "", fmt.Errorf("no model configured for cli-assist; set a model for the cli-assist agent or configure a coder agent")
	}

	// Resolve model from supported models registry
	model, ok := models.SupportedModels()[modelID]
	if !ok {
		return "", fmt.Errorf("model %s not supported", modelID)
	}

	// Resolve the provider account like the agents do, so the account's
	// BaseURL and extra headers apply (openai-compatible, remote Ollama).
	acc, err := resolveAccount(model)
	if err != nil {
		return "", err
	}
	if acc.Disabled {
		return "", fmt.Errorf("provider account %q is disabled", acc.ID)
	}

	// Apply timeout
	timeout := cfg.CLIAssist.Timeout
	if timeout <= 0 {
		timeout = 30
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()

	// Show simple indicator on stderr when it is a terminal
	if fi, err := os.Stderr.Stat(); err == nil && (fi.Mode()&os.ModeCharDevice) != 0 {
		fmt.Fprintf(os.Stderr, "Thinking...\n")
	}

	// Create provider
	p, err := provider.NewProviderFromAccount(*acc, model,
		config.ResolveAgentMaxTokens(config.AgentCLIAssist, config.Agent{}, model), systemPrompt)
	if err != nil {
		return "", fmt.Errorf("initializing provider: %w", err)
	}

	// Build user message
	msgs := []message.Message{
		{
			Role:  message.User,
			Parts: []message.ContentPart{message.TextContent{Text: userPrompt}},
		},
	}

	resp, err := p.SendMessages(ctx, msgs, nil)
	if err != nil {
		return "", fmt.Errorf("LLM call failed: %w", err)
	}

	return CleanCommand(resp.Content), nil
}

// resolveAccount returns the provider account a model runs on: its own
// account when the model is account-scoped, else the first enabled account of
// its provider type (falling back to the legacy providers map).
func resolveAccount(model models.Model) (*config.ProviderAccount, error) {
	if model.AccountID != "" {
		acc, err := config.ResolveProviderAccountByID(model.AccountID)
		if err != nil {
			return nil, fmt.Errorf("could not resolve provider account: %w", err)
		}
		return acc, nil
	}
	acc, err := config.ResolveProviderAccountForType(model.Provider)
	if err != nil {
		return nil, fmt.Errorf("provider %s not configured: %w", model.Provider, err)
	}
	return acc, nil
}
