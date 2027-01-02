package agent

import (
	"context"
	"encoding/json"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/logging"
)

// builtProvider is a provider and the configuration it was built from.
type builtProvider struct {
	source   string
	provider provider.Provider
}

// providerSource identifies what a provider for the named agent would be built
// from now: its model and the resolved account, key included. Keep it in memory
// only. It is "" when that cannot be told; unusable reports a model whose account
// is disabled or gone, so nothing may be sent with the key it had.
func providerSource(name config.AgentName) (source string, unusable bool) {
	cfg := config.Get()
	if cfg == nil {
		return "", false
	}
	model, ok := models.SupportedModels()[cfg.Agents[name].Model]
	if !ok {
		return "", false
	}
	var acc *config.ProviderAccount
	var err error
	if model.AccountID != "" {
		acc, err = config.ResolveProviderAccountByID(model.AccountID)
	} else {
		acc, err = config.ResolveProviderAccountForType(model.Provider)
	}
	if err != nil || acc.Disabled {
		return "", true
	}
	data, err := json.Marshal(acc)
	if err != nil {
		return "", false
	}
	return string(model.ID) + "\n" + string(data), false
}

// rememberProvider records a provider for freshProvider. slot tells apart the
// requests that use the same agent's configuration.
func (a *agent) rememberProvider(slot, source string, p provider.Provider) {
	if p == nil || source == "" {
		return
	}
	a.builtMu.Lock()
	defer a.builtMu.Unlock()
	if a.built == nil {
		a.built = map[string]builtProvider{}
	}
	a.built[slot] = builtProvider{source, p}
}

// freshProvider returns the provider of an auxiliary request (title, summary)
// for the current configuration. It builds one only when the model or the
// account changed, so an account whose key was renewed works at once and an
// unchanged one costs nothing. current is what to use when the configuration
// gives no answer. It returns nil when the account was disabled or removed, and
// for an agent other than the coder that was created without this provider: such
// an agent makes no titles and summarises with its own model.
func (a *agent) freshProvider(slot string, name config.AgentName, current provider.Provider) provider.Provider {
	if current == nil && a.agentName != config.AgentCoder {
		return nil
	}
	source, unusable := providerSource(name)
	if unusable {
		return nil
	}
	if source == "" {
		return current
	}
	a.builtMu.Lock()
	known := a.built[slot]
	a.builtMu.Unlock()
	if known.source == source {
		return known.provider
	}
	p, err := createAgentProvider(context.Background(), name, nil, nil, nil)
	if err != nil {
		logging.Debug("Keeping the provider built earlier", "agent", name, "error", err)
		if known.provider != nil {
			return known.provider
		}
		return current
	}
	a.rememberProvider(slot, source, p)
	return p
}
