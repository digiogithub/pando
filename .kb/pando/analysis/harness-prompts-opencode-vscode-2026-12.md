---
created_at: 2026-12-11T17:25:06.853857208Z
updated_at: 2026-12-11T17:25:06.853857208Z
tags:
    - pando
    - analysis
    - prompts
    - harness
    - anthropic
    - openai
    - opencode
    - vscode
---
# Prompt/harness delta: OpenCode + VSCode Copilot (2026-11/10 -> 2026-12-11) and Pando proposal

Date: 2026-12-11. Trigger: InfoQ "anthropic-agent-harnesses" (2026-12-10) summarising claude.dev "Unhobbling agent harnesses" (Lance Martin, 2026-12-08) and anthropic.com/engineering/harness-design-long-running-apps.

Baselines: opencode a21895aee6 (2026-11-19) -> 6eefd4e929; vscode d7658021df8 (2026-10-29) -> 4d32d33a537. Both re-indexed with code tools (project ids `opencode`, `vscode_copilot_extension`).

## Article (Anthropic) key points
- Structure that patched old model weaknesses is now an anti-pattern: verification rituals (+23% cost, no accuracy), per-call reviewer (+89%), reasoning scaffolds/think tools (obsolete with interleaved thinking; Opus 5.5 may decline "write out reasoning"), fixed step-by-step process (Claude Code removed >80% of system prompt for Opus 5/Fable 5 with no eval loss), narrow tools, mandatory delegation (+55%), undersized token budgets with countdowns, booster words IMPORTANT/MUST/CRITICAL (+11%; use `effort` instead).
- Prefer: goal + reasons + completion criteria; one final completion check; general tools; real limits shown; elapsed-time signals; a "report problem" tool for unattended runs.
- Audits: `/claude-api prompt-audit`, `/claude-api harness-audit` (anthropics/skills). Run evals before/after.
- Long-running: Opus 4.5+ no "context anxiety" -> single session + compaction; separate skeptical evaluator > self-critique; remove harness components one at a time and measure.

## OpenCode (packages/core; packages/opencode deleted 2026-07-20)
- Prompts selected by plugins `core/src/plugin/optimize.ts` (substring on model id; override or append). GPT: gpt.txt / gpt-astra.txt / new gpt-6.2.txt (Codex-derived: persist to completion, Getting Work Done, Coding Style a-g, no unrequested tests/artifacts, no "X, not Y"). Anthropic: base `runner/prompt/system.txt` (16 lines) + 2-line comment-density rule. Kimi prompt removed.
- Base prompt uses tool-conditional placeholder `${OPENCODE_TOOL_GUIDANCE}`.
- Reminder channel renamed `<system-update>`; `<background-result>` channel for subagents/jobs; instruction epochs (AGENTS.md changes as deltas, never system rewrite); cwd AGENTS.md + `cd` tool; agent-switch leave/enter instructions; goal reminder inserted after summary (cache-safe).
- Max steps: one-line assistant prefill, tools kept defined (cache), calls refused at execution.
- Recovery: output-limit continuation cap 3; media-limit recovery; overflow -> forced compaction; invalid signature -> retry.
- Compaction checkpoint lists running subagents + background jobs with ids.
- Tool-input repair (schema coercion, foreign aliases Bash->shell). Cancel tool; steer vs queue inbox; subagents share cache affinity.
- Codemode (execute JS calling tools.*, diff-only catalog updates).
- Providers: Anthropic thinking signature replay exact; native mid-conversation system messages + effort updates (Opus 5+); adaptive thinking table-driven; cache policy (last tool, first/last system, tail). OpenAI Responses: encrypted reasoning, summary auto, `configuration_update` for effort, native context_management compaction, async tools, WebSocket pool, textVerbosity low for gpt-5/6.
- No doom-loop detection.

## VSCode Copilot
- Extension prompts (anthropic/openai) unchanged; only dead-code removal (gpt55BasePrompt unused, copilotCLIPrompt removed with legacy CLI provider).
- Work moved to Agent Host (`src/vs/platform/agentHost/node/copilot/`, `@microsoft/copilot-sdk`): GPT progress-updates block (experiment); universal tool instructions (large output -> temp file + grep + bounded view; suggestConnector); adaptive prompt cache TTL 5m/1h + keepalive for Claude; compaction at run end while cache warm; model router YAML (decision model, stickiness, context-fit, guidance sent as turn note not system prompt); tool search per request not per model (subagent inheritance bug); everything deferred by default + snapshot tests of eager set and wire prompt; edit fuzzy-match fixes; devcontainer.json edits always confirm; dangling symlink escape checks.

## Pando current gaps (verified)
- BUG: `buildSystemMessage` (internal/llm/agent/agent.go:3307) never passes `prompt.WithModel`, so ModelFamily is always empty -> claude-4 / gpt-5 / o-series family templates never used in production. Anthropic gets 3-line provider section.
- `ClassifyModelFamily` (internal/llm/prompt/model_family.go) knows only claude-3/4; Claude 5 / Fable fall to claude-3. Adaptive thinking hardcoded to 4.6 list. No `output_config.effort`.
- No main-loop step cap, no doom-loop detection, no mid-conversation reminder channel, todo not surfaced back, no tool-result clearing (context-management beta header sent but no body), thinking blocks not replayed, OpenAI provider Chat Completions only, no per-model edit tool, dead templates tone/tools_policy, no Copilot provider template.

## Proposal (phased)
- P0 fixes: pass WithModel; table-driven family/capability classification (claude-5, opus-5.x, fable, gpt-6.x); adaptive thinking + effort param for Claude 5; snapshot tests of final wire prompt per family.
- P1 prompt diet (article): run prompt-audit on templates; remove boosters, verification rituals, step scripts, mandatory delegation from orchestration template; family templates = goal/criteria style; port gpt-6.2 "Getting Work Done"/"Coding Style" for GPT; Claude-5 minimal template.
- P2 cache-safe reminder channel `<system-update>`: AGENTS.md/env/mode/todo/goal changes as deltas after summary; agent-switch notices; Anthropic native mid-conversation system messages when supported.
- P3 context: Anthropic context_management clear_tool_uses body; thinking replay with signatures; compaction at run end; 1h cache TTL for long tool runs; compaction checkpoint lists running mesnada subagents/background jobs.
- P4 loop safety: soft step cap with cache-safe final step; repeat-call doom-loop detector; output-limit cap 3; single final completion check (reuse goal evaluator) instead of per-step verification.
- P5 OpenAI Responses in openai provider (encrypted reasoning, summary, verbosity low, configuration_update effort); per-model edit tool exposure (patch as apply_patch for GPT, edit for Claude); tool-input schema repair.
- P6 measure: harness-audit + evaluator benchmark before/after each phase; remove components one at a time.
