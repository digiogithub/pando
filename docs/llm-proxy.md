# LLM proxy and `pando launch`

Pando can expose every provider you configured (Anthropic, GitHub Copilot,
OpenAI, Gemini, Vertex AI, Bedrock, OpenRouter, Ollama, llama.cpp,
OpenAI-compatible gateways...) through one local HTTP endpoint that speaks both
the OpenAI (Chat Completions and Responses) and the Anthropic APIs.

## Launch Claude Code

```bash
pando launch claude                       # interactive model picker
pando launch claude --model copilot.claude-sonnet-4.5 --yes
pando launch claude --model anthropic.claude-sonnet-4-6 -- -p "explain this repo"
```

`pando launch claude` starts an embedded proxy on `127.0.0.1` (free port, one-off
token), runs `claude` with the environment below and stops the proxy when Claude
Code exits (its exit code is preserved). Arguments after `--` go to Claude Code.

| Flag | Meaning |
|------|---------|
| `--model` | Main model: session default and Sonnet tier. Default: picker preselecting Pando's coder model (`--yes` takes the coder model without asking). |
| `--opus-model` | Opus tier (default `--model`). |
| `--small-model` | Haiku tier, used by Claude Code for background work. Default: a small model of the main model's family on the same provider (Sonnet to Haiku, Gemini Pro to Flash, GPT to mini), else Pando's title/summarizer model when it is on that provider, else another small model there, else the title/summarizer model, else `--model`. |
| `--subagent-model` | `CLAUDE_CODE_SUBAGENT_MODEL` (unset by default). |
| `--port` | Proxy port (0 = free port). |
| `--no-passthrough` | Translate every request (see below). |
| `--print-env` | Print `export` lines for a separately running `pando llm-proxy` (`--port`, `--api-key`) and exit. |
| `--reuse` | Use a `pando llm-proxy` already running on `--port` (default 11435) with `--api-key` instead of starting one. Automatic when `--port` names a running Pando proxy (detected through `GET /health`). That proxy's own `--no-passthrough` applies, and it does not know the launch's tier aliases. |

Environment given to Claude Code:

- `ANTHROPIC_BASE_URL`, `ANTHROPIC_AUTH_TOKEN` (proxy token), `ANTHROPIC_API_KEY=""`
  (an inherited key would trigger Claude Code's key-approval prompt).
- `ANTHROPIC_MODEL`, `ANTHROPIC_DEFAULT_{OPUS,SONNET,HAIKU}_MODEL` with `_NAME`,
  `_DESCRIPTION` and `_SUPPORTED_CAPABILITIES` (`effort,thinking` for reasoning models).
- `CLAUDE_CODE_MAX_CONTEXT_TOKENS` / `CLAUDE_CODE_AUTO_COMPACT_WINDOW` from the
  model's context window (Claude Code assumes 1M for ids it does not know),
  `CLAUDE_CODE_MAX_OUTPUT_TOKENS`, `CLAUDE_CODE_ALWAYS_ENABLE_EFFORT=1` for reasoning models.
- `CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY=1`: `/model` lists the proxy's
  models whose id contains `claude` or `anthropic` (Claude Code's own filter).
- `CLAUDE_CODE_GATEWAY_HINT_HEADERS=1`: requests carry
  `x-claude-code-request-class`, which the proxy uses to mark only main
  conversation turns as user-initiated on Copilot (premium requests).
- `CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1` unless the main model goes to the
  Anthropic API directly (Copilot, Ollama and translated providers reject
  pre-release betas and their body fields).

Claude Code settings files win over the process environment. The launcher warns
when `~/.claude/settings.json` (or `CLAUDE_CONFIG_DIR`), `.claude/settings.json`
or `.claude/settings.local.json` set `ANTHROPIC_*`, `CLAUDE_CODE_USE_*` or
`apiKeyHelper`.

## Launch Codex and opencode

```bash
pando launch codex --model copilot.gpt-5.2 --yes -- exec "explain this repo"
pando launch opencode --model ollama.qwen3-coder --yes -- run "explain this repo"
```

Both share the flags of `launch claude` (`--model`, `--small-model`, `--yes`,
`--port`, `--reuse`, `--api-key`, `--print-env`, `--debug`) and never touch
the tools' own config files:

- **Codex** gets a `pando` model provider through `-c` overrides
  (`model_provider`, `model_providers.pando.base_url=<proxy>/v1`,
  `wire_api="responses"`, `env_key="PANDO_PROXY_TOKEN"`, `model`,
  `model_context_window`) and the token in `PANDO_PROXY_TOKEN`. Codex only
  speaks the Responses API; the proxy serves `POST /v1/responses` (below).
  Codex warns that it has no metadata for Pando model ids; it then uses its
  fallback defaults.
- **opencode** gets `OPENCODE_CONFIG_CONTENT` with a `pando` provider
  (`@ai-sdk/openai-compatible`, `baseURL` `<proxy>/v1`, the token as
  `apiKey`, the picked models with context/output limits) and `model` /
  `small_model` set to `pando/<model id>`. opencode merges it over your config.

`--print-env` prints the variables; for Codex it also prints the `codex -c ...`
command line to run.

## Responses API (`POST /v1/responses`)

Translated to any Pando provider: `instructions` and developer/system
messages become the system prompt; user text and images, assistant text,
`function_call` / `function_call_output` and `custom_tool_call` items become
the conversation; `function` and `custom` tools are offered (tools inside a
`namespace` as `<namespace>__<tool>`, mapped back to `name` + `namespace` in
the output); `reasoning.effort` maps to the provider's effort;
`max_output_tokens` and `tool_choice: "none"` are honoured. Streaming emits
`response.created`, `response.output_item.added/done`,
`response.output_text.delta/done`, `response.function_call_arguments.delta/done`
and `response.completed` with usage (`response.failed` on errors). Reasoning
items, hosted tools (`web_search`, `file_search`...) and server-side state
(`store`, `previous_response_id`) are not supported.

## Usage and cost

Every model request the proxy serves (`/v1/messages`, `/v1/chat/completions`,
`/v1/responses`, native or translated) is appended to
`$XDG_CONFIG_HOME/pando/llm-proxy/usage.jsonl` (`~/.config/pando/...`, 8 MB
then rotated to `.1`) with model, provider, route, status, input/output/cache
tokens as the upstream reported them, Claude Code's request class and session
id, duration and a cost estimated from Pando's model prices (list prices, so
also for subscription providers such as Copilot; 0 when unknown).

```bash
pando llm-proxy usage              # last 30 days, per model
pando llm-proxy usage --since 7d
pando llm-proxy usage --since 2026-12-01 --json
```

## Native passthrough vs translation

`POST /v1/messages` is forwarded unchanged (only the model id, credential and
`anthropic-beta` list are rewritten; the JSON or SSE response is relayed byte
for byte, including `request-id`, `retry-after` and rate-limit headers) when the
resolved provider serves the Messages API natively:

| Provider | Upstream | Betas |
|----------|----------|-------|
| Anthropic (API key) | account `baseUrl` or `https://api.anthropic.com` | forwarded verbatim |
| GitHub Copilot, Claude models advertising `/v1/messages` | Copilot API host, Copilot token and editor headers | pinned to `interleaved-thinking-2025-05-14` |
| Ollama | account `baseUrl` root | dropped |
| Amazon Bedrock, Claude models | `bedrock-runtime.<region>` InvokeModel (or account `baseUrl`), Bedrock API key or SigV4 from the AWS credential chain | moved into the body as `anthropic_beta` |

This keeps prompt caching (`cache_control`), thinking blocks and signatures,
`context_management`, server tools, exact usage and `count_tokens` working.
For Bedrock the proxy moves the model into the URL (`/model/<id>/invoke` or
`invoke-with-response-stream`, inference profile prefix as in Pando's Bedrock
provider), sets `anthropic_version: bedrock-2023-05-31`, unwraps the AWS
event-stream into SSE and turns Bedrock errors into Anthropic error objects
(`ThrottlingException` becomes 429 `rate_limit_error`, unavailable or timed-out
models 529 `overloaded_error`). Vertex AI serves only Gemini in Pando, so it is
translated.

Every other provider goes through Pando's provider layer. The translation
keeps, as far as each provider allows:

- text, thinking (`thinking_delta` blocks, only when the request enables
  thinking; their signatures are empty) and tool calls, streamed as separate
  content blocks in arrival order (`input_json_delta` as the provider streams
  arguments, or in one piece at the end for providers that only report them
  then);
- usage: `message_start` carries an input estimate, `message_delta` the real
  input, output and cache read/creation tokens;
- `stop_sequences`, applied by the proxy (stop_reason `stop_sequence`);
- `tool_choice` `none` (tools removed) and `{"type":"tool"}` (only that tool
  offered); `any` cannot be forced and acts as `auto`;
- `role: "system"` entries inside `messages`, appended to the system prompt;
- images in user turns and inside `tool_result` blocks, and text documents;
- reasoning effort: `output_config.effort` (adaptive thinking) or, with
  `thinking.type: enabled`, the budget (under 4k tokens `low`, under 16k
  `medium`, larger `high`) becomes the provider's reasoning effort, clamped to
  the nearest lower level the model accepts; disabled or absent thinking keeps
  the provider default;
- `ping` events every 10 seconds while the stream is open, so Claude Code's
  idle watchdog does not cut a model that reasons for a long time silently.

Cache breakpoints, server tools and thinking signatures are lost on this path.
`--no-passthrough` (also on `pando llm-proxy`) forces translation.

`POST /v1/messages/count_tokens` is forwarded to the Anthropic API; for other
providers the proxy returns an estimate (about 4 bytes per token, images at a
flat rate).

Translated errors map to the status codes Claude Code retries on: 429
`rate_limit_error`, 529 `overloaded_error` (also for 502/503/504 and timeouts),
400 for over-long prompts, 401/403 for credentials.

## Auto mode server-side review

Claude Code's auto mode can ask the API to review risky tool calls server
side (see https://code.claude.com/docs/en/auto-mode-classifier-billing): the
request carries the `dangerous-tool-use-2026-09-03` beta together with a
`safeguards` body field, and the response returns `safeguard_results`.

- Anthropic API passthrough forwards both untouched and relays
  `safeguard_results`, the `system` array, `metadata` and error bodies as is.
- Bedrock passthrough moves the beta into `anthropic_beta` and keeps
  `safeguards` in the body (InvokeModel; Converse is not supported by the
  review).
- Upstreams that do not take the beta (Copilot, Ollama) get neither: the proxy
  drops `safeguards` with the beta, because one without the other can be
  refused with a 400. Translated providers ignore both.

Without the review Claude Code falls back to its own classifier requests
(billed as normal usage) and shows a notice that the session is not eligible.
That fallback ends on 2027-02-16; after it, auto mode in such sessions asks
before risky actions (or denies them in `-p`, SDK and background runs). Use an
Anthropic API key or Bedrock account for the main model to keep auto mode
reviewed server side through the proxy.

## Model ids

Requests accept registry ids (`copilot.claude-sonnet-4.5`), raw upstream ids
(`gpt-4o`) and aliases. With `pando launch claude`, an id that the registry does
not know but names a tier (`claude-haiku-4-5`) is served by the model chosen
for that tier.

`GET /v1/models` returns one list readable by OpenAI clients and by Claude
Code's gateway discovery (`id`, `display_name`, `description`, `type`).

## Standalone proxy

```bash
pando llm-proxy --port 11435 --api-key secret
eval "$(pando launch claude --model copilot.claude-sonnet-4.5 --print-env --port 11435 --api-key secret)"
claude
# or let launch set the environment and start Claude Code itself
pando launch claude --reuse --api-key secret --model copilot.claude-sonnet-4.5
```

The default port is 11435 (it was 11434 until v1.28, which is Ollama's port).
The proxy refuses connections from Pando's sandboxed commands; bind it to
localhost unless you set `--api-key`.
