---
created_at: 2026-12-26T22:58:32.95647221Z
updated_at: 2026-12-26T22:58:32.95647221Z
tags:
    - changes
    - providers
    - self-improvement
---
# Providers + self-improvement batches C/D/E/F (2026-12-26/27)

Implements [[pando/analysis/providers-and-self-improvement-review-2026-12-26.md]] (user chose C+D+E+F, agentd #6461). Done by worktree subagents, integrated by the coordinator with patch + jj commit. Local commits only (no push/tag yet).

## Commits
- fix(anthropic,bedrock) — models/anthropic.go pricing (write 1.25x, read per model, Opus 4.5 5/25, Haiku 4.5 1/5 + CanReason), models/cost.go `Model.UsageCost` (1h writes 2x, Haiku 5.5 >100K tier), `TokenUsage.CacheCreation1hTokens`; anthropic_request.go 1h TTL only tools+system; bedrock.go caching on where supported, inference profile prefix table (us/eu/jp/au/in/apac/us-gov/global), `PANDO_BEDROCK_INFERENCE_PROFILE`, region from AWS profile.
- fix(gemini,vertex) — usage input=prompt-cached, output=candidates+thoughts; genai.APIError retries capped; refusal/malformed finish reasons; 2.5 dynamic thinking; parallel FunctionResponse IDs; ParametersJsonSchema; Vertex global location, project-only detection (config.hasVertexAICredentials), GA catalogue.
- fix(providers) — provider/retry.go `decideRetry` single retry layer (SDK WithMaxRetries(0)), never retry after deltas; openai.go length+tool calls keeps MaxTokens and drops truncated calls; reasoning_effort omitted unless supported (xAI/Groq tables in models/reasoning.go); think:true removed; openai_reasoning.go per-provider replay; OpenRouter cache_control, reasoning_details round-trip, require_parameters, cost.
- feat(local) — models/ollama_show.go (/api/show, /api/ps real context + capabilities, `ToolsUnsupported`), keep-alive (`PANDO_OLLAMA_KEEP_ALIVE`, default 30m), local BaseURL, 8K fallback; compact profile `compactProfile = auto|on|off` (config/compact_profile.go, prompt/compact.go, provider/compact_profile.go, provider/text_tool_calls.go).
- fix(evaluator) — agent/user_request.go + prompt/user_request.go (task type classified once per session from first real request), judgeSignal triggers (corrections, bad feedback, failed goal), goal continuations not turns, judge/cliassist provider from account, cheapest judge, judge prompt confidence + examples, served variants, child sessions, trimmer budget; config.isSmallModel whole-token match (gemini != mini).
- feat(providers) — azure.go v1 endpoint, no api.openai.com fallback, OPENAI_* env headers stripped; responses_replay.go encrypted reasoning persisted in ToolCall.ThoughtSignature; prompt_cache_retention 24h; copilot_responses.go stateless replay; copilot_messages.go Claude via Copilot /v1/messages opt-in `PANDO_COPILOT_MESSAGES_ENDPOINT=1`.
- feat(bedrock) — bedrock_converse.go Converse client for non-Claude, models/bedrock_list.go live listing, AWS_BEARER_TOKEN_BEDROCK, effort wired in ReasoningEffortOptions, static IDs `bedrock.<apiModel>`, pando-schema.json regenerated.

## Verification
go build, go vet, go test on llm/config/evaluator/api/agui/app/db/cmd after each integration; full `go test ./...` after the batch. Integration fixes: provider.go local case merge, compact.go task-type merge, test unwrap of new wrappers, async /api/ps race in local_runtime_test.

## Open / not done
- Copilot `/v1/messages` and `store:false` unverified against the real service (opt-in / fallback).
- Azure deployment map and copilotMessagesEndpoint config fields not added (passthroughModels / env flag).
- GPT-5.6+ `prompt_cache_options.ttl` not added.
- Ollama model not loaded and no num_ctx is listed at 4096 until first request.
- Synthetic goal turns detected by text prefix (no migration).
- Pending owner decisions: evaluator default on (#6459), own User-Agent (#6460).
