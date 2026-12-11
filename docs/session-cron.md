# Session cron

Session cron lets the agent, or you, schedule a prompt to run again later inside the
current chat session. It is in-process and session-scoped: jobs live in memory, belong to
one session and disappear when Pando exits or the session is deleted. For jobs that must
survive restarts use the durable `[CronJobs]` feature instead (see the CronJobs section of
the configuration guide).

## What you get

| Piece | What it does |
| --- | --- |
| `cron_create {cron, prompt, recurring=true}` | Model tool. Schedules a prompt with a 5-field cron expression in the local time zone. |
| `cron_delete {id}` / `cron_list {}` | Model tools. Cancel or list the calling session's jobs. |
| `schedule_wakeup {delay_seconds, prompt, reason}` | Model tool. One-shot wakeup in 60 to 3600 seconds. |
| `/loop [interval] <prompt>` | Slash command. Recurring job (interval like `30s`, `5m`, `2h`, `1d`; default `10m`) and runs the prompt once right away. Only periods that repeat exactly are used (minutes dividing 60, hours dividing 24, one day): other intervals are rounded to the nearest one and the adjusted interval is reported. Use `cron_create` for anything else. |
| `/loop list`, `/loop stop [id]`, `/crons [cancel <id>]` | List or cancel jobs. |
| `GET /api/v1/sessions/{id}/crons`, `DELETE /api/v1/sessions/{id}/crons/{cronId}` | REST API behind the WebUI list. |

The WebUI chat info sidebar and the TUI sidebar show a "Scheduled" section while the session
has jobs.

## How firing works

- Jobs fire **only while the session is idle**. A job that is due while the session is busy
  waits, then fires once when the session goes idle. Missed runs are never replayed, and a
  recurring job's next run is computed from the moment it fired.
- If several jobs of a session are due together they fire one per idle period, oldest first.
- A fire starts a normal agent turn whose first message is a harness notice
  (`<system-update>Scheduled task <id> (<schedule>) fired (created <time> in this session). ...
  Task text as written when it was scheduled: <prompt></system-update>`). The notice states
  that the task text was written by the model or the user when scheduling, not by the harness.
  The model therefore knows the scheduler, not you, started the turn. It is rendered as a
  muted notice in the WebUI, TUI and native desktop. Text typed by a user can never forge it.
  A scheduled turn does not count against the delegation resurrection budget.
- Deliveries run asynchronously, one per session at a time, so a slow start never delays other
  sessions. A fire never interrupts a run, a run still unwinding, or the background compaction
  that follows a run: the job simply waits. If the run cannot be started, a one-shot is retried
  on later idle ticks (3 attempts, then dropped and logged) and a recurring job waits for its
  next period.
- Jitter keeps many sessions from firing on the same second: recurring jobs run up to 10%
  of their period late (at most 15 minutes), one-shots landing on `:00` or `:30` run up to
  90 seconds early. The jitter is deterministic per job id.

## Limits

- 5 fields only (`minute hour day-of-month month day-of-week`); the expression must match a
  time within the next year; the finest granularity is one minute.
- At most 20 jobs per session and 100 per process.
- Recurring jobs expire 7 days after creation. A job that was due inside that window fires one
  last time; one whose next fire lies past the expiry is simply deleted. One-shots are deleted
  after firing. A job needs an existing session (an unknown session id is rejected).
- Self-scheduling chains are bounded. A job created while a scheduled job's turn is running
  inherits its chain: depth is parent + 1 and creation is rejected beyond depth 50, and it can
  never outlive 7 days counted from the root job created in a user turn (a refresh cannot
  extend it; one-shots past that point are refused). Jobs created in a user turn are unaffected.

## Permissions

`cron_create` and `schedule_wakeup` ask for permission through the normal permission service
like other side-effecting tools, so per-session auto-approve and global auto-approve (yolo)
apply. A denied request creates nothing. `cron_delete` and `cron_list` need no approval.
- Jobs are never persisted.

## Switching it off

```toml
[SessionCron]
Enabled = false
```

or `"sessionCron": {"enabled": false}` in JSON, or the environment variable
`PANDO_DISABLE_SESSION_CRON=1`. When disabled the tools are not registered and `/loop` reports
that the feature is off. The default is enabled.
