---
created_at: 2026-12-23T19:58:58.575979119Z
updated_at: 2026-12-23T19:58:58.575979119Z
tags:
    - change
    - prompt-caching
---
# Session-stable system prompt (2026-12-23)

Implements review findings 03 P0-1 and 04 P0-2 / P1-8 (prompt caching).

## What changed
- `internal/llm/agent/system_prompt_freeze.go` (new): per-session frozen system prompt keyed by sha256 of (agent, provider, model API id, tool names, session SystemPrompt override, persona content, policy instructions, non-interactive flag). Same key returns the same bytes for the session's lifetime, even if date, git branch or AGENTS.md change. Persona and session policies (superpowers/learning/caveman/ponytail) are captured once at the session's first provider build (`sessionStartPromptInputs`). The capture is redone only when the AG-UI Prompt or SystemPrompt override changes. In-memory only, bounded to 512 sessions; voice runs and session-less builds are never frozen. `invalidateSessionSystemPrompt` runs after compaction (with the memory block) and on session deletion (`ForgetSessionPersona`).
- Auto-activated skills no longer enter the system prompt. `autoSkillNotices` delivers them once as `Auto-activated skill: <name>` + body inside the turn-start `<system-update>`. Delivery is tracked by scanning the post-summary history, so it survives restarts and the skill is sent again after compaction.
- `prepareProvider` no longer activates skills. Its fast path uses the captured persona and policies.
- `buildSystemMessage` wraps `buildSystemMessageUncached`. Section order: base, non-interactive, persona, then `<memories>` last. Memories were previously prepended.
- `system_updates.go`: a persona switch notice now includes the new persona's instructions, because the prompt keeps the start persona.
- `nonInteractiveInstructions` rewritten without all-caps wording; same semantics.

## Verification
- New tests: `system_prompt_freeze_test.go`.
- Updated test: `TestSystemPromptIsByteStableAcrossTurns` now expects the memory block as a suffix. The memory test helper also resets frozen prompts.
- `go test ./internal/llm/agent/ -count=1` ok; `go vet` ok; `go build ./...` ok.

## Risks
- After a restart the prompt is rebuilt once (one cache miss).
- A mode toggled mid-run, then compacted mid-run, is missing until the next turn rebuilds the prompt.
- New skills installed mid-session are not listed until a rebuild.
