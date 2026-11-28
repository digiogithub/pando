---
created_at: 2026-11-28T19:52:22.769652173Z
updated_at: 2026-11-28T19:52:22.769652173Z
tags:
    - fix
    - kb
    - remembrances
    - outdated
---
# Fix: KB exclude_outdated filter and in-place document update (v1.5.8, 2026-11-28)

Builds on [[learning-phase5-kb-mark-outdated-tool]]. Found while writing the KB port analysis for the Remembrances agent (2026-11-28).

## Bugs

1. **`exclude_outdated` never excluded anything.** `filterOutdated` (`internal/rag/kb/kb.go`) read `Document.Metadata["outdated"]`, but `MarkDocumentOutdated` (kb_mark_outdated tool and the memory GC) only sets the `kb_documents.outdated` column, and `outdated` is a reserved front-matter key that never reaches metadata. Documents marked outdated kept appearing in `kb_search_documents`.
2. **`UpdateDocument` was delete + insert** in two transactions. It reset `created_at`, `outdated`, `hits`, `importance`, `expires_at`, `memory_key/scope`, `source`, changed the row id, and a failure between the two transactions lost the document. Every sync/watcher re-index of a `.kb` file therefore also cleared the outdated flag.

## Changes

- `internal/rag/kb/kb.go`
  - `filterOutdated` now checks `Document.Outdated` (column, loaded by both search legs) plus a truthy metadata `outdated` (`metadataOutdated`).
  - `GetDocument` now loads the memory-layer columns through a shared `getDocumentWhere` helper (also used by `GetMemoryByKey` in `memory.go`).
  - `updateDocument` updates in place in one `db.RunTx`: embed first (`embedChunks`, outside the tx), then delete old chunks + FTS rows (`deleteDocumentChunksTx`), `UPDATE kb_documents SET content, metadata, updated_at`, re-index wiki links, insert chunks (`insertChunksTx`). Missing path => inserted (`insertDocumentTx`), same contract as before.
  - `AddDocumentWithEmbeddings` / `deleteDocument` reuse the new helpers; `marshalMetadata` factored out.
- `internal/llm/tools/remembrances_kb.go` (kb_add_document update path) and `internal/rag/kb/memory.go` (keyless memory update): the filesystem mirror front matter now carries the existing `outdated` flag and memory fields, so mirror and DB stay consistent.

## Decision

The outdated flag is sticky across content updates (kb_add_document rewrite, sync, watcher). There is still no "un-mark" tool; reviving a doc means editing the DB or deleting/re-adding. Follow-up candidates: sync honouring front matter `outdated: true` on a fresh DB, and an unmark tool.

Noticed, not fixed: `upsertMemoryByKey` writes `kb_documents.content` directly and never (re)builds chunks/embeddings, so key-based memories rely on other recall paths.

## Verification

- New `internal/rag/kb/update_inplace_test.go`: search excludes marked docs; update keeps id/created_at/memory columns and rebuilds FTS + links; update of a missing path inserts.
- `go test ./...` green; `go test -race ./internal/rag/kb/` green; `go vet` clean.
