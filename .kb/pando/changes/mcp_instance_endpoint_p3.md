---
created_at: 2026-12-30T20:06:06.700470438Z
updated_at: 2026-12-30T20:06:06.700470438Z
---
# In-instance MCP endpoint /api/v1/mcp with LSP (PANDO-EP-0024 P3, PANDO-US-0139)

Date: 2026-12-30. Plan: [[pando/plans/mcp_tool_host_lightweight_agents.md]]. Previous: [[pando/changes/mcp_server_permissions_elicitation_p2.md]].

## What changed
- `internal/api/mcp_endpoint.go` (new): `MCPPath = "/api/v1/mcp"`, `mcpEndpoint` builds the handler once on first request (tool list connects to every configured MCP server, so not at start-up); nil handler gives 503. `registerMCPEndpoint` mounts it when `ServerConfig.MCPHandler` is set.
- `internal/api/server.go`: `ServerConfig.MCPHandler func(*app.App) http.Handler`; `hasValidToken` accepts `Authorization: Bearer <token>` on MCPPath only (X-Pando-Token/?token as before).
- `internal/mesnada/server`: `Config.HandlerOnly` (no listener/UI mux), `Server.MCPHandler()`, `Peer.ElicitationDeclared()`.
- `cmd/mcp_server_instance.go` (new): `instanceMCPHandler(ctx, host)` builds tools with `buildMCPTools(ctx, app, withLSP=true)` (adds `diagnostics` with the app as LSP provider), policy with `instance=true`, binder, HandlerOnly mesnada server. Wired into `cmd/serve.go`, `cmd/app.go`, `cmd/desktop.go` (`MCPHandler: instanceMCPHandler(ctx, host)`).
- `cmd/mcp_server_permissions.go`: `instance` mode: `ask` + client without elicitation registers no handler, so requests go to Pando's UI subscribers; `auto` registers a per-session handler approving everything except NeverAutoApprove (never global auto-approve in an app); ask_user_question left to the UI for such clients.
- Bug fixed during live test: `bindSession` held `session.mu` while calling `binder.Bind`, which calls back `peer.ElicitationDeclared()` => deadlock on initialize. Now a separate `bindMu` serialises binding and `mu` only guards fields; regression covered in `elicitation_test.go` (peerBinder calls peer methods in Bind).
- Drift test: diagnostics no longer excluded (constructor present in mcp_server.go). Docs: `docs/mcp-server.md` "Inside a running Pando".

## Verification
- Tests: `internal/api/mcp_endpoint_test.go` (lazy once, nil 503, bearer only on MCP path), `cmd` `TestMCPPermissionPolicyInstance` (UI grant reaches the request; auto approves bound session, not NeverAutoApprove), race on mesnada server and cmd.
- Live `pando serve --port 18977` in /tmp/p1proj: no auth 401; initialize with Bearer returned `_meta.pando/sessionId` and `X-Pando-Session` header; tools/list 70 tools incl. diagnostics and session_history; diagnostics answered (no LSP running yet in empty dir); `fetch` without elicitation showed up in `GET /api/v1/sessions/{id}/pending`, granted via `POST /api/v1/permissions/respond`, then returned example.com content.
