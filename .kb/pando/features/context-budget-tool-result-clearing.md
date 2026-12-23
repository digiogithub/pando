---
created_at: 2026-12-23T20:22:27.32541955Z
updated_at: 2026-12-23T20:22:27.32541955Z
tags:
    - pando
    - feature
    - compaction
    - context
---
# Working-context budget + client-side tool-result clearing (2026-12-23)

Builds on [[pando/features/context-strategy-session-history-recall.md]] and [[pando/fixes/compaction-thrash-token-counters.md]]. Source: review /tmp/pando-review/05-long-session-context.md (F1 P0, F6 P1). Uncommitted local change.

## What
- `contextBudgetTokens` (global + `agents.<n>.contextBudgetTokens`, `*int64`, default 200000, 0 = no cap). Trigger = `min(autoCompactThreshold x (window - reserve), budget)` via `workingContextLimit` in `compactionTrigger`. Run-end compaction uses `budget x runEnd / autoThreshold`. Recall tail uses `workingWindowTokens()` = min(window, budget/threshold) so a 1M model does not keep a 150k tail under a 200k trigger (thrash).
- `toolResultClearing` (global + per agent, `*bool`, default true). `internal/llm/agent/context_budget.go`: in `streamAndHandleEvents` the outgoing history (copy) gets old tool results replaced by `[tool result cleared to save context — <tool> <args>; recover with session_history(message_id="…", full=true) or cache_read(cache_id="…")]`. Stored messages untouched.
- Batching: fires when estimate (chars/4 incl. tool results, images 1500) + learned overhead (last real PromptTokens - last sent estimate) >= 60% of trigger, clears oldest eligible until 40%. Hysteresis: next batch needs size >= max(trigger, lastPost + 20%). Cleared ids per session (`toolClearStates`), so bytes stay identical between batches. `resetToolClearProgress` after compaction (keeps ids).
- Never cleared: last 8 results, results of the latest (unanswered) step, < 2 KB, state tools (todo/memory/plan list). Decision: "current turn" = current step, not current user turn (otherwise long autonomous runs could never clear).
- Anthropic `clear_tool_uses` stays off; comment says client-side supersedes it.
- Settings: TUI General (Context Budget, Clear Old Tool Results), API `context_budget_tokens` / `tool_result_clearing`, schema, docs/configuration.md. Web UI/native not done.

## Files
config/config.go (fields, Resolve*, Update*, UpdateAgent preserve), config/agui_profiles_test.go, harness_knobs_test.go, llm/agent/context_budget.go(+_test), agent.go, compaction_bg.go, provider/anthropic_request.go (comment), api/handlers_settings.go, tui/page/settings.go, cmd/schema/main.go, pando-schema.json, docs/configuration.md.

## Verified
`go test ./internal/llm/agent/ ./internal/config/... ./internal/llm/provider/ ./internal/api/ ./internal/tui/page/` ok, `-race` agent ok, vet clean, `go build ./...` ok.
