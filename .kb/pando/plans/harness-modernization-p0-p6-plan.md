---
created_at: 2026-12-11T19:23:58.654268134Z
updated_at: 2026-12-11T19:23:58.654268134Z
tags:
    - pando
    - plan
    - prompts
    - harness
---
# Plan: harness modernization P0-P6 (2026-12-11)

Source analysis: [[pando/analysis/harness-prompts-opencode-vscode-2026-12.md]]. User approved implementing all phases on 2026-12-11, development driven by Sonnet subagents; coordinator verifies. Local jj changes only, no push.

## Workstreams (file ownership, run in parallel)
- WS-A prompt (internal/llm/prompt/**, templates, buildSystemMessage in internal/llm/agent/agent.go): P0a pass model to BuildPrompt; table-driven family classification (claude-5 / opus-5.x / fable, gpt-6.x); copilot falls back to underlying-provider family templates; wire-prompt snapshot tests per family. P1 prompt diet: remove boosters, step scripts, verification rituals, mandatory delegation; goal+criteria style; Claude-5 template; GPT template ported from opencode gpt-6.2 sections; dead templates resolved.
- WS-B anthropic provider (internal/llm/provider/anthropic*.go, models catalog capability fields, internal/message if needed): P0b adaptive thinking table-driven + output_config.effort; P3 thinking replay with signatures; context_management clear_tool_uses body; optional 1h cache TTL; cache breakpoint covering tool-result tail.
- WS-C openai provider (internal/llm/provider/openai*.go): P5a Responses API path for OpenAI (reasoning effort, summary auto, include encrypted_content, verbosity low default for gpt-5/6), Chat Completions fallback.
- WS-D agent loop (internal/llm/agent/* except buildSystemMessage and tools.go): P2 `<system-update>` reminder channel (cache-safe deltas, placed after summary; todo/goal/mode/AGENTS.md changes; agent switch notice); P3 compaction at run end; compaction summary lists running subagents/background jobs; P4 soft step cap with cache-safe final step, doom-loop detector, single final completion check (opt-in).
- WS-E tools (internal/llm/tools/**, internal/llm/agent/tools.go): P5b per-model edit tool exposure (apply_patch alias for GPT families, edit for Claude); schema-guided tool-input repair.
- P6 measurement (coordinator, after merge): prompt/harness audit per Anthropic guidance; evaluator/benchmark before-after where available.
