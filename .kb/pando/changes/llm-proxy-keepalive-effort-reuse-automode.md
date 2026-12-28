---
created_at: 2026-12-28T16:29:16.487632286Z
updated_at: 2026-12-28T16:29:16.487632286Z
tags:
    - llm-proxy
    - claude-code
    - auto-mode
    - dependabot
---
# LLM proxy: ping keepalive, reasoning effort, launch --reuse, small-model default, auto-mode safeguards (2026-12-28)

Follows [[pando/changes/llm-proxy-translation-fidelity-bedrock.md]] (released v1.28.1) and [[pando/analysis/llm-proxy-claude-code-launch-2026-12-27.md]]. User chose "all, including auto-mode billing" (agentd #7009).

## Changes
- Ping keepalive: `internal/llmproxy/messages_stream.go` — `streamPingInterval` (10s var), stream loop is now a select over provider events and a ticker emitting SSE `ping` events, so Claude Code's idle watchdog does not cut silent reasoning on translated providers.
- Reasoning effort: `handlers_messages.go` request gains `OutputConfig`; `convert_messages.go` adds `requestedEffort` (output_config.effort, else thinking enabled budget: <4096 low, <16384 medium, else high; disabled/absent = provider default), `closestEffort` (falls to nearest lower level the model accepts via `models.NormalizeReasoningEffort`), `reasoningEffortOptions` (OpenAI/local, Copilot, Anthropic own options; others `provider.ReasoningEffortOptions`). Passed as extra options to `provider.NewProviderFromAccount`.
- Auto mode server-side review (https://code.claude.com/docs/en/auto-mode-classifier-billing): `passthrough.go` `safeguardsBeta = "dangerous-tool-use-2026-09-03"`; `rewriteModel(body, model, dropSafeguards)` deletes the `safeguards` body field when the filtered betas lack the beta (Copilot, Ollama), since one without the other can 400. Anthropic and Bedrock passthrough already forward both (Bedrock moves betas into `anthropic_beta`). Translated providers ignore both. Copilot Claude and non-Claude models stay "not eligible": Claude Code falls back to its own billed classifier until 2027-02-16, then asks/denies. Verified live: Claude Code printed the not-eligible notice (expected) and ran fine through Copilot.
- `cmd/launch.go`: `--reuse` (use a running `pando llm-proxy` on --port, default 11435, with --api-key, default "pando"); automatic when --port names a running Pando proxy (`runningPandoProxy`: GET /health with status ok + providers field). Embedded proxy start moved to `startEmbeddedProxy`.
- Small model default: `pickSmallModel` + `modelFamily` + `smallModelMarkers` (claude: haiku; gemini: flash-lite, flash; gpt: mini, nano; generic list), same provider only, excludes embed/image/tts/audio/realtime/transcribe/search, "gemini" hidden before matching "mini"; cheaper known price, then larger ID wins. Order: same-family pick > title/summarizer model on same provider > any pick > title/summarizer model > main. Verified: main copilot.claude-sonnet-5.6 gives HAIKU copilot.claude-haiku-5.5.
- examples/copilotkit: zod 4 override broke the page (500, `Cannot read properties of undefined (reading 'call')` in @copilotkit/a2ui-renderer) because a2ui-renderer 1.93.x pins @a2ui/web_core 0.15.0 and both need zod 3. Restored nested overrides `@a2ui/web_core` and `@copilotkit/a2ui-renderer` -> zod ^3 (installs 3.25.76); undici 6.29.2 and @fastify/busboy 3.2.7 fixes kept. zod 3 has no patch for GHSA-mrhx-c7xc-m3w5 (<4.6.6), so `npm audit` reports it; README "Dependency note: zod" explains. Verified: next dev page 200 with agui-serve (coder agent) running.
- Docs: docs/llm-proxy.md (flags table --small-model/--reuse, effort + ping in translation list, new "Auto mode server-side review" section, standalone --reuse example).

## Tests
- `TestStreamSendsPingWhileUpstreamIsSilent`, `TestRewriteModelDropsSafeguardsOnlyWithoutItsBeta`, `TestRequestedEffortMapsThinkingToModelLevels` (internal/llmproxy/messages_translate_test.go); `TestPickSmallModelPrefersSameProviderFamily`, `TestRunningPandoProxyDetectsHealth` (cmd/launch_test.go).
- go build ./..., go vet, full `go test ./...` exit 0. Live: `pando launch claude --reuse --port 11499 --model copilot.gpt-6.2-astra` tool loop OK ("reuse-ok"); Claude via Copilot with `--permission-mode auto` OK ("auto-ok").
