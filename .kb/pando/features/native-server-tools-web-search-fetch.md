---
created_at: 2026-12-23T20:47:13.528078506Z
updated_at: 2026-12-23T20:47:13.528078506Z
tags:
    - feature
---
# Provider-native web tools (nativeServerTools) — 2026-12-23

Review item /tmp/pando-review/02-advanced-tools.md P1 #9. Uncommitted (jj working copy).

## Config
- `internal/config/native_server_tools.go`: `NativeServerTools{WebSearch, WebFetch, MaxUses, AllowedDomains, BlockedDomains}`, default off; `ResolveNativeServerTools` (agent block replaces global), `NativeServerToolsForAgent`.
- Fields `Config.NativeServerTools` and `Agent.NativeServerTools` (UpdateAgent preserves it); agui_profiles_test field list updated.

## Models
- `AnthropicCapabilities.WebSearchToolType/WebFetchToolType`: 4.6+ → web_search_20260318/web_fetch_20260318; 4.0-4.5 → web_search_20250305/web_fetch_20250910; else "". Source: platform docs web-search-tool / web-fetch-tool + claude-api skill.

## Anthropic provider (`internal/llm/provider/anthropic_server_tools.go`)
- Tool defs appended after client tools via `param.Override` (SDK v1.4.0 lacks types). Dynamic versions sent with `allowed_callers:["direct"]` (no code-exec container plumbing, ZDR-eligible). Fetch gets citations enabled. Not on Bedrock.
- `rawTurnRecorder` rebuilds exact block JSON from raw SSE events (SDK accumulator drops unknown fields). Non-stream uses block.RawJSON().
- Turns with server blocks: `withServerTurn` stores full raw content in `thinkingPayload.Raw` on calls[0].ThoughtSignature; server_tool_use become ToolCalls with Type `server_tool_use` (`ServerToolCallType`), result-only turns get a carrier call `<id>#result`.
- Replay (`rawReplay`, classic + beta): verbatim blocks; thinking per replay mode/model; unanswered server_tool_use kept only on the last assistant turn; unmatched results dropped; tool_results for server ids skipped; no "Continue." on pause_turn resume. Native off → plain text fallback.
- Usage: `TokenUsage.WebSearchRequests/WebFetchRequests` from usage.server_tool_use; `ServerToolCost` = $0.01/search, added in agent TrackUsage.

## OpenAI
- Responses path: `{"type":"web_search"}` + filters + top-level max_tool_calls; web_search_call items → server ToolCalls, counted; not replayed. Chat Completions: unsupported, skipped.
- isReplayableToolCall excludes server calls; openai chat / gemini converters skip server calls and their results.

## Agent
- `withoutNativeDuplicateTools` (tools.go) hides brave/exa/perplexity when native search is active for an Anthropic model (decision: hide, keep `fetch`).
- Server calls filtered from execution (`provider.ClientToolCalls`), `publishServerToolResults` emits non-persisted result events with summaries; hasPendingToolCalls ignores server calls.

## Verification
`go test ./internal/llm/provider/... ./internal/llm/models/... ./internal/config/... ./internal/llm/agent/` all ok; vet clean. New tests: anthropic_server_tools_test.go (request by model/flag, send/stream parsing with doc fixtures, replay round trip, deferred result, pause/orphan, web_fetch recorder, OpenAI Responses), caps test, config resolve test, agent filter test.

## Gaps
- No dynamic filtering (would need container id plumbing). No user_location setting. Server result is not persisted as a tool result (UI after reload shows the call without result). Raw payloads (fetched documents) stored in ThoughtSignature can be large. OpenAI web search cost approximated at $0.01. Settings UI (TUI/WebUI) not exposed.
