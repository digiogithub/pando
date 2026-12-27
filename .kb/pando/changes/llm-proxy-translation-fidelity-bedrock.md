---
created_at: 2026-12-27T15:57:31.441461767Z
updated_at: 2026-12-27T15:57:31.441461767Z
tags:
    - llm-proxy
    - claude-code
    - bedrock
    - dependabot
---
# LLM proxy: translation fidelity (P3), Bedrock Claude passthrough, copilotkit Dependabot fixes

Date: 2026-12-27. Follows [[pando/changes/llm-proxy-claude-code-launch.md]] (released v1.28.0) and the plan in [[pando/analysis/llm-proxy-claude-code-launch-2026-12-27.md]] (P3 was deferred there).

## P3 — translated /v1/messages path (non-native providers)
- `internal/llmproxy/messages_stream.go` (new): `streamOptions`, `sseWriter` (stateful block emitter: thinking, text and tool_use blocks get their own indexes in arrival order), `stopScanner` (holds back text that may begin a stop sequence; rune-safe), `streamAnthropicMessages` rewritten.
  - thinking deltas become `thinking` blocks (empty signature via `signature_delta`) only when the request enables thinking (`enabled`/`adaptive`).
  - tool calls stream via `EventToolUseStart/Delta/Stop` (Anthropic, Bedrock providers); providers that only report them at completion (OpenAI/Copilot) get one block each at the end; dedup by ID.
  - `message_start.usage.input_tokens` = `estimateTokens(body)`; `message_delta.usage` = real input/output/cache_read/cache_creation (falls back to the estimate when the provider reports 0).
  - stop_sequences: proxy cuts the stream, cancels the provider, stop_reason `stop_sequence`.
- `handlers_messages.go`: request gains `stop_sequences`, `tool_choice`, `thinking`; `anthropicUsage` gains cache fields + `usageFromProvider`; non-stream applies stop sequences.
- `convert_messages.go`: `applyToolChoice` (none → no tools, tool → only that tool, any/auto unchanged), `anthropicInlineSystem` + `joinSystem` (role "system" entries in messages appended to system), `thinkingRequested`, `cleanStopSequences`, `firstStop`, `anthropicImagePart`, `anthropicToolResultImages` (base64 images inside tool_result → `ToolResult.Images`; image-only results get a "[N image(s) attached]" placeholder), text `document` blocks → text.
- Bug fixes found in live smoke with Claude Code + copilot.gpt-6.2-astra:
  - Multiple text blocks in one turn: providers read `Message.Content()` = first text part only, so Claude Code's prompt (after `<system-reminder>` blocks) was lost. `appendText` (convert.go) merges text parts; used by the Anthropic and OpenAI conversions.
  - `schemaToProxyTool` (resolve.go) produced null `properties` for MCP tools without arguments → Copilot Responses 400 "null is not of type object". Now defaults to `{}`.

## Bedrock Claude passthrough
- `internal/llm/provider/anthropic_upstream_bedrock.go` (new): `AnthropicUpstreamBedrock`; `nativeBedrockUpstream` (Claude models only, region/inference-profile prefix as the Bedrock provider, Bedrock API key from account or `AWS_BEARER_TOKEN_BEDROCK`, else SigV4 via cached `models.LoadBedrockAWSConfig`); `bedrockBody` (drop model/stream, `anthropic_version: bedrock-2023-05-31`, betas into body `anthropic_beta`); `newBedrockRequest` (`/model/<id>/invoke[-with-response-stream]`); `IsBedrockEventStream`, `DecodeBedrockStream` (anthropic-sdk-go bedrock event-stream decoder; skips stale non-chunk frames).
- `anthropic_upstream.go`: `bedrock` field, `NewRequest(ctx, path, body, version, betas, hints)` (generic request builder; Bedrock branch), `ProviderBedrock` case in `NativeAnthropicUpstream`, Bedrock betas forwarded.
- `internal/llmproxy/passthrough.go`: `forwardAnthropic` uses `up.NewRequest`; Bedrock responses go to `relayBedrock`.
- `internal/llmproxy/passthrough_bedrock.go` (new): `relayBedrock` (JSON passthrough, event-stream → SSE, mid-stream exception → SSE error event), `bedrockErrorType` (Throttling → 429 rate_limit_error; unavailable/timeout → 529 overloaded_error; 400/401/403/404 mapped), `bedrockErrorMessage`.
- count_tokens for Bedrock: estimate (SupportsCountTokens false). Vertex: Pando's Vertex provider serves only Gemini, so no Vertex Claude passthrough.
- go.mod: `aws-sdk-go-v2/aws/protocol/eventstream` direct (test encoder).

## Dependabot (19 alerts, all examples/copilotkit)
- package.json overrides: `undici ^6.29.2` (was 5.29 nested under @ai-sdk/provider-utils 3.x), `@fastify/busboy ^3.2.7`, removed nested zod 3 overrides for `@a2ui/web_core` and `@copilotkit/a2ui-renderer` so root `zod ^4.6.6` applies. `npm audit`: 0 vulnerabilities. `next build`: compile + TypeScript pass; page-data collection needs a Pando on :8098 (pre-existing).

## Docs
- docs/llm-proxy.md: Bedrock row in passthrough table, Bedrock details, translation fidelity list.

## Verification
- `go build ./...`, `go vet` (llmproxy, provider, cmd), full `go test ./...` pass.
- New tests: `internal/llmproxy/messages_translate_test.go` (stream block order/indexes/usage, thinking gating + late tools, stop sequence split across deltas, rune-safe scanner, tool_choice/system/tool_result images, null-properties schema, text block merge), `passthrough_bedrock_test.go` (event-stream → SSE, path/auth/body rewrite, ThrottlingException → 429 rate_limit_error).
- Live: curl translated stream to copilot.gpt-6.2-astra OK; `pando launch claude --model copilot.gpt-6.2-astra -- --allowedTools Bash -p "Use the Bash tool to run: echo p3-ok ..."` → `p3-ok` (full tool loop through translation). Bedrock not tested live (no AWS credentials here).
