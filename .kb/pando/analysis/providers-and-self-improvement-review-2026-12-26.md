---
created_at: 2026-12-26T22:20:22.468271868Z
updated_at: 2026-12-26T22:20:22.468271868Z
tags:
    - analysis
    - providers
    - self-improvement
    - skills
    - plan
---
# Review 2026-12-26: providers per model + self-improvement / skills

Read-only review by three subagents; key claims spot-checked by the coordinator (marked [checked]). Builds on [[pando/plans/skill_self_improvement_v2.md]] and [[pando/analysis/agentd-native-messaging.md]]. Constraint kept: [[decision_no_user_memory_scope]] (no per-turn LLM calls, human applies every change, frozen per session).

## Proposed batches

### Batch C — provider bugs, cost and reliability (all S)
1. Retries: `option.WithMaxRetries(0)` on anthropic/openai/copilot SDK clients (today Pando retries x SDK 2 retries); retry 502/503/504/529 + network errors via `ClassifyError`; cap Retry-After (and honour retry-after-ms / x-should-retry); never retry after deltas were emitted (or reset them). Anthropic mid-stream SSE `overloaded_error` arrives as fmt error, not `*anthropic.Error` (anthropic.go shouldRetry). Gemini: use `genai.APIError.Code` 429/500/503 + RetryInfo instead of text match.
2. openai.go:352/:502 [checked]: any tool call turns `length` into ToolUse; truncated `write` args get jsonrepair'ed and executed. Reuse copilot `dropTruncatedToolCalls`/`dropIncompleteToolCalls`.
3. openai.go:64 [checked]: default reasoningEffort "medium" sent whenever CanReason, ignores SupportsReasoningEffort -> 400 on grok-4/4.1-fast, Groq qwen3. Send only when supported; default "".
4. Gemini usage [checked gemini.go:626]: PromptTokenCount includes cached tokens, added again as CacheRead; thoughts not in output. Input=Prompt-Cached, Output=Candidates+Thoughts. Inflated context counter triggers early autocompact.
5. Anthropic pricing [checked models/anthropic.go]: CostPer1MInCached documented as cache WRITE but holds read price (0.30 vs 3.75) for pre-4.6 + Sonnet 4.6; Opus 4.5 listed 15/75 (5/25), Haiku 4.5 0.80/4 (1/5); 1h TTL write (2x) not modeled. Also 1h TTL applied to all 4 breakpoints: use 1h only for tools+system, 5m for message tail.
6. Bedrock [checked bedrock.go:66]: `WithAnthropicDisableCache()` always; region prefix = first 2 letters (ap. wrong; no global.; double prefix).
7. Ollama account BaseURL not normalized with ResolveOllamaBaseURL (template lacks /v1) -> 404 (verify). `local` provider ignores account.BaseURL. local.go:149 max_tokens = full ctx, CanReason=true for all.
8. Ollama `think:true` extra field useless on /v1; `<think>` replay costs context. Remove; enable parser (no replay) for llama-cpp/local/openai-compatible.
9. Azure [checked azure.go:20]: env-only, falls back to plain OpenAI client sending Azure key to api.openai.com; drops openaiOptions. (M with v1 endpoint.)
10. Gemini finish reasons MALFORMED_FUNCTION_CALL/SAFETY/RECITATION -> Unknown; Gemini 2.5 budgets 1024/2000/8192 too low (use -1 dynamic); Vertex static IDs retired previews, no `global` location.

### Batch D — self-improvement fixes (S)
1. [checked] `prompt.WithUserRequest` never called: UserRequest "" -> ClassifyTask "general" -> approved learned rules of type code/debug/test never injected. Pass first user message to BuildPrompt (agent.go buildSystemMessageUncached). Test with real classifier.
2. Judge skips sessions with lessons: 1 correction gives ~0.72 = non-decisive band. Also judge when corrections>=1, feedback bad, goal failed/stalled.
3. /goal, cron, /loop continuation prompts count as user turns and match correction patterns. Tag synthetic turns, exclude.
4. Judge provider built from `globalCfg.Providers` + API key only (judge.go:282): loses account BaseURL/headers. Use ResolveProviderAccount + NewProviderFromAccount (same in cliassist/llm.go:63). Small-model tie-break picks most expensive; pick cheapest.
5. Judge prompt: define confidence, add good/bad examples; pass real template variant (service.go:604 hard-codes "default"); judge newest eligible sessions first; skip subagent sessions in usage_count; context trimmer outside daily budget.
6. Decision: evaluator default false (viper) but `pando init` template true.

### Batch E — provider features (M)
- Ollama: `/api/show` + `/api/ps` for real num_ctx (default 4k under 24GiB VRAM; Pando assumes 128K -> silent prompt truncation, autocompact never fires), capabilities (tools/thinking/vision), keep_alive ping. Highest impact for local users.
- OpenRouter: cache_control for anthropic/* google/*; replay `reasoning_details` (Gemini 3 signatures, Claude signed thinking); `provider.require_parameters`; read supported_parameters tools; usage.cost; HTTP-Referer scheme.
- Azure v1 endpoint via newOpenAIClient + Responses + deployment map.
- OpenAI/Copilot Responses: persist encrypted reasoning items in history (today in-memory 64 sessions); `prompt_cache_retention` (verify); Copilot responses store:false + include encrypted.
- Groq max_completion_tokens, per-provider reasoning field names; xAI x-grok-conv-id.

### Batch F — larger (M-L)
- Reviewable NEW SKILL.md proposals (judge on repeated lessons + agent `skill_propose` tool + /learning-finish), applied via `pando skills apply`.
- Proposals review in API/WebUI/TUI/ACP + /good /bad everywhere + end-of-session hint.
- Ranking by lift vs sessions without the rule; pruning in sweeper emitting "retire" proposals instead of auto-reject.
- Compact profile for small/local models (ctx<=32k): core tools, rest behind tool_search, short prompt, text tool-call parser.
- Claude on Copilot via /v1/messages (CopilotEndpointMessages unused): cache_control, effort, signed thinking.
- Claude native tool search with defer_loading (today tool_search appends to tools -> full cache bust); tool-result trimming compatible with preserved thinking (5.5 / Fable) or server clear_tool_uses/compaction.
- Bedrock Converse client for non-Claude models + dynamic listing.

### Risk to decide
- [checked anthropic.go:122-150, :206] API-key requests send `User-Agent: claude-cli/...`, `x-app: cli`, `X-Claude-Code-Session-Id` (impersonating Claude Code). Recommend own User-Agent (`pando/<version>`). Also verify redact-thinking beta vs display:"summarized".
- Anthropic SDK v1.4.0 outdated.
