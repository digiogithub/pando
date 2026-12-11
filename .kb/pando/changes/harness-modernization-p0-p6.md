---
created_at: 2026-12-11T20:01:37.159536829Z
updated_at: 2026-12-11T20:01:37.159536829Z
tags:
    - pando
    - change
    - prompts
    - harness
    - anthropic
    - openai
---
# Harness modernization P0-P6 (implemented 2026-12-11)

Plan: [[pando/plans/harness-modernization-p0-p6-plan.md]]. Analysis: [[pando/analysis/harness-prompts-opencode-vscode-2026-12.md]]. Driven by Sonnet subagents (5 parallel workstreams + integration + 2 reviews + prompt-audit + harness-audit + 4 fix rounds), coordinated and verified by the main agent. Local jj change only, not pushed.

## What changed
### P0 prompts reach the right model
- BUG fixed: `buildSystemMessage` (internal/llm/agent/agent.go) now takes the model API id and passes `prompt.WithModel` -> family templates fire in production.
- `internal/llm/prompt/model_family.go`: table-driven families incl. `claude-5` (opus/sonnet/haiku-5, fable, mythos), `gpt-6`; normalised dotted ids; `templateVendor` so copilot/bedrock/vertexai/azure fall back to vendor templates (`selectProvider` in builder.go).
- `internal/llm/models/anthropic_caps.go`: capability table (adaptive thinking, effort levels, no sampling, no prefill, no forced tool_choice, preserved thinking, mid-conversation system, thinking-always-on). Effort sent as `output_config.effort`, thinking `{type:adaptive, display:summarized}`; no temperature on Opus 4.7+/Claude 5; manual budget only for old models.
- Golden wire-prompt tests: internal/llm/prompt/golden_test.go + testdata/golden (regen: `go test ./internal/llm/prompt -run Golden -update`), byte-stability asserted.
### P1 prompt diet
- Templates rewritten goal/reasons/criteria style, no boosters, no reasoning scaffolds, delegation optional with cost; base/tone + base/tools_policy deleted; new providers/anthropic/claude-5, providers/openai/gpt-6 (ported from opencode gpt-6.2); tool-conditional guidance base/tool_guidance.md.tpl. ~42% fewer words.
- Prompt-audit (claude-api `prompt-audit`) applied to tool descriptions: bash timeout fact (1 min), view images, no <commit_analysis>/<pr_analysis>, no CRITICAL blocks, write.go comment-density contradiction removed, push only when asked.
### P2 `<system-update>` channel
- internal/llm/agent/system_updates.go: append-only user-role notices persisted in DB (todo changes, goal after compaction, mode/persona switch leave/enter, AGENTS.md/CLAUDE.md changes, optional elapsed time, step-limit, doom-loop, empty-reply nudge). Context-usage countdown removed after harness-audit.
- Predicate in internal/message/system_update.go; user-typed tags neutralised (`NeutralizeHarnessTags` in createUserMessage). Rendered as muted "harness notice" in TUI, nativeui, WebUI (mappers.ts/MessageBubble.tsx); skipped in ACP replay, AG-UI, routing (model_auto, copilot_auto), evaluator user counts.
### P3 context
- Anthropic thinking replay with signatures (stored in ToolCall.ThoughtSignature JSON, full ordered blocks), replay modes all -> in-flight turn -> none, append-only fingerprint check, retry step-down on invalid signature/prefix mismatch.
- `context_management` clear_tool_uses_20250919 option (account `anthropicContextManagement`, off by default, never Bedrock); 1h cache TTL option (`anthropicCacheTtl1h`); cache breakpoints cover tool_result tail (max 4).
- Run-end background compaction (compaction_bg.go) owning the session run slot; persist phase uncancellable; `<subagents>` block in compaction summary (RegisterSubagentLister wired in internal/app/app.go).
- Turn-start 40% trim removed; ensureHistoryFitsBeforeSend compacts first, front-trim only as fallback.
- Tool discovery scoped per session, discovered tools appended at end (stable order).
### P4 loop safety
- Step cap `agents.<n>.maxSteps` (0 interactive coder, 200 unattended/non-coder), last step via user-role notice, tool calls refused; doom-loop detector (call+result identical, per step, polling tools threshold 10); output-limit continuation cap 3 consecutive; opt-in `completionCheck: light`; refusal / pause_turn / context-exceeded finish reasons handled; utility roles get effort low + max_tokens floor (4096; summarizer/task 16000) on thinking-always-on models.
### P5 OpenAI + tools
- OpenAI Responses API path (internal/llm/provider/openai_responses.go): store:false, encrypted reasoning replay (in-memory per session), summary auto, verbosity low for gpt-5/6, prompt_cache_key; narrow fallback to Chat Completions. Account fields `openaiResponsesApi`, `openaiVerbosity`.
- `WithXOptions` now append (fixed option loss).
- Per-model edit tools (tools/edit_profile.go, config `editTools: auto|both|edit|patch`): GPT -> `apply_patch`, Claude -> `edit`, never leaves no edit tool. Schema-guided input repair (tools/input_repair.go, RunWithRepair); foreign aliases case-insensitive; exact-name dispatch precedence; bash truncation stores full output in session cache with cache_read hint.
### P6 audits
- prompt-audit and harness-audit reports (claude-api skill) produced and applied except items left to the owner (below).

## Verification
`go build ./...`, `go vet ./internal/...`, full `go test ./...` green; `go test -race ./internal/llm/agent` green; web-ui `bun run typecheck` + vitest chat tests green. Not tested against live APIs.

## Left to owner / follow-ups
- Read-before-edit gate kept (audit suggested removal).
- `claude-code-20250219` beta header still sent.
- System prompt still rebuilt per turn with persona/skills (measure first).
- Native Anthropic mid-conversation system messages and `prefix_mismatch_behavior` need raw JSON (SDK v1.4.0); not done.
- Effort sweep / max_tokens measurement need live evals (spend money).
