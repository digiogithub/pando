---
created_at: 2026-12-12T07:27:51.110328761Z
updated_at: 2026-12-13T00:41:31.148409973Z
tags:
    - feature
    - api
    - latency
    - voice
importance: 0.5
---
# Voice chat profile (`"profile": "voice"`)

Date: 2026-12-12. Requested by Pando Pal (voice companion) through Pips, approved by José (agentd #3654). Released in v1.11.0 on 2026-12-12 (commit d21dfb87). User docs: docs/voice-profile.md. Related: [[pando/features/context-strategy-session-history-recall.md]].

## Why
Before the provider call a chat turn runs several blocking steps (snapshot baseline, persona auto-select, context enrichment, Auto router, memory search). Pal measured 3.2-6.2 s to first token in auto mode and 2.6 s with an explicit Haiku. Target: below 1.5 s.

## What
- `ChatRequest.Profile` in `internal/api/handlers_chat.go` (`/api/v1/chat` and `/api/v1/chat/stream`). Empty = unchanged, `voice`, anything else = 400. `withRequestProfile` picks the model.
- `internal/llm/agent/voice_profile.go`: `WithVoiceProfile(ctx, sessionID, model)`. The flag is bound to the session id so sub-agents, which inherit the context, do not become voice runs.
- Skipped: enricher + relevance filter, persona auto-select, Auto router, first-message tool trimmer, `<memories>` search (an already frozen block is reused; nothing is frozen by a voice run).
- Snapshot baseline runs in the background and the first tool call waits for it; the turn delta is recorded after it. Dropping it would have made the delta become the baseline and hidden the turn's edits.
- Config `voice.model` (`config.VoiceModel()`, default `copilot.claude-haiku-5.5`), applied as a turn-scoped override and restored afterwards. A concrete accepted `model` in the request wins. Falls back to the session model when the voice model is unknown, its provider is not configured, the history does not fit or model selection is locked.

## Decision: not clean mode
Clean mode drops the system prompt and does not skip the enricher or the snapshot. (An earlier version of this document said it also dropped the tools; it never did.) The ACP clean mode bug found during this work is fixed: [[pando/fixes/acp-clean-mode-no-effect.md]].

## Limits
Does not apply to slash commands, steering of a running turn, sub-agents or resumed runs.

## Verification
- `internal/llm/agent/voice_profile_test.go`, `internal/api/handlers_chat_profile_test.go`; full `go test ./...`, `go vet ./internal/...`, `-race` on agent, api and config.
- Live, isolated HOME, Copilot Haiku, 6 turns per cell, median time to first token: voice 0.78 s (new session) and 0.84 s (same session); explicit Haiku without the profile 0.92 s and 0.79 s. That setup has no enricher, persona auto-select, router or memories, so it shows the floor.
- Reported by Pal with the real configuration (new session / same session): auto 2.88 / 1.51 s, explicit Haiku 2.58 / 0.94 s, voice 0.79 / 0.80 s. First spoken phrase end to end 1.07-1.32 s, was 6.3 s.
