---
created_at: 2026-12-27T09:42:18.08639501Z
updated_at: 2026-12-27T09:42:18.08639501Z
tags:
    - changes
    - llm-proxy
    - claude-code
---
# LLM proxy: Claude Code gateway + `pando launch claude` (2026-12-27)

Scope approved by the user: P1+P2+P4+P5 of [[pando/analysis/llm-proxy-claude-code-launch-2026-12-27]]; P3 (translation fidelity: thinking, streamed tool deltas, real usage for non-native providers) deferred.

## What changed
- P2 native passthrough: `internal/llm/provider/anthropic_upstream.go` (`NativeAnthropicUpstream`, `AnthropicUpstream` with `BaseURL`, `Headers(ctx, hints)`, `FilterBetas`, `SupportsCountTokens`). Anthropic API key accounts (baseUrl or api.anthropic.com, betas verbatim), Copilot Claude models advertising /v1/messages (cached copilotClient per account+model, token refresh, editor headers, x-initiator from hints, beta pinned to interleaved-thinking; works without PANDO_COPILOT_MESSAGES_ENDPOINT), Ollama (raw root, betas dropped). `internal/llmproxy/passthrough.go`: `forwardAnthropic` rewrites only `model`, sets credential/version/betas, relays status + content-type/request-id/retry-after/x-should-retry/anthropic-ratelimit-* and streams bytes with flush. `requestHints`: user-initiated = last user turn has non-tool_result content and `x-claude-code-request-class` empty or `main`; vision; session id from `X-Claude-Code-Session-Id`. `POST /v1/messages/count_tokens` (forward to Anthropic, else estimate ~4 bytes/token, images flat 1600). `ProxyConfig.NoPassthrough`, `--no-passthrough` on llm-proxy and launch.
- Translation path errors: `anthropicProviderError` maps to 429 rate_limit_error / 529 overloaded_error / 400 / 401 / 403 / 500; also SSE error event type. Body read once (64 MiB cap).
- P4: `/v1/models` entries add `type`, `display_name`, `description` (Claude Code gateway discovery; it keeps ids containing claude/anthropic). `ProxyConfig.TierModels` + `LLMProxyServer.resolve`: registry/prefix (`resolveKnownModel`) -> tier mapping (id containing opus/sonnet/haiku) -> single-account fallback (`resolveSingleAccount`). `HEAD /api/hello` -> 200.
- P1: `cmd/launch.go` `pando launch claude`: config load, `llmproxy.WarmModels`, picker (numbered list + substring filter, Enter = coder model) unless `--model`/`--yes`, embedded proxy on 127.0.0.1 port 0 with random `pando-<hex>` token, env (ANTHROPIC_BASE_URL/AUTH_TOKEN, API_KEY="", MODEL, DEFAULT_{OPUS,SONNET,HAIKU}_MODEL(+_NAME/_DESCRIPTION/_SUPPORTED_CAPABILITIES), SUBAGENT_MODEL opt, MAX_CONTEXT_TOKENS/AUTO_COMPACT_WINDOW, MAX_OUTPUT_TOKENS, ALWAYS_ENABLE_EFFORT, GATEWAY_MODEL_DISCOVERY, GATEWAY_HINT_HEADERS, DISABLE_EXPERIMENTAL_BETAS unless main upstream is Anthropic API), settings.json conflict warnings (ANTHROPIC_*, CLAUDE_CODE_USE_*, apiKeyHelper), signal handling (parent ignores SIGINT, forwards TERM/HUP), exit code preserved, `--print-env` for standalone proxy. Exports in llmproxy: `WarmModels`, `ResolveModel`, `AvailableModels`; server `Listen`/`Serve`.
- P5: default llm-proxy port 11434 -> 11435 (`defaultLLMProxyPort`), ReadHeaderTimeout 30s + ReadTimeout 5m, `docs/llm-proxy.md`. go.mod: go-isatty now direct.

## Verification
- Tests: `internal/llmproxy/passthrough_test.go` (fake Anthropic upstream: model rewrite, cache_control/thinking/context_management kept, x-api-key replaced, proxy token not leaked, betas verbatim, SSE verbatim, request-id, 429 + Retry-After relayed, count_tokens forwarded, 401 without token, tier fallback, hints, estimate, error mapping, model list fields); `cmd/launch_test.go` (env, mergeEnv, settings conflicts). Test helper must call `config.ResetForTests()` (config.Load is cached).
- `go vet`, full `go test ./...` pass.
- Live 2026-12-27: proxy + curl /v1/messages to copilot.claude-haiku-5.5 passthrough 200 (Copilot returns native Anthropic usage + copilot_usage); count_tokens estimate; `pando launch claude --model copilot.claude-haiku-5.5 --yes -- -p ...` returned "pong", exit 0. Claude Code notes: claude.ai connectors disabled while an auth token is set; auto-mode classifier billing notice for gateways; title request went to the small (title agent) model.

## Open / later
- P3 translation fidelity. Bedrock/Vertex Claude passthrough (event-stream / rawPredict). Auto-mode classifier billing protocol (code.claude.com/docs/en/auto-mode-classifier-billing). Reuse of a running proxy from launch.
