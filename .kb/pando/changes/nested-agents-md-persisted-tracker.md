---
created_at: 2026-12-25T07:13:55.362116965Z
updated_at: 2026-12-25T07:13:55.362116965Z
tags:
    - change
---
# Nested AGENTS.md tracker persisted per session (2026-12-25)

Follow-up to [[pando/changes/it11-analysed-improvements-v1.25.0.md]] ("nested AGENTS.md on demand").

## Problem
The "already injected" set of nested instruction files (subdir AGENTS.md/PANDO.md/CLAUDE.md appended as a system-reminder to view/edit/write/patch results) lived only in memory. After a Pando restart or a resumed session (TUI, WebUI, ACP session/load) the same file was injected again: duplicate context, wasted tokens.

## Design
- New table `session_nested_context_files(session_id FK sessions ON DELETE CASCADE, abs_path, content_hash, injected_at, PK(session_id, abs_path))`, migration `20261225120001_add_session_nested_context_files.sql`.
- Hand-written queries (same convention as frozen_prompts.go, not sqlc): `internal/db/nested_context_files.go` — `ListSessionNestedContextFiles`, `UpsertSessionNestedContextFile`, `DeleteSessionNestedContextFiles`.
- `internal/llm/agent/nested_context.go`: tracker maps session -> abs path -> SHA-256 of the injected (capped) content. Loaded from the DB once per session on first use; memory is authoritative while the process runs. Store = the FrozenPromptStore wired by `agent.SetFrozenPromptStore` type-asserted to new `NestedContextStore` interface (no app.go / interface change). Store errors logged at debug and ignored (worst case: one duplicate injection).
- Edited file (different hash) is injected once more.
- Reset: `nestedCtx.forget` clears memory + DB rows. Moved from `afterCompaction` (system_updates.go, compaction mode only) to `generateAndPersistSummary` (agent.go) so both compaction and manual summarize reset — the summary boundary drops earlier notes, so re-injection is correct. Plain restart with full history: no re-injection.
- Session deletion: FK cascade + existing `ForgetSessionPersona` -> `nestedCtx.forget`.

## Verification
- `TestNestedContextPersistsAcrossRestart` (restart does not re-inject; edited file re-injected once; forget/compaction re-injects after restart), `TestNestedContextEditedFileWithoutStore`, `TestSessionNestedContextFilesQueriesAndCascade` (internal/db).
- go build ./..., go vet internal/db internal/llm/agent, go test ./internal/llm/... ./internal/db/... ./internal/session/... ./cmd/... all green.

## Known gaps
- Tool-result clearing (context_budget.go) may stub out an old tool result carrying the note without resetting the tracker; pre-existing, not addressed.
- Hash covers the injected content (8 KB cap); edits beyond the cap are not detected.
