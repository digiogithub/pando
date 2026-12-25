---
created_at: 2026-12-25T08:20:18.148138484Z
updated_at: 2026-12-25T08:20:18.148138484Z
tags:
    - change
---
# Skip context enricher on notice-driven turns; re-inject nested AGENTS.md after tool-result clearing

Date: 2026-12-25. Base: main b4fe081b. Uncommitted (worktree delta).

## 1. Context enricher skipped for harness-notice turns
Turns started by a harness notice (session cron `RunScheduled`, agentd mail `RunNotice`, both via `runHarnessNotice` in internal/llm/agent/scheduled_run.go) carry the existing context flag `withHarnessNoticeRun`. `processGeneration` (agent.go) already reads it into `harnessNotice`; the enricher guard now adds `&& !harnessNotice`, so no "Context enrichment agent gathering project context..." model call for these turns. Normal user prompts unchanged. No string matching.
Test: internal/llm/agent/enricher_notice_test.go `TestContextEnricherSkippedForHarnessNoticeRuns` (fails without the fix).

## 2. Nested instruction note re-injected after its result is cleared
Problem: [[nested_context]] injects a nested AGENTS.md/PANDO.md/CLAUDE.md note into a tool result once per session (tracked in memory + table session_nested_context_files). Client-side tool-result clearing (context_budget.go) can replace that result with a placeholder; the tracker still said "injected", so the file never came back.
Fix:
- `nestedContextTracker` gains `owners` (session -> abs path -> tool call id of the latest carrier, memory only); `claim` takes the call id.
- `forgetCleared(sessionID, callID, content, workDir)`: forgets files whose latest carrier is callID (memory + DB row). If the call is unknown (process restarted), parses the note text (`prompt.ParseNestedContextNotePaths`, header const `prompt.NestedContextNoteHeader`) and forgets only parsed files with no known carrier, so a file re-injected by a later visible result is never duplicated.
- `toolClearParams.onClear` callback: `toolClearState.apply` reports each newly cleared result after releasing its lock; `prepareRequestHistory` wires it to `forgetClearedNestedContext`.
- DB: `Queries.DeleteSessionNestedContextFile` (single row), added to `NestedContextStore`.
Files: internal/llm/agent/{agent.go,context_budget.go,nested_context.go}, internal/llm/prompt/nested_context.go, internal/db/nested_context_files.go, tests in nested_context_test.go (agent+prompt), internal/db/frozen_prompts_test.go.

## Verification
go build ./...; go vet agent/prompt/db; go test ./internal/llm/... ./internal/app/... ./internal/db/... all pass.

## Risks
- Owner map is memory-only; after restart the note-text fallback is used (a file line inside an AGENTS.md mimicking the note format could cause one extra re-injection; harmless).
- After restart, toolClearState is empty, so previously cleared results reappear in full while their files were forgotten: at most one duplicate note.
