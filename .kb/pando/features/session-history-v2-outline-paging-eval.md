---
created_at: 2026-12-23T20:22:17.878007682Z
updated_at: 2026-12-23T20:22:17.878007682Z
tags:
    - pando
    - feature
    - session-search
    - context
---
# session_history v2 phase 1: outline, in-message paging, auto-widen, filters, offline eval (2026-12-23)

Builds on [[pando/features/context-strategy-session-history-recall.md]]. Design: review /tmp/pando-review/05-long-session-context.md, section 6 phase 1. Uncommitted at time of writing.

## What changed
- `internal/session/history/history.go`: `Hit.Tools`; `Region*` constants + `ValidRegion`; `SearchOptions.Region` (all|compacted|active; `BeforeBoundaryOnly` = compacted) and `ToolName`; `Excerpt.Offset/Total`; `ReadOptions.Offset`; `OutlineOptions`, `Turn`, `ToolCount`, `Outline`; `Searcher.Outline` added to the interface; `SearchAutoWiden` helper (when roles and tool_name are unset and user/assistant return 0 hits, re-search with tool role).
- `internal/session/history/sqlite.go`: Search region filter (active = from boundary on), tool_name filter via `json_each(messages.parts)`, distinct tool names per hit; Read `Offset` > 0 returns the anchor only from that rune offset with the 12000 cap, errors past the end; `excerptAt`.
- `internal/session/history/outline.go` (new): one entry per real user turn (system-update notices join the turn), summary/checkpoint messages as own `[summary]` entries; gist user 100 chars, last assistant text 80 chars, tool call counts; region/tool_name filters; offset (negative = from end), limit 40 default, 100 max, NextOffset.
- `internal/llm/tools/session_history.go`: new params `offset`, `region`, `tool_name`; no query + no message_id = outline (was an error); auto-widen note in results; `tool=` on hits; truncation note now `[truncated at char N of T; continue with message_id=X offset=N]` (fixes the wrong "full=true" hint); description updated; existing output cap unchanged.
- `internal/evals/retrieval` (new, no build tag, no model calls): deterministic corpus (2 sessions, 744 messages, seed 20261223), 34 queries in 9 classes, recall@1/5/10 + MRR@10 for default-roles / auto-widen / all-roles, scorecard via t.Log (or file with PANDO_RETRIEVAL_SCORECARD), baseline regression gate on auto-widen.

## Baseline scorecard (auto-widen)
exact 1.00/1.000 (R@5/MRR), keyword 1.00/1.000, paraphrase 0.67/0.458, es->en 0.00/0.000, en->es 1.00/0.812 (shared tokens like staging/frontend/format), tool-only 1.00/1.000 (default roles 0), deep-tool 1.00, beyond-cap 0 (32 KB index cap, known gap F10), latest-value R@1 0.00 / MRR 0.417 (bm25 has no recency), overall 0.79/0.692 (default roles 0.67/0.571).
Conclusion: lexical gaps are cross-language es->en and paraphrase; also latest-value ranking. These are the targets for any phase-4 hybrid ranking.

## Verification
`go test ./internal/session/... ./internal/llm/tools/ ./internal/evals/... -count=1` green; `go vet` on those packages and `-tags recalleval ./internal/evals/recall` clean; `go build ./...` green. New tests: outline_test.go (outline paging/filters, search region/tool_name/widen, read offset), session_history_test.go (outline mode formatting, widen note, continuation note, validation).
