---
created_at: 2026-12-30T19:53:15.844584471Z
updated_at: 2026-12-30T19:53:15.844584471Z
---
# mcp-server: MCP clients bound to Pando sessions (PANDO-EP-0024 P1, PANDO-US-0137)

Date: 2026-12-30. Plan: [[pando/plans/mcp_tool_host_lightweight_agents.md]]. Previous: [[pando/changes/mcp_server_profiles_catalog_drift_p0.md]].

## What changed
- `internal/mesnada/server/session_binding.go` (new): `SessionBinder` interface (`Bind(ctx, requested, client)`, `Record(ctx, pandoSessionID, ToolCallRecord)`), `PandoSessionHeader = "X-Pando-Session"`, `bindSession` (once per MCP session; requested must exist; switching mid-connection refused), `toolSessionID`, `recordToolCall` (uses `context.WithoutCancel`).
- `internal/mesnada/server/server.go`: `Session.PandoSessionID/clientName`; `Config.SessionBinder`, `Config.StdioSessionID`; `handleInitialize(ctx, session, req)` binds and returns `result._meta["pando/sessionId"]`; `handleMCP` reads `X-Pando-Session` into ctx and echoes the bound id; `handleToolsCall` binds lazily (clients skipping initialize), records every call; `withToolContext` puts the Pando session id in `SessionIDContextKey`; `cleanupSession` also closes the browser opened under the Pando id. Without a binder (embedded app server) behaviour is unchanged.
- `cmd/mcp_server_session.go` (new): `mcpSessionBinder` over `app.Sessions`/`app.Messages`; new session titled `MCP: <clientInfo.name>`; records an assistant message (ToolCall + Finish tool_use) and a tool message (ToolResult).
- `cmd/mcp_server.go`: `--session <id>` for stdio (validated at start), binder passed to both transports; exposes `agent.ExternalSessionTools(appSvc.SkillManager)`.
- `internal/llm/agent/skill_tool.go`: `ExternalSessionTools` = session_history, TodoWrite, skill (when model-invocable skills exist), skill_propose.
- Drift test updated (session tools exposed via helper); mesnada_await/note/swarm stay excluded: they depend on Pando's agent loop. `session_history` added to the readonly profile.
- Docs: `docs/mcp-server.md` "Sessions" section.

## Verification
- `internal/mesnada/server/session_binding_test.go`: new session per client + `_meta` + header + tool sees Pando id + call recorded; requested session, lazy bind without initialize, switch refused, unknown refused; no binder keeps MCP id.
- `go test ./cmd/ ./internal/mesnada/... ./internal/llm/agent/` ok; vet ok.
- Live stdio (`-c /tmp/p1proj`): initialize returned `_meta.pando/sessionId`; `TodoWrite` call then `session_history` query found the recorded tool call and result in that session. (Note: the todo tool's name is `TodoWrite`.)
- Not checked: sessions table directly (multi-writer DB not readable by stock sqlite3); UI rendering of recorded calls.
