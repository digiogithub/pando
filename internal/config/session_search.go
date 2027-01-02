package config

import (
	"fmt"
	"strings"
)

// SessionSearchConfig configures the semantic leg of session_history search
// (message-aligned embeddings of the current session, see
// docs/session-history.md). By default it reuses the remembrances document
// embedder (nomic-embed-text on a stock install), so nobody has to download
// another model. Set EmbeddingModel to use a different model for session
// search only, for example a multilingual one (bge-m3) so a Spanish query
// finds an English message. Remembrances (KB, events) keep their own model.
//
// Vectors are stored with their model id; switching the model re-embeds each
// session lazily on its next semantic search and never mixes vectors of
// different models. Changes apply on restart.
type SessionSearchConfig struct {
	// Semantic enables the semantic leg (hybrid ranking). Default true; nil
	// inherits the default. When false session_history is lexical only.
	// It also needs remembrances to be enabled.
	Semantic *bool `json:"semantic,omitempty" toml:"Semantic,omitempty"`
	// EmbeddingProvider is the embedding provider for session search (ollama,
	// openai, openai-compatible, google, voyage). Empty inherits
	// remembrances.document_embedding_provider.
	EmbeddingProvider string `json:"embeddingProvider,omitempty" toml:"EmbeddingProvider,omitempty"`
	// EmbeddingModel is the embedding model for session search. Empty reuses
	// the remembrances document model (default nomic-embed-text).
	EmbeddingModel string `json:"embeddingModel,omitempty" toml:"EmbeddingModel,omitempty"`
	// EmbeddingBaseURL overrides the provider URL (required for
	// openai-compatible). Empty inherits the remembrances document base URL
	// when the provider is the same, else the provider's configured URL.
	EmbeddingBaseURL string `json:"embeddingBaseURL,omitempty" toml:"EmbeddingBaseURL,omitempty"`
	// EmbeddingAPIKey is the API key for openai-compatible. Empty inherits the
	// remembrances document key when the provider is the same.
	EmbeddingAPIKey string `json:"embeddingAPIKey,omitempty" toml:"EmbeddingAPIKey,omitempty"`
}

// SemanticEnabled reports whether the semantic leg is on (default true).
func (c SessionSearchConfig) SemanticEnabled() bool {
	return c.Semantic == nil || *c.Semantic
}

// EmbedderSettings is a resolved embedding backend.
type EmbedderSettings struct {
	Provider string
	Model    string
	BaseURL  string
	APIKey   string
}

// ID is the model identity stored with every vector: provider/model.
func (e EmbedderSettings) ID() string {
	return strings.ToLower(strings.TrimSpace(e.Provider)) + "/" + strings.TrimSpace(e.Model)
}

// ResolveEmbedder returns the embedder session search uses and whether it is
// the remembrances document embedder itself (shared, so the caller can reuse
// that instance). defaultModel resolves an empty model for a provider (the
// embeddings package default); it may be nil.
func (c SessionSearchConfig) ResolveEmbedder(rem RemembrancesConfig, defaultModel func(provider string) string) (EmbedderSettings, bool) {
	doc := EmbedderSettings{
		Provider: strings.ToLower(strings.TrimSpace(rem.DocumentEmbeddingProvider)),
		Model:    strings.TrimSpace(rem.DocumentEmbeddingModel),
		BaseURL:  strings.TrimSpace(rem.DocumentEmbeddingBaseURL),
		APIKey:   rem.DocumentEmbeddingAPIKey,
	}
	if doc.Model == "" && defaultModel != nil {
		doc.Model = defaultModel(doc.Provider)
	}
	provider := strings.ToLower(strings.TrimSpace(c.EmbeddingProvider))
	model := strings.TrimSpace(c.EmbeddingModel)
	if provider == "" && model == "" && strings.TrimSpace(c.EmbeddingBaseURL) == "" {
		return doc, true
	}
	out := EmbedderSettings{Provider: provider, Model: model, BaseURL: strings.TrimSpace(c.EmbeddingBaseURL), APIKey: c.EmbeddingAPIKey}
	if out.Provider == "" {
		out.Provider = doc.Provider
	}
	sameProvider := out.Provider == doc.Provider
	if out.Model == "" {
		if sameProvider {
			out.Model = doc.Model
		} else if defaultModel != nil {
			out.Model = defaultModel(out.Provider)
		}
	}
	if sameProvider {
		if out.BaseURL == "" {
			out.BaseURL = doc.BaseURL
		}
		if out.APIKey == "" {
			out.APIKey = doc.APIKey
		}
	}
	shared := out.Provider == doc.Provider && out.Model == doc.Model && out.BaseURL == doc.BaseURL && out.APIKey == doc.APIKey
	return out, shared
}

// UpdateSessionSearchEmbeddingModel sets sessionSearch.embeddingModel ("" =
// reuse the remembrances document model) and persists it. It applies on
// restart.
func UpdateSessionSearchEmbeddingModel(model string) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	model = strings.TrimSpace(model)
	old := cfg.SessionSearch.EmbeddingModel
	cfg.SessionSearch.EmbeddingModel = model
	if err := updateCfgFile(cfg, func(c *Config) {
		c.SessionSearch.EmbeddingModel = model
	}); err != nil {
		cfg.SessionSearch.EmbeddingModel = old
		return err
	}
	return nil
}
