package config

import (
	"path"
	"strings"

	"github.com/digiogithub/pando/internal/llm/models"
)

// MatchesPassthrough reports whether id is covered by one of the account's
// PassthroughModels entries. An entry is an exact id or a path.Match pattern
// ("gateway/*"); an empty entry matches nothing.
func (a ProviderAccount) MatchesPassthrough(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	for _, pat := range a.PassthroughModels {
		pat = strings.TrimSpace(pat)
		if pat == "" {
			continue
		}
		if pat == id {
			return true
		}
		if ok, err := path.Match(pat, id); err == nil && ok {
			return true
		}
	}
	return false
}

// passthroughAccount returns the first enabled account that serves id as a
// passthrough model.
func passthroughAccount(cfg *Config, id models.ModelID) (ProviderAccount, bool) {
	if cfg == nil {
		return ProviderAccount{}, false
	}
	for _, acc := range cfg.ProviderAccounts {
		if !acc.Disabled && acc.MatchesPassthrough(string(id)) {
			return acc, true
		}
	}
	return ProviderAccount{}, false
}

// isPassthroughModel reports whether id is served as a passthrough model by an
// enabled provider account, so callers skip catalogue-driven checks (reasoning
// effort, thinking mode) for it.
func isPassthroughModel(cfg *Config, id models.ModelID) bool {
	_, ok := passthroughAccount(cfg, id)
	return ok
}

// IsPassthroughModel looks the model up in the configuration in effect.
func IsPassthroughModel(id models.ModelID) bool {
	return isPassthroughModel(Get(), id)
}

// Size defaults of a passthrough model, the same a fetched model that reports
// no limits gets.
const (
	PassthroughContextWindow   int64 = 128_000
	PassthroughMaxOutputTokens int64 = 4096
)

// registerPassthroughModel adds a minimal catalogue entry for a passthrough id
// and returns it. The entry names the account and sends the id unchanged as
// the API model; it declares no reasoning ability, so nothing downstream tries
// to configure one.
func registerPassthroughModel(cfg *Config, id models.ModelID) (models.Model, bool) {
	acc, ok := passthroughAccount(cfg, id)
	if !ok {
		return models.Model{}, false
	}
	m := models.Model{
		ID:        id,
		Name:      string(id),
		Provider:  acc.Type,
		APIModel:  string(id),
		AccountID: acc.ID,
		// A passthrough id is served by a gateway that decides the real model
		// per request, so nothing here knows its size. Zero is not "unknown"
		// to the agent: it read as a context window of nothing, and every
		// session was "too large after compaction" before a single request
		// went out. The defaults are the ones a fetched model with no
		// reported limits gets.
		ContextWindow:    PassthroughContextWindow,
		DefaultMaxTokens: PassthroughMaxOutputTokens,
	}
	models.SetSupportedModel(m)
	return m, true
}
