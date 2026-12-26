package models

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"unicode"
)

var (
	dynamicModels sync.Map // map[ModelID]Model
)

// RegisterDynamicModel adds a dynamically discovered model.
func RegisterDynamicModel(model Model) {
	dynamicModels.Store(model.ID, model)
	SetSupportedModel(model)
}

// RegisterDynamicModels adds a batch of dynamically discovered models with a
// single catalogue update, avoiding one copy-on-write per model.
func RegisterDynamicModels(batch []Model) {
	if len(batch) == 0 {
		return
	}
	catalogue := make(map[ModelID]Model, len(batch))
	for _, model := range batch {
		dynamicModels.Store(model.ID, model)
		catalogue[model.ID] = model
	}
	SetSupportedModels(catalogue)
}

// isStaticModel reports whether a registered model ID comes from the curated
// static catalogue rather than from a provider fetch or the on-disk model cache.
// Cached models are restored into both SupportedModels() and dynamicModels, so
// presence in SupportedModels() alone says nothing about their origin.
func isStaticModel(id ModelID) bool {
	if _, ok := SupportedModels()[id]; !ok {
		return false
	}
	_, dynamic := dynamicModels.Load(id)
	return !dynamic
}

// pruneDynamicModelsForProvider removes dynamic models whose provider matches
// but whose ID is not in keepIDs. Call this after a successful provider fetch
// so that deleted models (e.g. removed from Ollama) disappear from the registry.
func pruneDynamicModelsForProvider(provider ModelProvider, keepIDs map[ModelID]struct{}) {
	var removed []ModelID
	dynamicModels.Range(func(key, _ any) bool {
		id := key.(ModelID)
		m, ok := dynamicModels.Load(id)
		if !ok {
			return true
		}
		if m.(Model).Provider != provider {
			return true
		}
		if _, keep := keepIDs[id]; !keep {
			dynamicModels.Delete(id)
			removed = append(removed, id)
		}
		return true
	})
	// One catalogue update for the whole prune: it is copy-on-write.
	DeleteSupportedModels(removed...)
}

// ForgetModelsOfProviders removes every registered model of the given provider
// types, from the dynamic registry and from the supported catalogue. Unlike
// pruneDynamicModelsForProvider it does not keep a list of IDs and it also
// clears models registered directly in the catalogue (a LOCAL_ENDPOINT model),
// so a configuration owner that forbids a runtime leaves no model of it behind.
func ForgetModelsOfProviders(providers ...ModelProvider) {
	if len(providers) == 0 {
		return
	}
	drop := make(map[ModelProvider]struct{}, len(providers))
	for _, p := range providers {
		drop[p] = struct{}{}
	}

	var removed []ModelID
	for id, m := range SupportedModels() {
		if _, ok := drop[m.Provider]; ok {
			removed = append(removed, id)
		}
	}
	dynamicModels.Range(func(key, value any) bool {
		if _, ok := drop[value.(Model).Provider]; ok {
			dynamicModels.Delete(key)
			removed = append(removed, key.(ModelID))
		}
		return true
	})
	// One catalogue update for the whole removal: it is copy-on-write.
	DeleteSupportedModels(removed...)
}

// pruneDynamicModelsForAccount removes dynamic models belonging to a specific
// provider account whose ID is no longer returned by the latest fetch. Unlike
// pruneDynamicModelsForProvider it is scoped by AccountID, so refreshing one
// account does not delete the models of another account of the same provider
// type (e.g. a global and a project-level Anthropic account). It also clears
// stale entries left over when an account transitions between prefixed and
// unprefixed IDs (the AccountID still matches even though the ID changed).
func pruneDynamicModelsForAccount(provider ModelProvider, accountID string, keepIDs map[ModelID]struct{}) {
	var removed []ModelID
	dynamicModels.Range(func(key, _ any) bool {
		id := key.(ModelID)
		mv, ok := dynamicModels.Load(id)
		if !ok {
			return true
		}
		m := mv.(Model)
		if m.Provider != provider || m.AccountID != accountID {
			return true
		}
		if _, keep := keepIDs[id]; !keep {
			dynamicModels.Delete(id)
			removed = append(removed, id)
		}
		return true
	})
	DeleteSupportedModels(removed...)
}

// RefreshProviderModels fetches and registers models from a provider.
// Models previously registered for this provider that are no longer returned
// by the API are removed from the registry and cache.
func RefreshProviderModels(ctx context.Context, provider ModelProvider, apiKey string, bearerToken string, baseURL string) error {
	fetched, err := FetchModelsFromProvider(ctx, provider, apiKey, bearerToken, baseURL)
	if err != nil {
		return fmt.Errorf("fetch models from %s: %w", provider, err)
	}

	keepIDs := make(map[ModelID]struct{}, len(fetched))
	batch := make([]Model, 0, len(fetched))
	staticUpdates := map[ModelID]Model{}
	for _, fm := range fetched {
		modelID := ModelID(fmt.Sprintf("%s.%s", provider, fm.ID))

		// Don't overwrite statically defined models. Previously fetched or
		// cached models are re-registered: the live API is authoritative for
		// their metadata (endpoint routing, capabilities), and a cache written
		// by an older build would otherwise never be corrected.
		if isStaticModel(modelID) {
			keepIDs[modelID] = struct{}{}
			staticUpdates = appendStaticLimitUpdates(staticUpdates, provider, fm)
			continue
		}

		// Don't add duplicates by APIModel (handles cases where static model ID differs from dynamic)
		if staticModelExistsByAPIModel(provider, fm.ID) {
			keepIDs[modelID] = struct{}{}
			staticUpdates = appendStaticLimitUpdates(staticUpdates, provider, fm)
			continue
		}

		name := fm.Name
		if name == "" {
			name = fm.ID
		}

		model := Model{
			ID:                      modelID,
			Name:                    fmt.Sprintf("%s: %s", capitalizeProvider(string(provider)), name),
			Provider:                provider,
			APIModel:                fm.ID,
			ContextWindow:           fm.ContextWindow,
			DefaultMaxTokens:        fm.MaxOutputTokens,
			CanReason:               fm.CanReason,
			SupportsReasoningEffort: fm.SupportsReasoningEffort,
			SupportsAttachments:     fm.SupportsAttachments,
			ToolsUnsupported:        fm.ToolsUnsupported,
			SupportedEndpoints:      fm.SupportedEndpoints,
			ReasoningEfforts:        cloneEfforts(fm.ReasoningEfforts),
			Description:             fm.Description,
		}

		// Enrich before the guessed defaults are applied: the catalog knows the
		// real window and output cap, which are better than the generic guesses.
		EnrichModelFromModelsDev(ctx, &model)
		applyFetchedModelDefaults(&model)

		batch = append(batch, model)
		keepIDs[modelID] = struct{}{}
	}

	// Live limits win over the curated static values (which go stale), but
	// the entries stay static: costs and flags keep their curated values.
	SetSupportedModels(staticUpdates)
	RegisterDynamicModels(batch)
	pruneDynamicModelsForProvider(provider, keepIDs)
	return nil
}

// modelExistsByAPIModel checks if any registered model exists for a given provider+apiModel combination
func modelExistsByAPIModel(provider ModelProvider, apiModel string) bool {
	for _, m := range SupportedModels() {
		if m.Provider == provider && m.APIModel == apiModel {
			return true
		}
	}
	return false
}

// staticModelExistsByAPIModel reports whether a *statically* defined model covers
// a provider+apiModel combination. Unlike modelExistsByAPIModel it ignores
// dynamic and cached entries, so a refresh can re-register (and thereby update)
// models it discovered on a previous run.
func staticModelExistsByAPIModel(provider ModelProvider, apiModel string) bool {
	for id, m := range SupportedModels() {
		if m.Provider == provider && m.APIModel == apiModel && isStaticModel(id) {
			return true
		}
	}
	return false
}

func capitalizeProvider(s string) string {
	if s == "" {
		return s
	}
	runes := []rune(s)
	runes[0] = unicode.ToUpper(runes[0])
	return string(runes)
}

// AccountModelRefreshParams holds the parameters needed to refresh models for a named account.
type AccountModelRefreshParams struct {
	AccountID    string
	ProviderType ModelProvider
	APIKey       string
	BearerToken  string
	BaseURL      string
	ExtraHeaders map[string]string
	// AllAccountsOfType is the count of non-disabled accounts sharing ProviderType,
	// used to decide whether to prefix the model ID with AccountID.
	AllAccountsOfType int
}

// RefreshProviderModelsForAccount fetches and registers models for a named provider account.
// Model IDs are prefixed with accountID when AllAccountsOfType > 1 (disambiguates multiple accounts of same type).
// Models previously registered for this account that are no longer returned by the API are removed.
func RefreshProviderModelsForAccount(ctx context.Context, params AccountModelRefreshParams) error {
	// Providers without a model-listing API (Azure, Vertex AI, …) expose a static
	// catalog only. With multiple accounts of such a type, register per-account
	// copies of those static models so each account is independently selectable
	// and resolves to its own credentials — otherwise selection silently falls
	// back to the first account, exactly like the account-less static models did
	// for the listing-capable providers.
	if !ProviderSupportsModelListing(params.ProviderType) {
		keepIDs := make(map[ModelID]struct{})
		static := AccountScopedStaticModels(params.ProviderType, params.AccountID, params.AllAccountsOfType)
		for _, m := range static {
			keepIDs[m.ID] = struct{}{}
		}
		RegisterDynamicModels(static)
		pruneDynamicModelsForAccount(params.ProviderType, params.AccountID, keepIDs)
		return nil
	}

	// Enrichment of openai-compatible models matches the catalog by base URL.
	RememberAccountBaseURL(params.AccountID, params.BaseURL)

	fetched, err := FetchModelsFromProvider(ctx, params.ProviderType, params.APIKey, params.BearerToken, params.BaseURL)
	if err != nil {
		return fmt.Errorf("fetch models from account %s (%s): %w", params.AccountID, params.ProviderType, err)
	}

	keepIDs := make(map[ModelID]struct{}, len(fetched))
	batch := make([]Model, 0, len(fetched))
	for _, fm := range fetched {
		model := modelFromFetchedAccountModel(ctx, params, fm)
		keepIDs[model.ID] = struct{}{}
		if shouldSkipAccountScopedModel(params.ProviderType, model.ID, model.APIModel) {
			continue
		}
		batch = append(batch, model)
	}
	RegisterDynamicModels(batch)

	// Scope pruning to this account so refreshing it does not wipe out the
	// models of another account that shares the same provider type.
	pruneDynamicModelsForAccount(params.ProviderType, params.AccountID, keepIDs)
	return nil
}

func modelFromFetchedAccountModel(ctx context.Context, params AccountModelRefreshParams, fetched FetchedModel) Model {
	prefix := dynamicModelPrefix(params.ProviderType, params.AccountID, params.AllAccountsOfType)
	modelID := ModelID(fmt.Sprintf("%s.%s", prefix, fetched.ID))

	// When a statically-defined model exists for this provider+APIModel (e.g. the
	// curated Anthropic catalogue), inherit its rich metadata — reasoning support,
	// costs, context window, attachments — and override only the identity fields.
	// Otherwise per-account copies would lose "thinking" mode and cost data, which
	// matters once the ambiguous account-less static entries are hidden from the
	// selectors for multi-account provider types.
	if static, ok := staticModelByAPIModel(params.ProviderType, fetched.ID); ok {
		static.ID = modelID
		static.Provider = params.ProviderType
		static.APIModel = fetched.ID
		static.AccountID = params.AccountID
		// Endpoint routing always comes from the live API: the static catalogue
		// never carries it, and it is what keeps new model families working.
		static.SupportedEndpoints = fetched.SupportedEndpoints
		// The live window and output cap replace the curated ones, which go
		// stale as providers raise limits.
		overlayFetchedLimits(&static, fetched)
		// Curated entries can still be missing pieces (typically the cache
		// prices); the catalog only fills what is absent.
		EnrichModelFromModelsDev(ctx, &static)
		return static
	}

	name := fetchedModelName(fetched)

	model := Model{
		ID:                      modelID,
		Name:                    fmt.Sprintf("%s: %s", capitalizeProvider(string(params.ProviderType)), name),
		Provider:                params.ProviderType,
		APIModel:                fetched.ID,
		ContextWindow:           fetched.ContextWindow,
		DefaultMaxTokens:        fetched.MaxOutputTokens,
		AccountID:               params.AccountID,
		CanReason:               fetched.CanReason,
		SupportsReasoningEffort: fetched.SupportsReasoningEffort,
		SupportsAttachments:     fetched.SupportsAttachments,
		ToolsUnsupported:        fetched.ToolsUnsupported,
		SupportedEndpoints:      fetched.SupportedEndpoints,
		ReasoningEfforts:        cloneEfforts(fetched.ReasoningEfforts),
		Description:             fetched.Description,
	}

	// Enrich before the guessed defaults are applied, so a catalog-provided
	// window wins over the generic fallback.
	EnrichModelFromModelsDev(ctx, &model)
	applyFetchedModelDefaults(&model)

	return model
}

// staticModelByAPIModel returns a copy of the statically-defined model for the
// given provider and API model identifier, if one exists. Only static models are
// considered (dynamic ones carry an AccountID), so this is a stable source of
// curated metadata regardless of refresh ordering.
func staticModelByAPIModel(provider ModelProvider, apiModel string) (Model, bool) {
	for id, m := range SupportedModels() {
		if m.AccountID == "" && m.Provider == provider && m.APIModel == apiModel && isStaticModel(id) {
			return m, true
		}
	}
	return Model{}, false
}

// StaticModelsForProvider returns copies of every statically-defined (account-less)
// model for a provider type (exported for listing handlers).
func StaticModelsForProvider(provider ModelProvider) []Model {
	var out []Model
	for id, m := range SupportedModels() {
		if m.AccountID == "" && m.Provider == provider && isStaticModel(id) {
			out = append(out, m)
		}
	}
	return out
}

// AccountScopedStaticModels returns per-account copies of a provider's static
// models, with account-prefixed IDs and AccountID set. It returns nothing when
// fewer than two accounts of the type exist: with a single account the prefix
// equals the provider type, so the prefixed ID would collide with the static one
// and the account-less static models (which already resolve to that single
// account) are used as-is. Used both to register the models (RefreshProviderModels-
// ForAccount) and to list them (the /api/v1/models handler) for providers that
// have no model-listing API.
func AccountScopedStaticModels(provider ModelProvider, accountID string, allAccountsOfType int) []Model {
	if allAccountsOfType <= 1 {
		return nil
	}
	prefix := dynamicModelPrefix(provider, accountID, allAccountsOfType)
	statics := StaticModelsForProvider(provider)
	out := make([]Model, 0, len(statics))
	for _, sm := range statics {
		if sm.APIModel == "" {
			continue
		}
		m := sm
		m.ID = ModelID(fmt.Sprintf("%s.%s", prefix, sm.APIModel))
		m.AccountID = accountID
		out = append(out, m)
	}
	return out
}

func dynamicModelPrefix(providerType ModelProvider, accountID string, allAccountsOfType int) string {
	if allAccountsOfType > 1 {
		return accountID
	}
	return string(providerType)
}

// CanonicalAccountModelID returns the registry model ID for a model fetched from a
// provider account, matching exactly the IDs produced by
// RefreshProviderModelsForAccount (i.e. "<prefix>.<apiModelID>"). Callers that list
// models for selection must use this so the IDs they expose are the same ones the
// rest of the system (model cache, agent validation, TUI) recognises. Using a bare,
// non-prefixed ID causes validateAgent to reject the saved agent model on the next
// config reload and silently revert it to a provider default.
func CanonicalAccountModelID(providerType ModelProvider, accountID string, allAccountsOfType int, apiModelID string) ModelID {
	prefix := dynamicModelPrefix(providerType, accountID, allAccountsOfType)
	return ModelID(fmt.Sprintf("%s.%s", prefix, apiModelID))
}

// ResolveModelID maps a possibly non-canonical model ID to a registered model ID.
// It returns (id, true) when the input is already registered, or when exactly one
// registered model matches it by APIModel or by a "<provider>.<input>" suffix.
// Otherwise it returns (input, false). This lets callers repair legacy/bare model
// IDs (e.g. "gpt-5.4-mini") to their canonical form ("copilot.gpt-5.4-mini")
// instead of discarding the user's selection.
func ResolveModelID(input ModelID) (ModelID, bool) {
	if input == "" {
		return input, false
	}
	if _, ok := SupportedModels()[input]; ok {
		return input, true
	}

	suffix := "." + string(input)
	var match ModelID
	count := 0
	for id, m := range SupportedModels() {
		if m.APIModel == string(input) || strings.HasSuffix(string(id), suffix) {
			if id != match {
				count++
			}
			match = id
		}
	}
	if count == 1 {
		return match, true
	}
	return input, false
}

func shouldSkipAccountScopedModel(providerType ModelProvider, modelID ModelID, apiModel string) bool {
	// Only a static entry blocks registration: re-registering a model this
	// account fetched before is exactly how stale cached metadata gets fixed.
	if isStaticModel(modelID) {
		return true
	}
	return false
}

func fetchedModelName(fetched FetchedModel) string {
	if fetched.Name != "" {
		return fetched.Name
	}
	return fetched.ID
}

// overlayFetchedLimits copies the provider-reported context window and output
// cap onto a (static) model. Only positive values are taken, so a provider that
// does not report a limit keeps the curated one. It reports whether anything
// changed.
func overlayFetchedLimits(m *Model, fetched FetchedModel) bool {
	changed := false
	if fetched.ContextWindow > 0 && fetched.ContextWindow != m.ContextWindow {
		m.ContextWindow = fetched.ContextWindow
		changed = true
	}
	if fetched.MaxOutputTokens > 0 && fetched.MaxOutputTokens != m.DefaultMaxTokens {
		m.DefaultMaxTokens = fetched.MaxOutputTokens
		changed = true
	}
	return changed
}

// appendStaticLimitUpdates records, for every static (account-less) model of
// the provider whose APIModel matches the fetched id, a copy carrying the live
// limits. Several static ids can share one APIModel (legacy aliases).
func appendStaticLimitUpdates(updates map[ModelID]Model, provider ModelProvider, fetched FetchedModel) map[ModelID]Model {
	if fetched.ContextWindow <= 0 && fetched.MaxOutputTokens <= 0 {
		return updates
	}
	for id, m := range SupportedModels() {
		if m.AccountID != "" || m.Provider != provider || m.APIModel != fetched.ID || !isStaticModel(id) {
			continue
		}
		if overlayFetchedLimits(&m, fetched) {
			updates[id] = m
		}
	}
	return updates
}

// applyFetchedModelDefaults fills the limits and the reasoning flag of a
// fetched model that neither the provider API nor models.dev reported: first
// from the model family (so a Claude model released today gets its real 1M/128K
// limits and reasoning), then from the generic guesses.
func applyFetchedModelDefaults(m *Model) {
	if fam, ok := familyDefaultsFor(m.Provider, m.APIModel); ok {
		if m.ContextWindow <= 0 {
			m.ContextWindow = fam.contextWindow
		}
		if m.DefaultMaxTokens <= 0 {
			m.DefaultMaxTokens = fam.maxOutputTokens
		}
		if fam.canReason {
			m.CanReason = true
		}
		if fam.attachments {
			m.SupportsAttachments = true
		}
	}
	if m.ContextWindow <= 0 && isLocalRuntimeProvider(m.Provider) {
		m.ContextWindow = localContextWindowFallback
	}
	m.ContextWindow = fetchedModelContextWindow(m.ContextWindow)
	m.DefaultMaxTokens = fetchedModelMaxOutputTokens(m.DefaultMaxTokens, m.ContextWindow)
}

// familyDefaults are the limits assumed for a model family when no source
// reports them.
type familyDefaults struct {
	contextWindow   int64
	maxOutputTokens int64
	canReason       bool
	attachments     bool
}

// familyDefaultsFor returns family-level defaults for a model id. Only the
// first-party Anthropic provider is covered: its Models API and the claude-api
// model table agree on the limits below (2026-12), whereas aggregators such as
// OpenRouter or Copilot serve the same ids with their own, smaller limits.
//
//   - Claude 5.x (any family, and any later generation), Opus/Sonnet 4.6+:
//     1M context, 128K output, reasoning (adaptive thinking / effort).
//   - Opus 4 / 4.1: 200K / 32K, reasoning.
//   - Other Claude 4.x (Sonnet 4/4.5, Opus 4.5, Haiku 4.5): 200K / 64K.
//     Haiku 4.5 is left without CanReason, like its static entry: turning it
//     on would enable budget thinking by default on a model used for utility
//     roles.
func familyDefaultsFor(provider ModelProvider, apiModel string) (familyDefaults, bool) {
	if provider != ProviderAnthropic {
		return familyDefaults{}, false
	}
	family, major, minor, ok := ParseAnthropicModelID(apiModel)
	if !ok {
		return familyDefaults{}, false
	}
	v := major*100 + minor
	switch {
	case v >= 500, (family == "opus" || family == "sonnet") && v >= 406:
		return familyDefaults{contextWindow: 1_000_000, maxOutputTokens: 128_000, canReason: true, attachments: true}, true
	case family == "opus" && v < 405 && v >= 400:
		return familyDefaults{contextWindow: 200_000, maxOutputTokens: 32_000, canReason: true, attachments: true}, true
	case family == "haiku" && v >= 400:
		return familyDefaults{contextWindow: 200_000, maxOutputTokens: 64_000, attachments: true}, true
	case v >= 400:
		return familyDefaults{contextWindow: 200_000, maxOutputTokens: 64_000, canReason: true, attachments: true}, true
	}
	return familyDefaults{}, false
}

// genericContextWindowFallback is the window assumed when nothing reports one.
const genericContextWindowFallback = 128_000

// localContextWindowFallback is the window assumed for a model of a local
// runtime (Ollama, llama.cpp, LM Studio) whose server reported none. Local
// servers run far below the trained maximum by default (Ollama: 4K-32K
// depending on VRAM) and Ollama truncates longer prompts silently, so the
// generic 128K guess would disable auto-compaction exactly where it matters.
const localContextWindowFallback = 8192

// isLocalRuntimeProvider reports whether models of the provider run on a
// local inference server whose runtime context is configured by the user.
func isLocalRuntimeProvider(p ModelProvider) bool {
	switch p {
	case ProviderOllama, ProviderLlamaCpp, ProviderLocal:
		return true
	}
	return false
}

// genericMaxOutputFallback is the output cap assumed when nothing reports one.
// 16,000 is the non-streaming default Anthropic recommends and is below the
// output cap of every current OpenAI, Gemini and Claude model (32K-128K). The
// previous 4,096 cut modern models off mid-answer, and on reasoning models the
// thinking tokens count against it, so replies could end before any text.
const genericMaxOutputFallback = 16_000

func fetchedModelContextWindow(contextWindow int64) int64 {
	if contextWindow > 0 {
		return contextWindow
	}
	return genericContextWindowFallback
}

// fetchedModelMaxOutputTokens returns the provider-reported output token limit
// when available. Otherwise it guesses: genericMaxOutputFallback, capped at a
// quarter of the context window so a small-window local model keeps room for
// its prompt (but never below min(4096, window/2), the previous guess).
func fetchedModelMaxOutputTokens(maxOutputTokens, contextWindow int64) int64 {
	if maxOutputTokens > 0 {
		return maxOutputTokens
	}
	if contextWindow <= 0 {
		return genericMaxOutputFallback
	}
	floor := min(int64(4096), contextWindow/2)
	return min(int64(genericMaxOutputFallback), max(contextWindow/4, floor))
}

// GetAllModels returns both static and dynamic models
func GetAllModels() map[ModelID]Model {
	result := make(map[ModelID]Model, len(SupportedModels()))
	for k, v := range SupportedModels() {
		result[k] = v
	}
	return result
}
