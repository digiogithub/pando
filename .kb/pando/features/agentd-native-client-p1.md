---
created_at: 2026-12-25T07:13:40.933690205Z
updated_at: 2026-12-25T07:13:40.933690205Z
---
# agentd native client P1 (2026-12-25)

Builds on [[pando/analysis/agentd-native-messaging.md]] (P1 of the plan). Implemented in an agent worktree (agent-a1bbcc6c06f2dd666), uncommitted; ported and verified from a stopped earlier attempt.

## What
- `internal/agentd` (new): NDJSON client of the agentd daemon socket. One connection per call (like agentd's own MCP server), ctx + 10s default timeout, 8 MiB line cap, `RemoteError{Op,Msg,Code}`. Socket path resolved like agentd `internal/config/paths.go` ($AGENTD_SOCKET | $XDG_RUNTIME_DIR/agentd/agentd.sock | /tmp/agentd-$UID/agentd.sock). Auth from AGENTD_ID/AGENTD_TOKEN. Ops mirrored from agentd `internal/proto/{proto.go,task.go}`: ping, info (features), whoami, ls, peers, send (incl. kind question = ask), inbox, read, reply, tasks_set, task_update. Args send exactly the upstream fields (daemon uses DisallowUnknownFields). `Self()` caches whoami identity; `SetAuth()` resets it (for P2 external_register token). `FeatureExternal = "external"` constant for P2 feature detection. `IsMCPServer(cmd,args)` + `CoveredByNative(tool)`.
- `internal/llm/tools/agentd.go` (new): tools `send_message{to,message,subject?}`, `list_agents`, `read_inbox{all?,id?}`, `reply_message{id,message}`, `agentd_ask{question,options?,task?}`, `agentd_tasks_set{tasks}`, `agentd_task_update{id,status?,note?}`. send/reply go through permission.RequestWithContext (Action "send"); others never prompt. Bodies framed `<untrusted-peer-message ...>` with escaping so a body cannot close the frame. Names added to builtin_names.go.
- `internal/llm/agent/agentd_tools.go` (new): `AgentdTools()` active only when AGENTD_TOKEN set and `config.AgentdEnabled()`; shared process client (one peer per Pando). Registered in CoderAgentTools and CoderAgentToolsWithMesnada only.
- Duplicate-tool decision: tool-level filtering, not whole-server. While native tools are active, the 8 agentd MCP tools duplicated by native ones (agentd_peers/send/ask/inbox/read/reply/tasks_set/task_update) are hidden in ACP session MCP (session_mcp.go), direct MCP discovery (mcp-tools.go getToolDescriptors), gateway favorites and tool_search catalog sync (tool_discovery.go). agentd_claim/queue/view/team/lease stay. Legacy gateway catalog/call-proxy path (toolDiscovery disabled) not filtered.
- Config: `agentd.enabled` (TOML `[Agentd] Enabled`, default true) + env `PANDO_DISABLE_AGENTD=1`. config.go, cmd/schema, pando-schema.json regenerated (`go run ./cmd/schema`), docs/configuration.md, docs/agentd.md (new "Native messaging tools" section; P0 text kept).

## Verification
go build ./...; go vet on touched packages; go test ./internal/agentd ./internal/config ./internal/llm/... ./cmd/... all pass. Fake unix-socket daemon decodes args strictly with upstream shapes; in-process MCP server test for session filtering.

## Open for P2
agentd already ships `external_register/unregister/external_status/session_delivery` (proto/external.go, feature `external`). P2: subscribe client (mail.queued), external_register for hand-started Pando, session_delivery "self" to avoid double delivery, idle injection into TUI/WebUI/ACP, re-register on daemon epoch change.
