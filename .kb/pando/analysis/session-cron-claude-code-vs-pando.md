---
created_at: 2026-12-11T21:32:27.236990423Z
updated_at: 2026-12-11T21:32:27.236990423Z
tags:
    - pando
    - analysis
    - cron
    - session
    - harness
---
# Session-scoped cron: Claude Code vs Pando (2026-12-11)

## Claude Code (v2.1.88 source, /www/MCP/Pando/claude-code-cli/...)
- Tools CronCreate `{cron (5-field, local tz), prompt, recurring=true, durable=false}`, CronDelete `{id}`, CronList. Max 50 jobs, 8-hex ids, cron must match a date within a year. Deferred tools.
- Scheduler in-process 1 s tick; skips entirely while the session is busy (fires when idle, no catch-up: recurring reschedules from now). One-shot deleted after firing. Recurring auto-expire after 7 days (one final fire). Deterministic jitter from id: recurring up to 10% of period late (max 15 min); one-shot on :00/:30 up to 90 s early; prompt tells model to avoid :00/:30.
- Fire = prompt enqueued into the same session queue (priority later, isMeta), arrives as a plain user turn; UI shows dim "Running scheduled task (time)".
- Session jobs in memory (die with process); durable jobs in .claude/scheduled_tasks.json with per-project lock; missed durable one-shots surfaced at startup asking the user.
- /loop skill: `[interval] <prompt>` -> cron, CronCreate recurring, then run the prompt once immediately. Newer releases add ScheduleWakeup (dynamic self-pacing, delay clamp 60-3600 s).
- Gates: build flag + env CLAUDE_CODE_DISABLE_CRON + remote switch.

## Pando before
- `[CronJobs]` in .pando.toml, robfig/cron, each fire spawns a Mesnada subagent task (tag cronjob:<name>); CLI install into OS crontab / Windows tasks; REST + TUI + native panels. No model-callable tool; nothing targets a live session.
- Live-session injection exists: `agent.Service.ResumeRun` (idle, system-initiated run) and `Steer`/`InjectConclusion` (busy, drained at step boundaries); delegation supervisor pattern (resume, fallback inject). `<system-update>` channel; user text neutralises harness tags.

## Decision (implemented as session cron)
Session-only in-process crons per session (durable stays the existing CronJobs feature): tools cron_create / cron_delete / cron_list + schedule_wakeup (one-shot delay 60-3600 s); fires only when the session is idle (due jobs wait, no catch-up); framed as a harness notice so the model knows it is a scheduled fire, not the user; 7-day expiry; jitter; limits; cleanup on session delete; `/loop` command; config gate; UI notices and active-cron list.
