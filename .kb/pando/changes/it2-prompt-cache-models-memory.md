---
created_at: 2026-12-23T20:06:32.421768048Z
updated_at: 2026-12-23T20:06:32.421768048Z
tags:
    - pando
    - change
    - prompt
    - models
    - memory
    - skills
---
# It2: prompt cache, model catalog, memory, skills (2026-12-23)

Plan: [[pando/plans/tools-harness-review-iterations-2026-12.md]]. Previous: [[pando/changes/it1-p0-safety-fixes-v1.15.0.md]]. Details: [[pando/changes/session-stable-system-prompt.md]], [[pando/fixes/model-limits-claude5-effort-routing.md]].

Commits (jj, on top of It1):
- fix(memory,skills): internal/rag/kb/memory.go `renderedMemoryLen` budget on rendered line, skip oversized; `isRealMemory` (memory_key or memory/ path); min-max relevance, score 0.7 rel + 0.15 recency + 0.1 hits, pinned 1.0; ExcludeOutdated; pool limit*6. internal/skills: `.agents/skills` discovery + Classify patchable; `when_to_use` alias; router `containsWords`. .pando.toml skills Paths=[] and correction regex single-escaped. Doctor already had LintPatterns.
- feat(prompt): builder `isUtilityAgent`/`buildUtility` (title, summarizer, persona-selector, cli-assist: own prompt only, ~3.5-5k tokens saved per call); model_family classify by model id for aggregators, unknown ids -> newest family; providers/generic.md.tpl (ollama template removed); orchestration examples generic; skills heading once; fetch no longer triggers web search section.
- feat(models): Anthropic Models API pagination + limits/capabilities/efforts; live limits override static; Claude 5 family static; 4.6 at 1M/128K; Gemini output 65536; unknown claude-* 1M/128K reasoning; generic output fallback 16000 capped at window/4; GPT-6 efforts low..max; no max->medium clamp; Gemini 3 thinking levels from effort (default high); effort routed to OpenRouter/xAI/Groq/openai-compatible/Gemini/Vertex.
- perf(agent): system_prompt_freeze.go — prompt frozen per session (key agent/provider/model/tools/override/persona/policy/non-interactive), dropped on compaction/session delete; skills/persona/modes as notices once; memories at end; nonInteractiveInstructions calm wording.

Verified: go build ./..., go vet, go test ./... all ok except TestIntegrationLiveChromeEventSubscribe which is load-flaky (passes alone, same on baseline).

Open: per-family default effort for Claude (Fable high) needs eval; Haiku 4.5 reasoning off; frozen prompt in-memory only (one cache miss after restart).
