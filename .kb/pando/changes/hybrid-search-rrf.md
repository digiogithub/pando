---
created_at: 2026-12-25T07:11:10.88211655Z
updated_at: 2026-12-25T07:13:34.102866447Z
tags:
    - change
    - rag
    - remembrances
importance: 0.5
---
# hybrid_search_remembrances on Reciprocal Rank Fusion (2026-12-25)

Follow-up to review 2026-12 ([[pando/analysis/review-2026-12/02-advanced-tools.md]]) and [[pando/changes/it11-analysed-improvements-v1.25.0.md]] (memory_search).

## What changed
- `internal/rag/hybrid.go`: `RemembrancesService.HybridSearch` builds three legs: kb, sessions and ONE code leg. `fuseHybridLegs` runs legs concurrently (WaitGroup + panic recovery, same pattern as memory_search `runLegs`) and fuses per-leg ranks with `rag.FuseRRF(k=RRFK=60)`. Raw scores from different retrievers are no longer sorted together. `Score` is the fused RRF score, `Rank` the fused position.
- Code leg (`mergedCodeLeg`): every project in `ProjectIDs` is searched concurrently and the projects are fused into one ranked code list first (same `fuseHybridLegs`), matching memory_search, so many project_ids do not take more top slots. A failing project becomes a note (`code project <id> failed: ...`); the code leg fails only when every project failed, and then it is itself a note (`code failed: every hybrid search leg failed: ...`).
- A failing leg (error or panic) becomes a note; an error is returned only when every leg failed. Previously KB/events errors failed the whole call and code errors were silently skipped.
- New `HybridSearchWithNotes` returns `HybridSearchResponse{Results, Notes}`; `HybridSearch` keeps its signature and wraps it.
- Fusion keys: `doc:<path>` (KB, multiple chunks of one doc collapse to the best one), `event:<id>`, `code:<project>:<file>:<line>:<namepath>`.
- Code hits: content = DocString, else Signature, else first non-blank SourceCode line, capped at 400 runes (`codeSnippet`).
- Session hits: whitespace-collapsed excerpt capped at 600 runes with `truncated: true`; the event metadata map is dropped; new fields `event_id`, `event_at` (RFC3339 UTC); `session_id` kept.
- `internal/llm/tools/remembrances_hybrid.go`: uses `HybridSearchWithNotes`, adds `notes` to the structured output when present; description mentions RRF and excerpts.

## Callers
Only `hybrid_search_remembrances` (also the legacy alias inside memory_search) calls `RemembrancesService.HybridSearch`. The enricher does not.

## Verification
- `internal/rag/hybrid_test.go`: fusion order with legs on different score scales, limit, failing + panicking leg become notes, all-legs-fail error, merged code leg (two projects interleave as one list; failing project is a note; all projects failing leaves KB results plus a note), event excerpt bound/metadata drop/ids, code snippet fallbacks and rune bound.
- `go build ./...`, `go vet ./internal/rag ./internal/llm/tools`, `go test ./internal/rag/... ./internal/llm/tools/... ./internal/llm/agent/...` all pass; `-race` on the new tests passes.

## Risk
`score` is now an RRF value (~0.016-0.05), not a 0-1 relevance; no in-repo consumer thresholds on it.
