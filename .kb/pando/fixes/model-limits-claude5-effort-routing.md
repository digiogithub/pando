---
created_at: 2026-12-23T20:03:41.395346592Z
updated_at: 2026-12-23T20:03:41.395346592Z
---
# Model limits for Claude 5 / Gemini, and reasoning effort routing (2026-12-23)

Source: review [[pando/reviews/03-harness-prompts-models]] (P0-2, P1-1, P1-4, P2-2 highTierVisionRE). Uncommitted in jj working copy.

## What changed
- `internal/llm/models/fetcher.go`: `fetchAnthropicModels` paginates (`limit=1000`, `after_id`/`has_more`/`last_id`, max 20 pages, stops when cursor does not advance) and parses `max_input_tokens`, `max_tokens`, `capabilities` (image_input, thinking, effort levels). `FetchedModel.ReasoningEfforts` added. URL is var `anthropicModelsURL`. Gemini fetch now reads `outputTokenLimit` and `thinking`.
- `internal/llm/models/registry.go`: live limits overlay static entries (`overlayFetchedLimits`, `appendStaticLimitUpdates`) in both RefreshProviderModels and per-account path; entries stay static, costs/flags kept. `applyFetchedModelDefaults` + `familyDefaultsFor` (Anthropic provider only): Claude 5.x/any later gen and Opus/Sonnet 4.6+ = 1M/128K/reasoning; Opus 4/4.1 200K/32K; other 4.x 200K/64K; Haiku 4.5 no CanReason. Generic output fallback 4096 -> 16,000 capped at window/4 (floor min(4096, window/2)).
- `anthropic.go`: Opus/Sonnet 4.6 = 1M/128K (Opus 4.6 price $5/$25); new static Opus 5.5, Sonnet 5.5, Haiku 5.5, Fable 5.2.
- `gemini.go`: Gemini 2.5/3.x DefaultMaxTokens 65,536 (2.0 keeps 8,192).
- `models.go`: highTierVisionRE matches `opus-5`.
- `reasoning.go`: GPT-6 family efforts low..max (no `none`: 400 on Astra/6.1-6.2 Sol). Gemini/Vertex effort tables (`GeminiThinkingLevels`, `GeminiUsesThinkingBudget`). Per-model default hook `modelDefaultReasoningEffort` (only Gemini 3 -> high, preserving previous behaviour).
- `provider/openai.go`: clamp accepts `max`.
- `provider/gemini.go`: `WithGeminiReasoningEffort`; `geminiThinkingConfig` maps effort to thinking_level for all Gemini 3+ (default high), budgets 1024/2000/8192 for 2.5. Gemini 3 Flash no longer gets a budget.
- `provider/provider.go`: `ReasoningEffortOptions` (OpenRouter, xAI, Groq, openai-compatible when CanReason; Gemini/Vertex). One line in `agent.go` createAgentProvider (NewProviderFromAccount path) routes `effectiveReasoningEffort`.

## Verification
Tests: `models/model_limits_test.go`, `models/reasoning_family_test.go`, `provider/reasoning_effort_test.go`, updated `provider/gemini_test.go`. `go test ./... -count=1` green, vet clean.

## Open
- Anthropic models request keeps `anthropic-version: 2023-06-01`; assumed limits fields are not version gated.
- Haiku 4.5 CanReason left false; Anthropic per-family default effort (Fable 5.2 high etc.) needs eval.
- Gemini 3.6 Flash levels: docs disagree (medium/high vs minimal..high).
