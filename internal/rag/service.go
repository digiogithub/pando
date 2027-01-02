// Package rag provides the RemembrancesService that bundles KB, Events, and Code indexing.
package rag

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/rag/code"
	"github.com/digiogithub/pando/internal/rag/embeddings"
	"github.com/digiogithub/pando/internal/rag/events"
	"github.com/digiogithub/pando/internal/rag/kb"
)

// RemembrancesService groups KB, Events, and Code indexing stores.
// All components share the same SQLite database connection and use
// provider-configured embedders.
type RemembrancesService struct {
	KB           *kb.KBStore
	Events       *events.EventStore
	Code         *code.CodeIndexer
	docEmbedder  embeddings.Embedder
	codeEmbedder embeddings.Embedder
}

func (s *RemembrancesService) DocumentEmbedder() embeddings.Embedder {
	if s == nil {
		return nil
	}
	return s.docEmbedder
}

// SetDocumentEmbedder overrides the document embedder DocumentEmbedder()
// returns. docEmbedder is otherwise only set by
// NewRemembrancesService; this exists so tests that construct a
// RemembrancesService directly (a bare &RemembrancesService{KB: store}
// struct literal, common across internal/api and internal/llm/tools tests)
// can exercise callers of DocumentEmbedder() — e.g. the embedding-staleness
// check on GET /api/v1/remembrances/enrichment (PANDO-US-0029) — without
// going through the full provider-config wiring.
func (s *RemembrancesService) SetDocumentEmbedder(e embeddings.Embedder) {
	if s == nil {
		return
	}
	s.docEmbedder = e
}

// NewRemembrancesService creates a RemembrancesService from the app configuration and an
// existing SQLite connection. Returns nil (no error) when remembrances is disabled.
func NewRemembrancesService(db *sql.DB, cfg *config.RemembrancesConfig) (*RemembrancesService, error) {
	if cfg == nil || !cfg.Enabled {
		return nil, nil
	}

	// Resolve API key and base URL for the document embedding provider.
	docAPIKey, docBaseURL := resolveEmbedderCredentials(cfg.DocumentEmbeddingProvider, cfg.DocumentEmbeddingAPIKey, cfg.DocumentEmbeddingBaseURL)
	docEmbedder, err := embeddings.NewEmbedder(
		cfg.DocumentEmbeddingProvider,
		cfg.DocumentEmbeddingModel,
		docAPIKey,
		docBaseURL,
	)
	if err != nil {
		return nil, fmt.Errorf("remembrances: create document embedder (%s/%s): %w",
			cfg.DocumentEmbeddingProvider, cfg.DocumentEmbeddingModel, err)
	}

	// Resolve API key and base URL for the code embedding provider.
	var codeEmbedder embeddings.Embedder
	if cfg.CodeEmbeddingProvider == cfg.DocumentEmbeddingProvider &&
		cfg.CodeEmbeddingModel == cfg.DocumentEmbeddingModel &&
		cfg.CodeEmbeddingBaseURL == cfg.DocumentEmbeddingBaseURL {
		codeEmbedder = docEmbedder
	} else {
		codeAPIKey, codeBaseURL := resolveEmbedderCredentials(cfg.CodeEmbeddingProvider, cfg.CodeEmbeddingAPIKey, cfg.CodeEmbeddingBaseURL)
		codeEmbedder, err = embeddings.NewEmbedder(
			cfg.CodeEmbeddingProvider,
			cfg.CodeEmbeddingModel,
			codeAPIKey,
			codeBaseURL,
		)
		if err != nil {
			return nil, fmt.Errorf("remembrances: create code embedder (%s/%s): %w",
				cfg.CodeEmbeddingProvider, cfg.CodeEmbeddingModel, err)
		}
	}

	workers := cfg.IndexWorkers
	kbStore := kb.NewKBStore(db, docEmbedder, cfg.ChunkSize, cfg.ChunkOverlap)
	kbStore.SetSyncWorkers(workers)
	// Recorded on every chunk this store writes so a later document embedder
	// change can be detected instead of silently degrading recall (PANDO-US-0029).
	kbStore.SetEmbeddingModel(cfg.DocumentEmbeddingModel)
	// Honor Remembrances.KBWikiLinks: when off, no [[wiki link]] is indexed and
	// the graph queries answer empty. config.Get() is nil-safe and defaults to on.
	kbStore.SetWikiLinksEnabled(config.Get().KBWikiLinksEnabled())
	eventStore := events.NewEventStore(db, docEmbedder)
	codeIndexer := code.NewCodeIndexer(db, codeEmbedder, workers)
	if err := codeIndexer.RemoveSecretFiles(context.Background()); err != nil {
		logging.Warn("Cannot remove credential files from the code index", "error", err)
	}
	// Honor the TokenOptimization.BuildCodeGraph toggle (lean-ctx Phase 4). The
	// flag lives on the top-level config, not RemembrancesConfig; config.Get()
	// is nil-safe and defaults to graph-on.
	codeIndexer.SetGraphEnabled(config.Get().BuildCodeGraphEnabled())
	// Skip the same directories the file watchers do (WatchExclude on top of
	// the built-in defaults and .gitignore/.pandoignore).
	if appCfg := config.Get(); appCfg != nil {
		codeIndexer.SetWatchExclude(appCfg.WatchExclude)
	}

	return &RemembrancesService{
		KB:           kbStore,
		Events:       eventStore,
		Code:         codeIndexer,
		docEmbedder:  docEmbedder,
		codeEmbedder: codeEmbedder,
	}, nil
}

// resolveEmbedderCredentials returns the API key and base URL for an embedding provider.
// For "openai-compatible", it uses the explicitly supplied customAPIKey and customBaseURL.
// For all other providers it falls back to the global Providers config; for
// "ollama" a non-empty customBaseURL takes precedence.
func resolveEmbedderCredentials(provider, customAPIKey, customBaseURL string) (apiKey, baseURL string) {
	if provider == "openai-compatible" {
		return customAPIKey, customBaseURL
	}
	apiKey, baseURL = resolveProviderCredentials(provider)
	// The remembrances base URL overrides the ollama provider default, exactly
	// as the settings "Test connection" check resolves it; ignoring it here
	// made the running service fall back to localhost:11434 after a restart.
	if provider == "ollama" && strings.TrimSpace(customBaseURL) != "" {
		baseURL = models.ResolveOllamaRawBaseURL(strings.TrimSpace(customBaseURL))
	}
	return apiKey, baseURL
}

// resolveProviderCredentials looks up the API key and base URL for a provider from the current app config.
func resolveProviderCredentials(provider string) (apiKey, baseURL string) {
	cfg := config.Get()
	if cfg == nil {
		return "", ""
	}
	// Map embedding provider names to LLM provider names used in pando config.
	switch provider {
	case "openai":
		if p, ok := cfg.Providers[models.ProviderOpenAI]; ok {
			return p.APIKey, p.BaseURL
		}
	case "google", "gemini":
		if p, ok := cfg.Providers[models.ProviderGemini]; ok {
			return p.APIKey, p.BaseURL
		}
	case "anthropic", "voyage":
		if p, ok := cfg.Providers[models.ProviderAnthropic]; ok {
			return p.APIKey, p.BaseURL
		}
	case "ollama":
		if p, ok := cfg.Providers[models.ProviderOllama]; ok {
			return "", models.ResolveOllamaRawBaseURL(p.BaseURL)
		}
		return "", models.ResolveOllamaRawBaseURL("")
	}
	return "", ""
}

// NewEmbedderFromSettings builds an embedder from resolved settings the way
// NewRemembrancesService builds the document embedder: provider credentials
// and base URL come from the app config unless the settings carry their own
// (openai-compatible, or an ollama base URL override). Session search uses it
// for its own embedding model (config.SessionSearchConfig).
func NewEmbedderFromSettings(s config.EmbedderSettings) (embeddings.Embedder, error) {
	apiKey, baseURL := resolveEmbedderCredentials(s.Provider, s.APIKey, s.BaseURL)
	return embeddings.NewEmbedder(s.Provider, s.Model, apiKey, baseURL)
}
