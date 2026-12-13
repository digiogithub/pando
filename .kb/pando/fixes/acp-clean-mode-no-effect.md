---
created_at: 2026-12-13T00:41:12.046022739Z
updated_at: 2026-12-13T00:41:12.046022739Z
tags:
    - fix
    - acp
    - clean-mode
    - provider
---
# Fix: ACP clean mode had no effect (2026-12-13, v1.11.1)

## Problem
ACP mode "Clean" ("No additional instructions only your prompt") sent the full system prompt. `internal/mesnada/acp/prompt_handler.go` and `internal/llm/agent/agent.go` each declared a private `cleanModeContextKey` type, so the agent never saw the flag. Present since the mode was added (commit 9c7772ea9, 2026-05-30).

## Change
- `internal/mesnada/acp/prompt_handler.go`: `WithCleanMode(ctx, sessionID)` and `IsCleanMode(ctx, sessionID)` are the only way to set and read the flag. It is bound to the session, so sub-agents that inherit the context keep their own instructions.
- `internal/llm/agent`: every clean check uses `acp.IsCleanMode`. `toolsForRun` adds `list_mcp_catalog` in clean runs (before, the tool was defined but never advertised nor dispatched). The context trimmer and the "Selected persona" status are skipped.
- `internal/llm/provider` (anthropic, anthropic beta, openai, copilot chat and responses, gemini): an empty system prompt is left out of the request instead of being sent as an empty block.

## Behaviour in clean mode
- No system prompt, project rules, persona, skills, session policies or memories. No Auto model routing.
- Decision: the session's tools stay available. The mode promises no extra instructions, and the tool list was never reduced.
- Unchanged: the context enricher still runs (unfiltered), as PANDO-SP-0008 states.

## Verification
- Real ACP over stdio against a local fake model, agent / clean / agent in one session. v1.11.0: clean sent 3298 system characters. Fixed: clean sent no system message and 37 tools; back in agent mode the prompt returned (3296 characters, 36 tools).
- `go vet`, full `go test ./...`, `-race` on agent, provider and acp.
- Not tested against the live Anthropic, Copilot or Gemini APIs; their request payloads are covered by `empty_system_test.go`.

Related: [[pando/features/voice-chat-profile.md]]
