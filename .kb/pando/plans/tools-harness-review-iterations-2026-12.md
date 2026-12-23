---
created_at: 2026-12-23T19:46:25.233610487Z
updated_at: 2026-12-23T19:46:25.233610487Z
tags:
    - pando
    - plan
    - tools
    - harness
    - learning
    - context
---
# Plan: iterations from the 2026-12-23 tools/harness review

Source: [[pando/analysis/tools-harness-learning-review-2026-12-23.md]]. Owner decisions (2026-12-23): phased plan approved (Q1=a); commit browser profile fix + KB docs (Q2); REMOVE google_search entirely (Q3); tag a new version after EACH iteration (small version bumps, no big releases); work through subagents.

Versioning: fix-only iteration = patch bump; iteration with new behaviour = minor bump. Fetch tags before tagging (another maintainer also tags).

## It1 — P0 safety/corruption (v1.14.1)
- Browser: never RemoveAll a non-temp profile (done) + regression test.
- edit: fall-through after create/delete; fuzzy strategies corrupt files (offset on normalised text); history "" version.
- bash: auto-approve hardening (wrappers timeout/env/nice/xargs, redirections, kill, go run, git branch -D, never auto-approve isDangerous); whitespace command panic; recover() around tool runs.
- Tool results: byte cap in cache_interceptor + per-line truncation; view exempt from 200-line auto-cache cut; fetch default max_length; view dedup stub overridable by mode=full and reset on compaction.
- Remove google_search (tool, config, prompt capabilities, settings UI, llmproxy, docs).

## It2 — prompt cache + model catalog + memory (v1.15.0)
- Freeze system prompt per session; skills/persona/modes/AGENTS.md as notices only; memories after static prompt.
- Anthropic Models API: parse max_input_tokens/max_tokens/capabilities, paginate; fix stale static entries (Opus/Sonnet 4.6, Gemini max tokens); fallback for claude-* 5.x; reasoning effort routing (Gemini, OpenRouter, xAI, Groq), GPT-6 levels; generic provider template; minimal prompt for title/summarizer.
- Memory block budget/selection/outdated/score fixes; skills path typo + `.agents/skills` discovery.

## It3 — tool surface performance (v1.16.0)
- Parallel read-only tool execution; defer design/desktop/browser/cron/code-admin tools; fix tool_search bucket + return schemas; fetch rewrite (HTTP first, extraction, prompt param, cache, ctx); grep long lines; edit replace_all.

## It4 — long sessions (v1.17.0)
- session_history outline mode, offset paging, auto-widen to tool roles, region/tool_name filters; durable store for large tool outputs; absolute context cap + client-side tool-result clearing with placeholders; offline retrieval eval. Semantic only if eval shows gain.

## It5 — learning/skills (v1.18.0)
- Judge sees skill body; guidance outside ActiveSkills; re-score grown sessions; correction regex escaping + doctor warning; judge small default model + JSON mode; patch apply hot reload; skill tool returns base dir + resources; cap skills listing; when_to_use alias; word-boundary router.

## It6 — browser/desktop/native server tools (v1.19.0)
- Browser permissions + call ctx + isolated profile default + viewport screenshot + a11y refs; desktop coordinate scale + more mouse actions; provider-native web_search/web_fetch/computer behind capability flags; consolidate search tools.
