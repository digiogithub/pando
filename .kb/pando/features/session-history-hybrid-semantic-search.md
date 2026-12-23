---
created_at: 2026-12-23T21:45:51.249036388Z
updated_at: 2026-12-23T21:45:51.249036388Z
tags:
    - pando
    - feature
    - session-search
    - context
    - embeddings
---
# session_history phase 4: message-aligned embeddings + hybrid ranking (2026-12-23)

Builds on [[pando/features/session-history-v2-outline-paging-eval.md]] and [[pando/changes/it4-long-sessions.md]]. Design source: /tmp/pando-review/05-long-session-context.md section 6.5 phase 4. Owner decision 2026-12-23: build it. Uncommitted at time of writing.

## Design
- New table `message_embeddings` (migration 20261224000001_add_message_embeddings.sql): one row per chunk of one rendered part of a message: session_id, message_id, chunk, role, part (text|tools), tool_name, char_offset (rune offset in the full rendering = Read offset), char_len, created_at, seq (messages rowid), text_hash, model, dim, embedding (float32 LE blob). Index (session_id, model, dim). `message_embedding_state` = per-session high-water mark of messages.updated_at + model. Triggers: delete with message, delete with session (retention like message_search).
- `internal/session/history/semantic.go`: `SemanticIndex` (own `Embedder` interface; remembrances document embedder satisfies it). Incremental Sync: only messages with updated_at >= mark; per message, chunks whose text_hash is unchanged keep their vector; per-message delete+insert committed in batches (no session-wide delete/re-insert). Chunks 1000 runes / overlap 150, cut at newline/space, 32 K runes per part, 96 chunks per message; text parts prefixed with role. Lazy: first semantic search of a session starts a single-flight background pass; the search waits EnsureWait (3 s) max, else returns lexical with a note; pass continues (5 min cap). Backend failure -> 2 min cooldown, lexical + note. Query embedding timeout 5 s. Vector search: SQL filter session_id+model+dim+role/part/region/tool_name before decoding any vector; best chunk per message.
- `hybrid.go`: `SearchRanked` + `SearchInfo{Ranking, Note, LexicalHits, Widened}`; `SearchOptions.Ranking` auto|lexical|hybrid; `Hit.Offset`. Fusion = score CombSUM: bm25/maxbm25 + 0.7 * min-max cosine; whole-query lexical matches (phrase/all terms) stay ahead of partial ones; recency x(1+0.02*position); strong matches within 12% are ordered newest first (latest value). Plain RRF k=60 was tried: it regressed en->es with nomic (MRR .81->.59) because mid-ranked filler in both legs beat the lexical top hit.
- `SearchAutoWidenRanked`: widening decided on the lexical leg; if widened lexical also 0, the unwidened hybrid hits are kept.
- Tool `session_history`: new `ranking` param, header shows ranking, `Note:` line, `offset=N` on semantic hits.
- App: `initSessionHistorySemantic` (internal/app/remembrances_indexer.go, called from app.go) attaches the index when remembrances has a document embedder; model id = provider/model; debounced (20 s idle) background refresh only for sessions already searched semantically.

## Scorecard (34 queries, R@1/MRR, default path)
lexical: overall .64/.692, paraphrase .33/.458, es->en 0/0, en->es .75/.812, latest 0/.417.
nomic-embed-text (local ollama, 974 chunks in ~3.3 s): overall .76/.770, paraphrase .67/.667, es->en 0/.033, en->es .75/.812, latest 1/1, exact/keyword/tool 1/1. No class regresses.
fake-concept: overall .79/.824, es->en .40/.44. fake-hash (no semantics) gated only on exact/keyword/tool/deep/latest.
embeddinggemma-2 failed to load in local ollama (CUDA OOM); not measured. es->en needs a multilingual embedder (bge-m3 / multilingual-e5): nomic is English-only.

## Verification
go test ./internal/session/... ./internal/rag/... ./internal/evals/... ./internal/app/ ./internal/llm/tools/ ./internal/llm/agent/ green; -race on semantic tests green; vet clean; go build ./... ok. Real-embedder run: `PANDO_RETRIEVAL_EMBEDDER=ollama:nomic-embed-text go test ./internal/evals/retrieval -run TestHybrid -v`.

## Risks / follow-ups
Fusion constants tuned on 34 queries (overfit risk). Brute-force cosine per session (fine to ~10^4 chunks; long tool-heavy sessions may need quantisation/ANN). No config switch to disable (uses remembrances embedder whenever remembrances is enabled). Cross-session remembrances index (events table) unchanged: still global scan + replace-all.
