---
created_at: 2026-12-11T22:30:37.280097115Z
updated_at: 2026-12-11T22:30:37.280097115Z
tags:
    - pando
    - fix
    - compaction
    - context
---
# Compaction thrash + token counters (2026-12-11, v1.10.0)

Found by the live recall eval (internal/evals/recall, hybrid + copilot.gpt-6-luna, 40k window): one question turn produced 24 compactions and 86 session_history calls.

Root causes: fixed overhead (~14k system prompt + tools) close to the threshold (18.7k) so each compaction left the context as large and shouldCompact fired again every step; session_history full reads had no total cap; TrackUsage stored CompletionTokens = output + cacheRead (looked like a constant ~13-14k); automatic compactions emitted no Summarize event.

Fixes: internal/llm/agent/compaction_guard.go per-run guard (needs >=4 new messages and growth since last boundary; if a compaction cannot get below threshold-10% it is disabled for the run and ensureHistoryFitsBeforeSend front-trims instead); session_history output capped at min(12000 chars, 25% of remaining budget, floor 1500) with truncation note; PromptTokens = last request input incl. cache, CompletionTokens = generated only, after compaction Prompt = estimated summary size and Completion = 0 (`compactionTrigger()`); `emitAutoSummarizeDone` on all automatic paths (TUI shows info toast only).

Verified: full go test, -race agent, eval cell rerun 24 -> 3 compactions, 86 -> 25 history calls, 279 s -> 75 s, 10/10. Open: run-end background compaction does not consult the per-run guard (at most one ineffective compaction per run).
