---
created_at: 2026-12-29T10:39:56.884840432Z
updated_at: 2026-12-29T10:39:56.884840432Z
tags:
    - mesnada
    - delegation
    - e2
    - d2
---
# Delegation: D2 memory_ref resolver + E2 effective model/persona (2026-12-29)

Closes the remaining items of [[pando/plans/delegation_future_improvements.md]] (E2 and the D2 follow-up of [[pando/changes/delegation_d2_format_artifact_resolution.md]]). Implemented by a subagent, reviewed by the main agent.

## D2 follow-up
memory_refs in parent-facing conclusions render `ref (title)`, `ref (found)`, `ref (missing)` or `ref (unresolved)`. `conclusion.NewMemoryRefResolver` over `conclusion.MemoryLookup` (internal/mesnada/conclusion/resolve.go); `app.makeMemoryLookup` (internal/app/app.go) tries memory key then KB document path, 2 s timeout, nil-safe; orchestrator `Config.MemoryLookup` + nil-safe `Orchestrator.MemoryLookup()`; wired in mesnada_await immediate response and supervisor live injection / resurrection; TODO(D2-followup) removed. Bounded: 20 lookups, title = first non-empty line of first 20, `#` stripped, 80 chars; fail-soft.

## E2
`models.Task.EffectiveModel` / `EffectivePersona` (pkg/mesnada/models/task.go, JSON `effective_model`/`effective_persona`, no migration; `DisplayModel()`/`DisplayPersona()` fall back to requested). Sources: cold spawn records requested values (not for ACP agent engines whose Model is the agent name), pando-cli spawner the resolved `-m` model; warm ACP child from session/new `Models.CurrentModelId` and `_meta.currentPersonaId` (internal/project/delegation.go); web child / external IPC peers via new optional `model`/`persona` in `protocol.DelegationRunResult`/`DelegationStatusResult` (internal/ipc/protocol/rpc.go, bridge/delegation_runner.go, project/delegate_external.go) carried through DelegateResult -> WarmRunResult -> tryStartWarm and restart recovery; cleared on Relaunch. API `TaskResponse.effective_model/effective_persona`; WebUI TaskRow/TaskDetail via `web-ui/src/utils/taskRuntime.ts` (shows requested when different); TUI orchestrator table/detail via DisplayModel/runtimeLabel.

Limit: a persona auto-selected per prompt inside a child is not reported (not stored on the session).

## Verification
go build ./..., go vet on touched packages, go test ./internal/mesnada/... ./internal/app/... ./internal/llm/tools/... ./internal/api/... ./internal/project/... ./internal/ipc/... ./internal/tui/page/... ./pkg/mesnada/... pass; web-ui typecheck, lint (0 errors), test 209/209. New tests: conclusion/memory_resolve_test.go, app/memory_lookup_test.go, tools/mesnada_await_memory_test.go, orchestrator/effective_runtime_test.go, bridge/delegation_runtime_internal_test.go, project/delegation_runtime_internal_test.go, api handlers_orchestrator_test.go addition, tui/page/orchestrator_runtime_test.go, models/task_display_test.go, web-ui utils/taskRuntime.test.ts. No live end-to-end delegation run.
