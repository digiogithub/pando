---
created_at: 2026-12-29T10:39:56.799946874Z
updated_at: 2026-12-29T10:39:56.799946874Z
tags:
    - llm-proxy
    - codex
    - opencode
    - usage
---
# LLM proxy: usage ledger, /v1/responses, `pando launch codex|opencode` (2026-12-29)

Follows [[pando/changes/llm-proxy-keepalive-effort-reuse-automode.md]] (v1.28.2). User chose backlog items 2,3,1,4,7 (agentd #7238).

## Usage and cost ledger
- `internal/llmproxy/usage.go`: `UsageRecord` (endpoint, route passthrough|translated, model, provider, stream, Claude Code request class + session id, status, input/output/cache read/creation tokens, cost USD, duration). Per-request `usageMeter` carried in the request context (`startUsage`, `meterFrom`); `finish()` appends synchronously (mutex, small append, all errors swallowed) to `GlobalConfigDir()/llm-proxy/usage.jsonl` (rotates to `.1` at 8 MB; nothing written when the config dir does not exist — keeps tests clean). Chose global config dir because the default data dir `.pando` is per project and often absent.
- Passthrough: `forwardAnthropic` sniffs relayed bytes (`observe`: SSE message_start/message_delta usage, split-line safe; JSON body up to 4 MB) and Bedrock decoded events (`observeEvent`); count_tokens not metered. Translated messages/chat/responses set usage from provider events. Cost: `usageCost` from model list prices (cached input price for cache reads; cache writes at input price).
- `SummarizeUsage(since)` per model; CLI `pando llm-proxy usage [--since 30d|36h|2026-12-01] [--json]` (`cmd/llm_proxy_usage.go`, `parseSince`).

## Bug fixed
- Chat completions final stream chunk sent `delta:{"role":"","content":null}`; opencode (AI SDK) rejected it ("expected \"assistant\""). `openAIChatMessage` Role/Content now `omitempty` (`internal/llmproxy/convert.go`).

## POST /v1/responses (Codex)
- Codex CLI 0.180 refuses `wire_api="chat"` ("no longer supported"), so `internal/llmproxy/handlers_responses.go` translates the Responses API: input string or items (developer/system -> system prompt, user input_text/input_image, assistant output_text, function_call/custom_tool_call, *_output; reasoning skipped), tools `function`, `custom` (exposed as function with `input` string), `namespace` (flattened `<ns>__<tool>`, mapped back to name+namespace in output items); hosted tools skipped; `tool_choice:"none"`, `max_output_tokens`, `reasoning.effort` (closestEffort). Streaming events: response.created/in_progress, output_item.added/done, content_part.added/done, output_text.delta/done, function_call_arguments.delta/done, response.completed with usage (input includes cached, cached_tokens detail), response.failed. Non-stream JSON response object.
- Captured real Codex request shape: tools exec_command, write_stdin, namespaces message_user/multi_agent_v1/goals, web_search; headers x-codex-*, session-id.

## pando launch codex | opencode
- `cmd/launch.go` generalised: `launchAgent{name, display, installHint, env, args, warnings}`, `runLaunch`/`launchWith`, shared `addLaunchFlags` (claude adds opus/subagent/no-passthrough). `claudeAgent`, `codexAgent` (`cmd/launch_codex.go`: `-c model_provider="pando"`, `model_providers.pando.{name,base_url=<proxy>/v1,env_key="PANDO_PROXY_TOKEN",wire_api="responses"}`, `model`, `model_context_window`; env PANDO_PROXY_TOKEN), `openCodeAgent` (`cmd/launch_opencode.go`: OPENCODE_CONFIG_CONTENT with provider "pando" npm `@ai-sdk/openai-compatible`, options baseURL/apiKey, models with limit/tool_call/reasoning/attachment, `model`/`small_model` = `pando/<id>`). Verified opencode 1.19.6 binary has OPENCODE_CONFIG_CONTENT and uses @ai-sdk/openai-compatible (a web docs summary claiming a `providers`/`package` schema was wrong).
- `--print-env` for codex also prints the `codex -c ...` command (`shellQuote` from cmd/cronjob.go).

## Verification
- Tests: usage_test.go (SSE split/JSON sniff, cost, passthrough lands in ledger), responses_test.go (input/tools conversion, namespace + custom mapping, stream events/usage), cmd tests (TestOpenCodeLaunchEnv, TestCodexLaunchArgs, TestParseSince).
- Live (2026-12-29, Copilot gpt-6.2-astra): `opencode run` through proxy ran bash (`oc-ok`); `pando launch opencode ... -- run` -> `launch-oc-ok`; `codex exec` with responses provider -> `cx-ok`; `pando launch codex ... -- exec --skip-git-repo-check` -> `launch-cx-ok`; `pando llm-proxy usage --since 1h` showed rows and cost. Codex prints "Model metadata ... not found" (fallback metadata) — acceptable; could be addressed with model_catalog_json later.
- Note: user's title/summarizer model copilot.gpt-6-luna returns 400 model_not_supported on the Copilot Business account.
