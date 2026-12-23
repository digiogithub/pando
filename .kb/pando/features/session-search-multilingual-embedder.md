---
created_at: 2026-12-23T22:58:32.50903875Z
updated_at: 2026-12-23T22:58:32.50903875Z
tags:
    - pando
    - feature
    - session-search
    - embeddings
---
# Session search: configurable (multilingual) embedder (2026-12-23)

Builds on [[pando/features/session-history-hybrid-semantic-search.md]]. Owner decision 2026-12-23: a multilingual embedder is a CONFIGURABLE option; nomic-embed-text stays the default. Uncommitted at time of writing.

## What changed
- `internal/config/session_search.go` (new): `SessionSearchConfig` (`sessionSearch` JSON / `[SessionSearch]` TOML) with `semantic` (*bool, default on), `embeddingProvider`, `embeddingModel`, `embeddingBaseURL`, `embeddingAPIKey`. `ResolveEmbedder(rem, defaultModel)` returns `EmbedderSettings` + `shared` (empty block or same provider/model/url/key = reuse the remembrances document embedder). Provider/URL/key inherit from remembrances only when the provider is the same. `EmbedderSettings.ID()` = provider/model (the id stored per vector). `UpdateSessionSearchEmbeddingModel` persists.
- `internal/config/config.go`: `Config.SessionSearch` field.
- `internal/rag/service.go`: `NewEmbedderFromSettings` (same credential resolution as remembrances).
- `internal/app/remembrances_indexer.go`: `initSessionHistorySemantic` honours `sessionSearch.semantic=false`, picks embedder via `sessionHistoryEmbedder` (shared instance or dedicated one; `newSessionSearchEmbedder` var for tests); `sessionHistoryEmbeddingModel(cfg, ss)`.
- `internal/api/handlers_settings.go`: `session_search_embedding_model` in GET/PUT /api/v1/settings (applies on restart). No UI.
- Docs: new `docs/session-history.md`, section in `docs/configuration.md`.

## No vector mixing (verified, no code change needed)
semantic.go already: state table model mismatch resets the mark; stored vectors of another model are ignored (not reused); vector search SQL filters session_id+model+dim; Progress counts current model only. Interrupted pass keeps new-model rows and resumes. New test `TestSemanticModelSwitchLazyNoMix`.

## Scorecard (33 queries, R@1/MRR, default fusion vectorWeight 0.7)
- nomic-embed-text: overall .76/.770; paraphrase .67/.667; es->en 0/.033; en->es .75/.812; latest 1/1; exact/keyword/tool 1/1.
- bge-m3 (pulled 2026-12-23, 1.2 GB, 1024 dim): overall .76/.799; paraphrase .50/.533; es->en .20/.333; en->es .75/.875; latest 1/1; exact/keyword/tool 1/1. Eval ~2x slower.
- Experiment vectorWeight 1.0: bge-m3 .79/.828 (paraphrase .67/.694, es->en unchanged) but nomic en->es regresses (.50/.613, gate fails). 1.5: bge-m3 es->en .40/.567 but paraphrase gate fails. Default kept 0.7; documented only. es->en is limited by partial lexical matches dominating the fusion (lexical top = 1.0 vs vector max 0.7).
- embeddinggemma-2 (installed) fails to load in local ollama: asks for ~280 GB CUDA compute buffer (model context metadata), not a VRAM shortage.

## Verification
go test ./internal/session/... ./internal/rag/... ./internal/evals/... ./internal/app/ ./internal/config/... ./internal/api/ -count=1 green; -race on semantic/hybrid tests green; vet clean; go build ./... ok. New tests: TestSessionSearchResolveEmbedder, TestSessionSearchConfigJSON, TestSessionSearchConfigViper (json+toml through viper), TestSessionHistoryEmbedderSelection, TestSemanticModelSwitchLazyNoMix, TestSessionSearchEmbeddingModelSettingsRoundTrip.

## Follow-ups
Optional per-model `vectorWeight` knob (e.g. 1.0 for bge-m3) if owner wants it. Two processes with different models on one DB thrash re-embedding (documented).
