---
created_at: 2026-12-24T12:52:14.015270519Z
updated_at: 2026-12-24T12:52:14.015270519Z
tags:
    - pando
    - change
    - session_history
    - prompt
    - tools
    - memory
---
# It11: remaining analysed improvements (v1.25.0, 2026-12-24)

Plan: [[pando/plans/tools-harness-review-iterations-2026-12.md]]. Previous: [[pando/changes/it10-parallel-search-judge-json-bash-events-moby.md]]. Sources: review-2026-12 reports 02 (#3, #10, #12), 03 (P2), 04 (#8, #13, #16), 05 (F8).

Commits on main 3b236ff8:
- feat(session_history): `scope` = session (default) | subagents | all; child sessions recursive depth 3, max 40 newest, title-* skipped; per-session ranking interleaved; hits labelled session=<id> "title" (subagent, depth N); `child_session_id` narrows; outline section per session. Files: internal/session/history/scope.go, internal/llm/tools/session_history*.go, docs/session-history.md.
- feat(prompt): nested AGENTS.md on demand. Successful view/edit/write/patch on a file under a subdir with AGENTS.md/PANDO.md/CLAUDE.md (root excluded) appends a system-reminder note to that tool result once per session (8 KB cap, outermost first, nearest wins). Config `nestedContextFiles` (default true). Tracker reset on compaction/session delete. Files: internal/llm/prompt/nested_context.go, internal/llm/agent/nested_context.go, tool_parallel.go, config.go, docs/configuration.md.
- feat(fetch): readability main-content extraction (codeberg.org/readeck/go-readability/v2 v2.1.3, MIT), fallback to full page under 250 chars, `raw: true` skips; `prompt` param answered by the summarizer agent model (content cap 100k, answer 20k), note when unavailable; cache key includes extraction mode. Files: fetch.go, fetch_extract.go, agent/fetch_prompt.go, agent.go hook.
- perf(tools): web_search default 5 results; Context7 default 4000 tokens; truncateErrorBody 2 KB for Context7/Sourcegraph.
- fix(agui): AutoApprove does not cover ForcePrompt when HITL is on (payload forcePrompt:true); unattended still approves.
- refactor(prompt): review wording leftovers; kb_ keyword segment match; duplicate skills heading removed.
- feat(anthropic): Sonnet 5.5 `thinking: {type: between_tools}` when thinking off and effort not xhigh/max (capability BetweenToolsThinking).
- feat(goal): Spanish goal outcome patterns (Unicode-aware boundaries), OBJETIVO COMPLETADO/BLOQUEADO markers.
- chore(deps): axios 1.23.0 in examples/copilotkit lockfile (alerts #253/#254). zod #180 needs a major bump, open.
- feat(agent): frozen system prompt persisted per session: migration 20261224000003_add_session_frozen_prompt.sql (session_frozen_prompts, session_prompt_state with start_inputs, memory_block, update_baseline; FK cascade). Prompt key includes version.Version. Restored baseline avoids re-sending notices after restart. Files: internal/db/frozen_prompts.go, agent/system_prompt_store.go, system_prompt_freeze.go, memory_block.go, system_updates.go, app.go.
- feat(tools): `memory_search` (kb, memories, events, code in parallel, RRF k=60 via rag.FuseRRF, failing source -> note) and `memory_write` (key fact or file_path document). Old six recall tools remain as aliases, hidden by discovery only when the new tool is registered; MCP server tool lists unchanged. ~1766 -> ~508 schema tokens. Prompts/templates updated. Merge conflict in capabilities/remembrances.md.tpl resolved to the two new lines.
- chore(deps): go mod tidy.

Verified: go build ./..., go vet ./internal/..., go test ./... -count=1 all ok (ipc TestReadLockForPathRetriesEmptyFile load flake once, passes on rerun).
Open: AG-UI allow-lists naming old recall tools (internal/agui/agentpool.go should match hidden tools); context enricher and internal/agentsmd still use old names; HybridSearch not on RRF; nested AGENTS.md tracker in memory only; fetch prompt uses summarizer model (no dedicated small-model setting); codex-* family mapping needs product decision; Claude default effort per family needs a paid eval.
Release CI: macOS hosted runner not acquired since 2026-12-23 (6 failures); no GitHub release after v1.14.0.
