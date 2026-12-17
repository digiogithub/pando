---
created_at: 2026-12-17T08:46:44.72522444Z
updated_at: 2026-12-17T08:49:46.496782845Z
tags:
    - feature
    - api
    - permissions
    - voice
    - bash
    - mesnada
    - pando
importance: 0.5
---
# Explicit approval per session over the API (2026-12-17)

Requested by pando-pal for its agent mode (agentd #4414); scope confirmed by José (agentd #4425 for the API part, #4426 for sub-agents). Related: [[resumed-run-live-updates-webui-acp-2026-10-01]].

## Problem
Session auto-approve also granted dangerous bash commands unless the session was marked explicit-approval, which only the TUI goal mode could do. Sub-agent launches raised no permission request at all, and the CLI engines run with their own prompts disabled.

## Changes
- `internal/api/handlers_permissions.go`: `POST /api/v1/sessions/{id}/auto-approve` accepts optional `explicitApproval` (omitted = unchanged); GET and POST return `{sessionId, enabled, explicitApproval}`. Auto-approve goes off before, and on after, the flag changes, so there is no unprotected window.
- `internal/permission/permission.go`: new `Service.IsExplicitApprovalSession`.
- `internal/api/handlers_chat.go`, `handlers_questions.go`: `permissionRequestPayload` is shared by the SSE event and `/pending`, which lacked `require_explicit_approval`, `never_auto_approve`, `justification` and `grant_key`.
- `internal/llm/tools/bash.go`: the execute prompt uses `RequestWithContext`, so cancelling the run releases it. In explicit-approval sessions a dangerous command behind a read-only prefix (`echo x; sudo y`) now prompts; other sessions are unchanged.
- `internal/llm/tools/mesnada.go`: `approveSubagentLaunch` makes `mesnada_spawn_agent` (new task and relaunch) and `mesnada_swarm` raise one `launch` request per call in explicit-approval sessions, TUI goals included. Other sessions launch without a prompt. `NewMesnadaSpawnTool` and `NewMesnadaSwarmTool` take the permission service.
- `docs/voice-profile.md`: section "Permissions from a voice client".

## Known gaps (not changed)
- The read-only command list matches by prefix: `echo x; <anything>` raises no prompt unless it matches a dangerous pattern in an explicit-approval session. `go run`, `env` and `kill` are also on the list.
- Once launched, a sub-agent on a CLI engine is unrestricted: the dangerous-command floor does not reach it.
- `allow_session` on a bash prompt also covers later dangerous commands.
- Both states are in memory only.

## Verification
`go build ./...`, `go vet` on touched packages, and `go test -race -count=1` on the touched packages plus `internal/agui`, `internal/app`, `internal/tui/page` and `cmd`. New tests: `handlers_permissions_test.go`, `bash_permission_context_test.go`, `mesnada_approval_test.go`. Not tested against a live Pal.
