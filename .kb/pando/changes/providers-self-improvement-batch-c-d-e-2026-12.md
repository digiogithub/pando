---
created_at: 2026-12-26T22:58:32.95647221Z
updated_at: 2026-12-26T23:15:34.463378373Z
tags:
    - changes
    - providers
    - self-improvement
importance: 0.5
---
# Providers + self-improvement batches C/D/E/F (2026-12-26/27)

Implements [[pando/analysis/providers-and-self-improvement-review-2026-12-26.md]] (user chose C+D+E+F, agentd #6461; Q2 evaluator stays opt-in #6462; Q3 own User-Agent #6464). Done by worktree subagents, integrated by the coordinator with patch + jj commit. Local commits only (no push/tag yet).

## Commits
- fix(anthropic,bedrock) — models/anthropic.go pricing (write 1.25x, read per model, Opus 4.5 5/25, Haiku 4.5 1/5 + CanReason), models/cost.go `Model.UsageCost` (1h writes 2x, Haiku 5.5 >100K tier), `TokenUsage.CacheCreation1hTokens`; anthropic_request.go 1h TTL only tools+system; bedrock.go caching where supported, inference profile prefix table (us/eu/jp/au/in/apac/us-gov/global), `PANDO_BEDROCK_INFERENCE_PROFILE`, region from AWS profile.
- fix(gemini,vertex) — usage input=prompt-cached, output=candidates+thoughts; genai.APIError retries capped; refusal/malformed finish reasons; 2.5 dynamic thinking; parallel FunctionResponse IDs; ParametersJsonSchema; Vertex global location, project-only detection, GA catalogue.
- fix(providers) — provider/retry.go `decideRetry` single retry layer (SDK WithMaxRetries(0)), never retry after deltas; openai.go length+tool calls keeps MaxTokens and drops truncated calls; reasoning_effort omitted unless supported (xAI/Groq tables); think:true removed; openai_reasoning.go per-provider replay; OpenRouter cache_control, reasoning_details round-trip, require_parameters, cost.
- feat(local) — models/ollama_show.go (/api/show, /api/ps real context + capabilities, `ToolsUnsupported`), keep-alive (`PANDO_OLLAMA_KEEP_ALIVE`, default 30m), local BaseURL, 8K fallback; compact profile `compactProfile = auto|on|off`.
- fix(evaluator) — task type classified once per session from first real request (agent/user_request.go, prompt/user_request.go), judgeSignal triggers, goal continuations not turns, judge/cliassist provider from account, cheapest judge, judge prompt, served variants, child sessions, trimmer budget; config.isSmallModel whole-token match.
- feat(providers) — Azure v1 (no api.openai.com fallback), responses_replay.go encrypted reasoning persisted in ToolCall.ThoughtSignature, prompt_cache_retention 24h, copilot_responses.go stateless replay, copilot_messages.go Claude via Copilot /v1/messages opt-in `PANDO_COPILOT_MESSAGES_ENDPOINT=1`.
- feat(bedrock) — bedrock_converse.go for non-Claude, models/bedrock_list.go live listing, AWS_BEARER_TOKEN_BEDROCK, effort wired, IDs `bedrock.<apiModel>`, pando-schema.json regenerated.
- feat(anthropic) — native tool search (`ToolSearch` cap, defer_loading + tool_search_tool_bm25, kill switch `PANDO_ANTHROPIC_NATIVE_TOOL_SEARCH=0`), server clear_tool_uses for preserved-thinking models, stable droppedThinking, redact-thinking beta removed.
- feat(skills) — proposal kinds patch/new_skill/retire, judge recurrence promotion (`evaluator.newSkillMinSessions`, default 3), `skill_propose` tool, lift ranking (migration 20261226000001 session_skill_injections.task_type), retire proposals in sweeper, REST /api/v1/skills/proposals, /proposals /good /bad in WebUI/TUI/ACP, WebUI proposals tab + badge + hint + feedback buttons, docs/skills.md.
- fix(anthropic) — User-Agent `pando/<version> (<os>; <arch>)`, Claude Code headers removed.

## Verification
go build/vet and package tests after each integration; full `go test ./...` green after all batches; web-ui typecheck + tests (206/206 per subagent). Integration fixes: provider.go local case merge, compact.go task-type merge, wrapper unwrap in test, async /api/ps race in local_runtime_test, test schema task_type column, nativeui locales synced from web-ui.

## Open / not done
- Copilot `/v1/messages` and `store:false` unverified against the real service (opt-in / fallback).
- Azure deployment map, copilotMessagesEndpoint config field, GPT-5.6+ prompt_cache_options.ttl not added.
- Native tool search / server tool clearing only tested against fakes.
- Lift needs sessions recorded after the migration; synthetic goal turns detected by text prefix.
- Evaluator remains opt-in (owner decision).
