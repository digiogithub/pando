# Voice profile

The `voice` profile is an optional setting of one chat request. It shortens the time to
the first token for clients that speak the answer, such as a voice companion. Requests
without it behave as before.

```http
POST /api/v1/chat/stream
{"sessionId": "...", "prompt": "what changed today?", "profile": "voice"}
```

`POST /api/v1/chat` accepts the same field. An unknown profile is answered with `400`.

## What a voice run skips

| Step | Voice run |
| --- | --- |
| Context enrichment and its relevance filter | Skipped |
| Automatic persona selection | Skipped; no persona is added |
| Auto model routing | Skipped |
| First-message tool trimmer | Skipped |
| `<memories>` block | Not searched. A block the session already built is reused, so the prompt prefix stays stable |
| Snapshot baseline | Recorded in the background; the first tool call waits for it, so the changed-files history stays correct |

The system prompt, project context files, skills and tools are kept: a voice run can act on
the project. Context compaction still runs when the history does not fit the model.

## Model

A voice run is answered by, in this order:

1. `model` in the request. As in any chat request, it also becomes the session's model.
   `auto` and unknown names do not count.
2. `voice.model` in the configuration, by default `copilot.claude-haiku-5.5`. It applies to
   that run only and does not change the session's model.
3. The session's model, when the voice model is unknown, its provider is not configured, the
   history does not fit it, or model selection is locked.

```toml
[Voice]
Model = "copilot.claude-haiku-5.5"
```

or `"voice": {"model": "..."}` in JSON.

## Permissions from a voice client

A client that cannot show a dialog for every tool call can turn on the session's
auto-approve and keep dangerous commands out of it:

```http
POST /api/v1/sessions/{id}/auto-approve
{"enabled": true, "explicitApproval": true}
```

`GET` on the same path and the `POST` response return both states:
`{"sessionId": "...", "enabled": true, "explicitApproval": true}`.

- `explicitApproval` is optional; leaving it out keeps the current value, also when
  `enabled` changes. A server that does not support it answers without the field: treat that
  as unsupported and turn auto-approve off again.
- With it on, host `bash` commands that match the dangerous patterns (built in, plus
  `goal.dangerousPatterns`) raise a permission request although auto-approve is on. Requests
  flagged `never_auto_approve` always do.
- Both states are kept in memory and are lost when Pando restarts.
- Requests arrive as `permission_request` in the chat stream and in
  `GET /api/v1/sessions/{id}/pending`, with the same fields. Answer them with
  `POST /api/v1/permissions/respond`. Use `allow`, not `allow_session`: a session grant for
  `bash` also covers later dangerous commands.
- It also makes `mesnada_spawn_agent` (new tasks and relaunches) and `mesnada_swarm` raise a
  permission request, action `launch`, one per call. In other sessions they start without one.
  Once started, a sub-agent on a CLI engine runs with its own prompts disabled: the launch is
  the only point where the client can refuse.

## Limits

- The profile covers the run it was sent with. It does not apply to slash commands, to a
  prompt that steers a run already in progress, to sub-agents, or to a run Pando resumes
  after a delegated task.
- The model's own latency, the size of the system prompt and the configured reasoning effort
  still count towards the first token.
