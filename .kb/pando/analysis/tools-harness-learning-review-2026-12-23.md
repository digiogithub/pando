---
created_at: 2026-12-23T19:37:47.193827637Z
updated_at: 2026-12-23T19:37:47.193827637Z
tags:
    - pando
    - analysis
    - tools
    - harness
    - learning
    - skills
    - memory
    - context
    - review
---
# Tools / harness / learning / long-session review (2026-12-23)

Read-only review by 5 subagents (Fable 5.2: core tools, harness+models, long-session; Opus 5.5: advanced tools, learning+skills+memory). Full reports: [[pando/analysis/review-2026-12/01-core-tools.md]], [[pando/analysis/review-2026-12/02-advanced-tools.md]], [[pando/analysis/review-2026-12/03-harness-prompts-models.md]], [[pando/analysis/review-2026-12/04-learning-skills-memory.md]], [[pando/analysis/review-2026-12/05-long-session-context.md]]. Builds on [[pando/changes/harness-modernization-p0-p6.md]], [[pando/features/context-strategy-session-history-recall.md]], [[pando/analysis/compaction-vs-session-history-recall.md]].

Already fixed in this session (uncommitted): browser session deleted the user's real Chrome profile on close — see [[pando/fixes/browser-session-real-profile-deletion.md]].

## P0 (data loss / corruption / safety)
- Fuzzy edit strategies apply offsets computed on normalised text to the original: silent file corruption (edit_strategies.go:92-125,153,242,272). Reproduced.
- edit.go:101-118 falls through to replaceContent after create/delete: reports error after success.
- Bash auto-approves destructive commands via wrappers (`timeout`, `env`), redirections, `kill`, `go run`, `git branch -D` (bash.go:151-174,241). Whitespace-only command panics (bash.go:409 strings.Fields()[0]).
- No byte cap on tool results (cache_interceptor.go:57-99 lines only); fetch format=text returns one huge line.
- view read-dedup stub not overridable by mode=full, survives compaction (cache.go:306-350, view_modes.go:102).
- google_search uses Custom Search JSON API, shut down 2027-01-01.
- System prompt mutates per turn (auto-activated skills agent.go:3375, persona 3490/3736, modes 3413, AGENTS.md 3717) and is also sent as system-update: breaks prompt cache + duplicates.
- Claude 5 limits rely on models.dev; Models API fetch reads only id/display_name; fallback 128K/4096/no reasoning (models/registry.go:453-473).
- Memory block nearly always empty/wrong: budget counts full doc content (rag/kb/memory.go:501), tag `memory` matches docs about memory, rank ~ recency, outdated not excluded.
- Repo skills not loaded: .pando.toml:560 `./agents/skills` typo, `.agents/skills` not a discovery path.
- Judge patches SKILL.md blind (no body), guidance only under ActiveSkills.

## P1
- Tool calls serial (agent.go:2248); run read-only tools concurrently.
- ~28-33k tokens of tool schemas when everything enabled; only MCP/Lua deferred (tooldiscovery/policy.go:45). Defer design, desktop, browser, cron, code admin, extra mesnada.
- tool_search discoveries stored in session-less bucket, not callable (tool_search.go:153 vs session_mcp.go:230).
- fetch: browser-first, HTML cleaner corrupts text, no ctx on exec.Command. Plain HTTP first + prompt param + cache.
- Desktop screenshot scale vs click_at coordinates mismatch on HiDPI; no right/double click/drag.
- browser_evaluate/navigate without permission; timeouts bound to session ctx; full-page screenshots.
- No provider-native server tools (Anthropic web_search/web_fetch/computer/tool_search, OpenAI web_search, Gemini grounding).
- Stale static model entries (Opus/Sonnet 4.6 200K/32K; Gemini 8192 max); reasoning effort not routed for OpenRouter/xAI/Groq/Gemini; GPT-6 levels; one default effort.
- Title/summarizer agents get full coder prompt (~1.6k extra tokens).
- No generic provider template for OpenRouter/xAI/Groq/openai-compatible.
- Evaluator: never re-scores; double-escaped correction regex in .pando.toml; judge 1024-token cap, defaults to coder model; patch apply needs restart; `<memories>` before static prompt.
- Shell: one persistent shell per process shared across sessions; no background jobs/workdir.
- session_history: no outline mode, no offset inside message, tool role excluded by default; large tool outputs only in in-memory LRU (lost on restart); no absolute context cap (85% of 1M window).

## Long-session answer
Paginated review: yes, mostly built (session_history search+read, FTS5, always advertised). Add outline mode, offset paging, auto-widen to tool roles, region/tool_name filters, durable store for big tool outputs. Semantic search: experiment only after an offline retrieval eval shows gain (recall eval saturated at 100% lexical; no reference harness uses embeddings in-session). For no-compaction long sessions the bigger lever is an absolute working-context cap + client-side tool-result clearing with placeholders pointing to session_history.

## Status
Analysis only. No plan approved yet.
