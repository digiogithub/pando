---
created_at: 2026-12-25T08:18:56.902815469Z
updated_at: 2026-12-25T08:18:56.902815469Z
tags:
    - change
    - agentd
    - mcp-gateway
---
# agentd: hide duplicated agentd MCP tools on the legacy gateway path (2026-12-25)

## What
While Pando's native agentd tools are active (`agentd.IsPeer() && config.AgentdEnabled()`, `nativeAgentdActive()`), the 8 tools of agentd's own MCP server that duplicate them (agentd_peers, agentd_send, agentd_ask, agentd_inbox, agentd_read, agentd_reply, agentd_tasks_set, agentd_task_update) were already hidden from ACP session servers, direct MCP discovery, gateway favorites and the tool_search catalog. The legacy gateway path (`mcp_query_catalog` / `mcp_call_tool`, used when `toolDiscovery.enabled` is false) still exposed them. Now it does not: the catalog skips them (page and total), and calls (proxy or `Gateway.CallTool`, which also backs the tool_search remote executor) fail with an error naming the native tool to call instead.

## How
- `internal/mcpgateway/hidden_tools.go` (new): `HiddenTool{ServerName, ToolName, Reason}`, `SetHiddenToolsHook(func() []HiddenTool)`, `hiddenTools()`, `hiddenToolError()`. Hook pattern like `SetSessionXcodeBridgeHook` (mcpgateway cannot import agent).
- `internal/mcpgateway/registry.go`: `listCatalogExcluding` takes `hidden []HiddenTool` and adds `NOT (server_name = ? AND tool_name = ?)` per hidden tool.
- `internal/mcpgateway/proxy_tools.go`: catalog query passes `hiddenTools()`.
- `internal/mcpgateway/gateway.go`: `CallTool` refuses hidden tools.
- `internal/agentd/mcp.go`: `NativeToolFor(tool)` and `CoveredMCPTools()` (sorted).
- `internal/llm/agent/agentd_tools.go`: `init()` installs `agentdHiddenGatewayTools`, built on `hideConfiguredAgentdMCPTool` (same predicate as the other paths).
- `docs/agentd.md`: removed the "legacy path is not filtered" caveat.

## Verification
New tests: `internal/mcpgateway/hidden_tools_test.go` (TestHiddenToolsAreNeitherListedNorCallable), `internal/agentd/mcp_test.go` (TestNativeToolForAndCoveredMCPTools), `TestAgentdHiddenGatewayTools` in `internal/llm/agent/agentd_tools_test.go`. `go build ./...`, `go vet` on touched packages, `go test ./internal/llm/... ./internal/agentd/... ./internal/mcpgateway/... ./internal/mcpclient/... ./cmd/...` all pass.

Related: [[pando/features/agentd-native-messaging]]
