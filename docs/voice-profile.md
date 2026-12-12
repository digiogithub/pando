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

## Limits

- The profile covers the run it was sent with. It does not apply to slash commands, to a
  prompt that steers a run already in progress, to sub-agents, or to a run Pando resumes
  after a delegated task.
- The model's own latency, the size of the system prompt and the configured reasoning effort
  still count towards the first token.
