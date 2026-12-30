---
created_at: 2026-12-30T20:09:24.128487751Z
updated_at: 2026-12-30T20:09:24.128487751Z
---
# MCP compact meta-tool mode and `pando mcp config` (PANDO-EP-0024 P4, PANDO-US-0140)

Date: 2026-12-30. Plan: [[pando/plans/mcp_tool_host_lightweight_agents.md]]. Previous: [[pando/changes/mcp_instance_endpoint_p3.md]].

## What changed
- `internal/mesnada/server/compact.go` (new): compact mode serves `search_tools {query,limit,offset}` (rank: query word in name 3, in description 1; empty query pages all; one-line summaries), `describe_tool {name}` (description + JSON schema), `call_tool {name, arguments}` (unwrapped into the normal tools/call path: binding, permissions, recording under the real tool name; search/describe are not recorded). `Config.Compact`; per-request HTTP override header `X-Pando-Tools: compact|full` (`compactFor(ctx)`). Direct calls to real tool names still work in compact mode.
- `server.go`: tools/list returns `metaToolDefinitions()` in compact mode; handleToolsCall unwraps meta tools.
- `internal/config/config.go`: `MCPServerConfig.Compact`. `cmd/mcp_server.go`: `--compact`; passed to stdio and HTTP servers. `cmd/mcp_server_instance.go`: in-instance endpoint honours it too.
- `cmd/mcp_config.go` (new): `pando mcp config --client claude|codex|opencode|generic [--url URL] [--profile] [--permissions] [--compact] [--file-tools-write] [--system-exec] [--name]`. Stdio snippets launch `pando mcp-server --no-http ...`; `--url` snippets point at `<url>/api/v1/mcp` with `Authorization: Bearer ${PANDO_TOKEN}` (opencode `{env:PANDO_TOKEN}`, codex `bearer_token_env_var = "PANDO_TOKEN"`); the token is never printed; stdio-only flags with --url are refused.
- Docs: `docs/mcp-server.md` (Compact mode, Client configuration), README docs table (mcp-server.md, llm-proxy.md).

## Verification
- `internal/mesnada/server/compact_test.go`: 61-tool catalog, compact list = 3 tools < 2.5 KB and >10x smaller than full; search hit, paging text, describe has schema, call_tool runs and is recorded as the real tool only, unknown inner tool errors; header turns compact on per request.
- `cmd/mcp_config_test.go`: claude stdio args, generic http url/headers, opencode local, codex http, unknown client, stdio flags with --url refused.
- Live stdio `--compact` in /tmp/p1proj: tools/list 1102 bytes with the 3 meta-tools; `search_tools "knowledge base search"` ranked hybrid_search_remembrances/kb_search_documents; `call_tool` TodoWrite ran.
- Not verified: the Codex HTTP keys (`url`, `bearer_token_env_var`, `http_headers`) against a live Codex; real clients' elicitation UIs.
