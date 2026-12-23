---
created_at: 2026-12-23T20:21:10.224730891Z
updated_at: 2026-12-23T20:21:10.224730891Z
tags:
    - feature
---
# Durable tool output store (2026-12-23)

Review item: /tmp/pando-review/05-long-session-context.md P0 "Large tool outputs are lost".

## What changed
Auto-cached tool outputs (over 15 KB / 300 lines, see cache_interceptor.go) used to live only in the in-memory LRU (SessionCache). After a restart or an eviction, cache_read could not get them back. Now each one is also written to SQLite.

- Migration `internal/db/migrations/20261223000001_add_tool_output_store.sql`: table `tool_output_store` (seq PK, cache_id UNIQUE, session_id, tool_call_id, tool_name, codec raw|gzip, raw_bytes, stored_bytes, total_lines, content BLOB, created_at ms), index (session_id, seq), trigger `tool_output_store_sessions_ad` that deletes rows when a session is deleted. There is no FK because mesnada sub-agent sessions are not rows of `sessions`.
- `internal/db/tool_outputs.go`: hand-written queries (skill_usage.go convention, not sqlc): InsertToolOutput (upsert), GetToolOutput(session, cache_id), TrimSessionToolOutputs / TrimToolOutputs (window SUM over seq DESC, delete oldest), DeleteSessionToolOutputs, ToolOutputUsage.
- `internal/llm/tools/cache_store.go`: `ToolOutputStore` interface, `SetToolOutputStore`, `SQLToolOutputStore`. Content of 1 KB or more is gzip BestSpeed (stdlib, no new dependency), otherwise raw. Save does insert and trims in a single `db.RunTx`. Caps: `ToolOutputSessionCapBytes` = 64 MB and `ToolOutputGlobalCapBytes` = 512 MB, both in stored (compressed) bytes, oldest deleted first. An output over the session cap is not persisted.
- `cache.go`: Store split into `insertLocked`. GetPage, SearchInCache and Get call `ensureLoaded`, which reloads from the store when the LRU misses, scoped to the cache's session.
- `cache_interceptor.go`: `persistToolOutput` runs after `cache.Store` (synchronous, 10 s timeout). A failure is only logged.
- `cache_read.go`: when there is no cache in ctx, it uses `EnsureSessionCache(sessionID)` instead of failing.
- `internal/app/app.go`: `tools.SetToolOutputStore(tools.NewSQLToolOutputStore(conn))`.

## Redaction
Messages store tool results verbatim: there is no redact pass and no per-tool "sensitive" flag. The store keeps the same bytes, so it has parity with the messages and the LRU.

## Tests
`internal/llm/tools/cache_store_test.go`:
- reload after a simulated restart
- cache_read without a registered cache
- cleanup on session delete (trigger and DeleteSession)
- per-session and global caps
- redaction parity
- store disabled

Commands run: `go test ./internal/llm/tools -run 'Cache|Intercept'`, `go test ./internal/db/...`, vet, `go build ./...`. All pass.
