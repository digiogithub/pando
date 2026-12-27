---
created_at: 2026-12-27T09:27:31.098776161Z
updated_at: 2026-12-27T09:27:31.098776161Z
tags:
    - analysis
    - llm-proxy
    - claude-code
    - plan
---
# LLM proxy as Claude Code gateway + `pando launch claude` (analysis, 2026-12-27)

Goal: run Claude Code against Pando's LLM proxy (any configured provider: Anthropic, Copilot, Bedrock, Vertex, OpenAI, Ollama...), launched with one command that injects the env vars, like `ollama launch claude`.

## Current state (internal/llmproxy, cmd/llm_proxy.go)
- Routes: /v1/messages, /v1/chat/completions, /v1/models, /v1/embeddings, /health. Auth accepts Bearer or x-api-key.
- /v1/messages always translates Anthropic -> internal message.Message -> provider -> Anthropic. Losses:
  - system flattened to one string; cache_control dropped (no prompt caching through the proxy, expensive for Claude Code's ~20k-token system+tools prefix).
  - No thinking (request `thinking`/`output_config.effort` ignored, no thinking/redacted_thinking blocks or signatures returned).
  - Ignored fields: tool_choice, stop_sequences, top_p/top_k, metadata, anthropic-beta, context_management, server tools (web_search), defer_loading.
  - tool_result with image blocks flattened to text only; document blocks dropped.
  - Streaming: tool_use blocks emitted only at EventComplete (no incremental input_json_delta), no ping events, message_start usage input_tokens=0, no cache_read/cache_creation usage. Claude Code uses usage for context %/autocompact.
  - All provider errors -> HTTP 500 invalid_request_error; Claude Code retry logic needs 429 rate_limit_error / 529 overloaded_error / 413 / context-overflow mapping.
- No /v1/messages/count_tokens.
- /v1/models is OpenAI-shaped; Claude Code gateway discovery (CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY=1) expects Anthropic shape (data[].id, display_name, type:"model", has_more...). Verify against code.claude.com/docs/en/llm-gateway-protocol.md.
- Default port 11434 collides with Ollama.
- ReadTimeout 30s on server (large bodies over slow links).
- Claude Code sends model ids like claude-sonnet-4-6 / claude-haiku-...; resolveModel only maps shorthand aliases.

## Claude Code facts (code.claude.com/docs/en/llm-gateway-connect, env-vars)
- ANTHROPIC_BASE_URL; ANTHROPIC_AUTH_TOKEN -> Authorization Bearer; ANTHROPIC_API_KEY -> x-api-key (interactive approval prompt) -> set "" when using AUTH_TOKEN.
- Model mapping: ANTHROPIC_MODEL, ANTHROPIC_DEFAULT_OPUS/SONNET/HAIKU_MODEL (+ _NAME, _DESCRIPTION, _SUPPORTED_CAPABILITIES e.g. effort,thinking), CLAUDE_CODE_SUBAGENT_MODEL, ANTHROPIC_CUSTOM_MODEL_OPTION.
- Compat: CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1, CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1, CLAUDE_CODE_MAX_CONTEXT_TOKENS, CLAUDE_CODE_AUTO_COMPACT_WINDOW (>=100000), CLAUDE_CODE_MAX_OUTPUT_TOKENS, CLAUDE_CODE_ALWAYS_ENABLE_EFFORT, CLAUDE_CODE_GATEWAY_HINT_HEADERS (x-claude-code-request-class, x-claude-code-compaction), API_TIMEOUT_MS.
- settings.json env overrides shell env (warn the user if ~/.claude/settings.json sets ANTHROPIC_*).
- `ollama launch claude [--model M] [--yes] -- <claude args>`; manual equivalent: ANTHROPIC_AUTH_TOKEN=ollama ANTHROPIC_API_KEY="" ANTHROPIC_BASE_URL=http://localhost:11434 claude --model X.

## Proposal (phases)
P1 `pando launch claude [--model] [--small-model] [--opus/--sonnet/--haiku] [--yes] [--port] -- args`:
  - Reuse a running proxy (instanceregistry ModeProxy) or start an embedded one on 127.0.0.1 random port with a random per-launch token; exec `claude` as child with env injected; stop proxy on exit; forward signals/exit code.
  - Interactive model picker (huh/bubbletea) over configured models when no --model; remember last choice in config (`llmProxy.claudeCode` block: opus/sonnet/haiku/subagent mapping).
  - Env: ANTHROPIC_BASE_URL, ANTHROPIC_AUTH_TOKEN=<token>, ANTHROPIC_API_KEY="", ANTHROPIC_DEFAULT_{OPUS,SONNET,HAIKU}_MODEL(+_NAME/_SUPPORTED_CAPABILITIES from model caps), CLAUDE_CODE_SUBAGENT_MODEL, CLAUDE_CODE_MAX_CONTEXT_TOKENS/AUTO_COMPACT_WINDOW from model ContextWindow, CLAUDE_CODE_MAX_OUTPUT_TOKENS, DISABLE_EXPERIMENTAL_BETAS for non-Anthropic upstreams, DISABLE_NONESSENTIAL_TRAFFIC, ENABLE_GATEWAY_MODEL_DISCOVERY=1.
  - `--print-env` / `--config` (write env to a shell snippet or .claude/settings.local.json) for manual use; detect conflicting ANTHROPIC_* in ~/.claude/settings.json.
  - Generic: also `pando launch codex|opencode|...` via OpenAI-compatible endpoint later.
P2 Anthropic passthrough: when resolved account is Anthropic API key (or Bedrock/Vertex Claude, Copilot /v1/messages), forward the raw request body (model rewritten, auth replaced, anthropic-beta filtered per upstream) and stream bytes back. Full fidelity: cache_control, thinking signatures, server tools, context_management, count_tokens.
P3 Translation fidelity for non-Anthropic upstreams: thinking in/out (reasoning effort mapping, reasoning blocks as thinking with signature carrying provider replay data), streaming tool input deltas, ping keepalive, usage incl. cache tokens and input_tokens in message_start, tool_choice, stop_sequences, image tool_results, error mapping (429/529/413/400 context overflow -> Anthropic error types), count_tokens (provider native or estimator), cache_control mapped to provider caching where supported (OpenRouter, Bedrock, Gemini implicit).
P4 /v1/models Anthropic shape when anthropic-version header present (gateway discovery), model alias mapping claude-*-* -> configured tier mapping, x-claude-code-request-class hint routing (background -> small model).
P5 Ops: change default port (avoid 11434), ReadTimeout, per-launch token, request log/cost accounting into Pando savings/stats, docs/llm-proxy.md.

Status: P1, P2, P4, P5 implemented 2026-12-27 (see pando/changes/llm-proxy-claude-code-launch.md); P3 pending.
