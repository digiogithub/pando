---
created_at: 2026-12-11T20:32:32.876389185Z
updated_at: 2026-12-11T20:32:32.876389185Z
tags:
    - pando
    - feature
    - compaction
    - context
    - session-search
---
# contextStrategy + session_history recall (implemented 2026-12-11)

Analysis: [[pando/analysis/compaction-vs-session-history-recall.md]]. Builds on [[pando/changes/harness-modernization-p0-p6.md]]. Local jj change, not pushed at time of writing.

## Pieces
- **Search backend** `internal/session/history` (`Searcher`, `Default/SetDefault`, `NewSQLiteSearcher`, wired in internal/app/app.go). Migrations `20261211000001_add_message_search.sql` (docs table + FTS5 `message_search` porter unicode61, delete trigger on messages, `message_search_state` watermark) and `20261211000002_message_search_state_cleanup.sql` (state cleanup on session delete). Lazy incremental `Sync` at each search (read-only check first, write tx only when needed). bm25 + snippet; phrase -> AND -> OR fallback; roles user/assistant by default, `tool` adds tool calls/results. Checkpoints, current summary and <system-update> notices are not indexed. `BeforeBoundary` uses the checkpoint tail start when present.
- **Tool** `session_history` (internal/llm/tools/session_history.go): query search or read window around `message_id` (around/before/after, limit, full). Session id from context only. Always advertised; prompt tool_guidance line when present.
- **Strategies** `contextStrategy` (global `Config.ContextStrategy`, per agent `agents.<n>.contextStrategy`; resolver `config.ResolveContextStrategy`): `compact` (default, LLM summary), `recall` (no summarizer call: deterministic checkpoint + verbatim tail ~15% of window, fallback to compact when tail >50% or nothing to compact), `hybrid` (`prompt.LeanSummarizerPrompt` + checkpoint sections).
- **All strategies**: summary gets "User requests" (verbatim, capped 600/4000, carried over), "Anchor index" (paths, URLs, SHAs, #refs, error lines, test names, config keys; normalised, carried over, cap 60) and the recovery footer when the agent has session_history. Goal, todos and running subagents go in the post-compaction <system-update> created with the boundary.
- **Checkpoint tail**: assistant checkpoint ends with `<!-- pando:checkpoint-tail=ID -->` as last line (parser `history.SplitTailMarker`, strict). `activeMessages` (agent/context_strategy.go) rebuilds [checkpoint] + tail + later; if the tail is missing, keeps everything since the previous checkpoint. `ListMessagesBySession` orders by created_at, rowid.
- Schema generator sorts the model enum (stable pando-schema.json).

## Verification
Full `go build ./...`, `go vet ./internal/...`, `go test ./...` green; `go test -race ./internal/llm/agent` green. Independent review found 7 issues (marker spoofing, same-second ordering, anchor growth, sync write contention, boundary with tail, index noise), all fixed with regression tests. Not evaluated on live models yet.

## Next
Recall eval (questions about the compacted region, Hermes-style) comparing compact / hybrid / recall before changing the default. No TUI/WebUI setting yet.
