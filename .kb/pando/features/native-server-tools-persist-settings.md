---
created_at: 2026-12-23T22:56:26.688367431Z
updated_at: 2026-12-23T22:56:26.688367431Z
tags:
    - feature
---
# Native server tools: persisted results, settings, OpenAI hide logic (2026-12-23)

Follow-up to [[pando/features/native-server-tools-web-search-fetch.md]]. Uncommitted (jj working copy).

## 1. Server tool results persisted
- `provider.ServerToolResults(calls)` (anthropic_server_tools.go) builds one compact `message.ToolResult` per server call: Anthropic search hits (title + url), fetched url/title, or `<tool> error: <code>`; OpenAI `web_search_call` summarised from its action (query + sources, open_page url, find pattern). Marker `Metadata = {"server_tool":true}` (`ServerToolResultMetadata`, `IsServerToolResult`, `IsServerOnlyToolMessage`). Raw provider payload never stored there.
- Agent (`streamAndHandleEvents`, agent.go): `publishServerToolResults` (tool_parallel.go) now returns the results; they are stored in the role=tool message, first, before client results. A server-only turn gets its own tool message but returns nil toolResults, so the loop/pause_turn logic is unchanged (no extra request). Persist failure for server-only results only logs.
- Replay byte-exact: all converters already skip results whose id is a server call (anthropic classic+beta serverIDs, openai chat/responses `replayable`, copilot, gemini); empty tool messages are dropped. `resumesPausedTurn` ignores trailing server-only tool messages; `summaryNeedsContinuationPrompt` ignores them. `sanitizeToolCallHistory` now finds the real result instead of synthesising "Tool execution was interrupted".
- UIs: WebUI mapper, TUI `findToolResponse`, ACP history replay all pair role=tool results by tool_call_id, so reload shows the call closed.

## 2. Settings (default off)
- Config: `NormalizeNativeServerTools` (trim/lowercase/strip scheme, dedupe, MaxUses>=0, error if allowed+blocked), `UpdateNativeServerTools` (all-default clears the block), `GlobalNativeServerTools` (internal/config/native_server_tools.go).
- API: `GET/PUT /api/v1/config/native-server-tools` (internal/api/handlers_native_server_tools.go, route in routes.go). Body: webSearch, webFetch, maxUses, allowedDomains, blockedDomains; response adds agentOverrides. 400 when both domain lists.
- TUI: fields appended to the Tools section (`withNativeServerToolsFields`, `saveNativeServerTools` in internal/tui/page/settings_native_tools.go; prefix `nativeServerTools.`), with paid-tool/hide note.
- WebUI: `web-ui/src/components/settings/NativeServerToolsSettings.tsx`, mounted under the Tools page in SettingsView.tsx; explains provider billing and that Pando's web_search is hidden while on.

## 3. Hide logic covers OpenAI Responses
- `NativeWebSearchActiveFor(p Provider, agent)`: asks the client (`nativeWebSearchReporter`: anthropicClient = nativeTools().WebSearch; openaiClient = useResponses() && webSearch on; baseProvider/instrumentedProvider forward). Fallback `NativeWebSearchActive(agent, model)` now also true for OpenAI models that use the Responses API. Custom OpenAI base URL (Chat Completions) keeps Pando's web_search. `withoutNativeDuplicateTools` takes the provider.
- Owner rule kept: native tools only sent when explicitly enabled.

## Tests
provider/server_tool_results_test.go (persist, reload JSON, byte-exact anthropic classic+beta, pause_turn, openai skip, error + OpenAI summaries); agent/server_tool_results_test.go (end-to-end loop: stored results, no extra request, sanitize, continuation); agent/native_server_tools_test.go (OpenAI hide incl. custom vs official endpoint); api/handlers_native_server_tools_test.go (round trip, file persisted, validation, clear); message/server_tool_result_test.go; tui/page/settings_native_tools_test.go. `go test ./internal/llm/... ./internal/config/... ./internal/api/... ./internal/message/... ./internal/tui/... ./internal/mesnada/acp/...` ok; vet clean; `go build ./...` ok; `bun run typecheck` ok.
