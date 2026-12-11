---
created_at: 2026-12-11T21:54:48.559477239Z
updated_at: 2026-12-11T21:54:48.559477239Z
tags:
    - pando
    - feature
    - cron
    - session
    - settings
    - context
---
# Session cron + contextStrategy settings (2026-12-11)

Analysis: [[pando/analysis/session-cron-claude-code-vs-pando.md]]. Context strategy: [[pando/features/context-strategy-session-history-recall.md]]. User docs: docs/session-cron.md.

## Context strategy in General settings
`config.UpdateContextStrategy` (validates, persists, updates in-memory). `GET/PUT /api/v1/settings` field `context_strategy` (400 on unknown). Web GeneralSettings.tsx select, nativeui settings specs.go select, TUI settings General select. i18n in 7 locales (web-ui and nativeui locale files must stay identical; sync test). Test internal/api/handlers_settings_context_strategy_test.go.

## Session cron (in-process, session-only)
- `internal/sessioncron`: Service (1 s ticker, injectable clock, per-session async dispatch with in-flight guard), 5-field cron local tz via robfig, max 20/session 100 total, recurring expire 7 days (dropped at expiry), one-shot delete after fire, retries on start failure (3), deterministic jitter, chain depth (jobs created inside scheduled runs inherit depth+1 and root expiry; max 50), session existence check, `/loop` parsing (`IntervalToCron` exact periods only: minute divisors of 60, hour divisors of 24, 1 day; else adjusted and reported).
- Delivery: `agent.ScheduledRunner.RunScheduled` system-initiated run, not a resurrection; `AgentEventTypeScheduledFire` after start; fires only when `IsSessionOccupied` false (run, unwinding run, background compaction, summarize); scheduled runs never pre-empt background compaction. Input = `FormatScheduledNotice` <system-update> stating task text was written by model/user; harness flag consumed only for the first message (steering/tools/subagents neutralised).
- App: internal/app/session_cron.go (ResumeHandlers.Offer so WebUI/ACP stream live; TUI fallback), cleanup on session delete and Shutdown.
- Tools: cron_create, cron_delete, cron_list, schedule_wakeup (60-3600 s); create/wakeup ask permission. Gate `sessionCron.enabled` (default true) + `PANDO_DISABLE_SESSION_CRON=1`. Not given to task subagents.
- `/loop [interval] <prompt>`, `/loop list|stop [id]`, `/crons` in web and TUI (not ACP).
- API `GET /api/v1/sessions/{id}/crons`, `DELETE .../crons/{cronId}`; web ChatInfoSidebar "Scheduled" (sessionCronStore, stale-response guard), TUI sidebar section, native renders notices only.

## Verification
go build/vet, full `go test ./...`, `-race` on sessioncron/agent/app, web typecheck + vitest 190/190. Independent review: 1 critical (harness flag leak to steering/subagents) + 7 risks, all fixed with regression tests.
