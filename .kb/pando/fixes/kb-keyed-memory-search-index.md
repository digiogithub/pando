---
created_at: 2026-11-28T20:16:47.6259252Z
updated_at: 2026-11-28T20:16:47.6259252Z
tags:
    - fix
    - kb
    - memory
    - remembrances
---
# Fix: keyed memories were never indexed for search (v1.5.9, 2026-11-28)

Follow-up of [[kb-outdated-filter-inplace-update]].

## Bug

`upsertMemoryByKey` (`internal/rag/kb/memory.go`), the path behind the `remember` tool and `kb_add_document` with tag `memory` + `key`, wrote only the `kb_documents` row through `INSERT ... ON CONFLICT(memory_key)`. It never created chunks, FTS rows or embeddings, on insert or update. Both search legs work on `kb_chunks`, so every keyed memory was invisible to `kb_search_documents`, hybrid search and the memory enricher's search path. Wiki links were indexed outside the transaction, after the row was written.

## Changes

- `internal/rag/kb/memory.go`
  - `upsertMemoryByKey`: chunk and embed first (`embedChunks`, outside the tx). Then, in one `db.RunTx`: key existence check, the same `INSERT ... ON CONFLICT` upsert, reload of id/file_path, `deleteDocumentChunksTx`, `insertChunksTx`, `indexDocumentLinks`. An embedding failure now fails the upsert, as `kb_add_document` already does.
  - New `ReindexUnchunkedMemories(ctx)`: backfills keyed memories with content and no chunks (`rechunkDocument`, which leaves the row untouched). It is idempotent and stops at the first failure; the next start resumes.
- `internal/rag/kb/kb.go`: `embedChunks` tolerates a nil embedder and stores FTS-only chunks (tests construct stores without an embedder).
- `internal/app/remembrances.go` + `internal/app/app.go`: `initKBMemoryReindex` runs the backfill in the background at startup, skipped with `SkipStartupIndexing`.

## Verification

- New `internal/rag/kb/memory_index_test.go`: a keyed memory is searchable after insert; an update replaces its FTS content and keeps one embedded chunk; the backfill indexes only unchunked keyed memories with content and is idempotent.
- `go test ./...` green, `go test -race ./internal/rag/kb/` green, `go vet` clean.
- The project DB (`.pando/data/pando.db`) has 0 keyed memories, so there was nothing real to backfill locally.
