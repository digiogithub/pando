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
func passthroughAccount(id models.ModelID) (ProviderAccount, bool) {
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

// IsPassthroughModel reports whether id is served as a passthrough model by an
// enabled provider account, so callers skip catalogue-driven checks (reasoning
// effort, thinking mode) for it.
func IsPassthroughModel(id models.ModelID) bool {
	_, ok := passthroughAccount(id)
	return ok
}

// registerPassthroughModel adds a minimal catalogue entry for a passthrough id
// and returns it. The entry names the account and sends the id unchanged as
// the API model; it declares no reasoning ability, so nothing downstream tries
// to configure one.
func registerPassthroughModel(id models.ModelID) (models.Model, bool) {
	acc, ok := passthroughAccount(id)
	if !ok {
		return models.Model{}, false
	}
	m := models.Model{
		ID:        id,
		Name:      string(id),
		Provider:  acc.Type,
		APIModel:  string(id),
		AccountID: acc.ID,
	}
	models.SetSupportedModel(m)
	return m, true
}
