# Pando as an MCP server

`pando mcp-server` exposes Pando's internal tools to external agents over MCP,
on stdio and on streamable HTTP (`/mcp`, bearer token; see
`ensureMCPHTTPToken` in `cmd/mcp_server.go`). It is meant for agents that do
not ship these tools themselves, from full coding agents to small agents with
no built-in tools at all.

```bash
pando mcp-server                          # stdio + HTTP
pando mcp-server --no-http                # stdio only
pando mcp-server --file-tools-write --system-exec --profile coder
pando mcp-server --profile readonly       # nothing that changes local state
pando mcp-server --profile research       # web, docs, KB and code search only
```

## Tool groups

Always on, when configured: cache and pagination, `image_crop`, fetch and
`web_search`, browser, desktop controller, Context7, Sourcegraph, Mesnada task
tools, remembrances (KB, `memory_search`/`memory_write`, events, code
intelligence including `code_find_references`, `kb_mark_outdated`) and the
tools declared by Lua filters.

Opt-in (flag or `[MCPServer]` in the config):

| Group | Flag | Config |
|---|---|---|
| `view`, `glob`, `grep`, `ls` | `--file-tools` | `FileTools.Enabled` |
| `write`, `edit`, `patch` | `--file-tools-write` | `FileTools.AllowWrite` |
| `bash` | `--system-exec` | `SystemExecution.Enabled` |
| connected MCP servers through the gateway | `--gateway-expose` | `GatewayExpose.Enabled` |
| `design_*` | `--design-tools` | `Design.Enabled` |
| evaluator tools | `--self-improvement` | `SelfImprovement.Enabled` |

## Profiles

`--profile` (or `[MCPServer] Profile`) narrows the list after the groups are
applied. A profile only removes tools; it never turns a group on.

- `coder` (default): every enabled tool.
- `readonly`: tools that only observe. File reading, desktop and browser
  observation, Mesnada task status, plus everything in `research`. Network
  lookups (`fetch`, `web_search`, `browser_navigate`) are included: they leave
  the machine but change nothing on it.
- `research`: web and documentation lookup, KB and code search.

The restricted profiles are allow-lists (`cmd/mcp_server_profiles.go`): new
tools, proxied MCP tools and Lua tools stay out of them until added there. An
unknown profile name stops the server at start-up.

## Tools the agent has and MCP does not (yet)

`cmd/mcp_server_catalog_test.go` keeps the agent's catalog and this one in
step: an agent tool must be exposed or listed with a reason. Today's
exclusions:

- `ask_user_question`: needs MCP elicitation (PANDO-US-0138).
- `cron_*`, `schedule_wakeup`: they fire prompts into Pando's own agent loop.
- `diagnostics`: needs LSP, which `mcp-server` does not start (PANDO-US-0139).
- `todo_write`, `session_history`, `skill`, `skill_propose`, `mesnada_await`,
  `mesnada_note`, `mesnada_swarm`: need a real Pando session (PANDO-US-0137).
- `pando_setup`: changes Pando's own configuration.
- agentd tools: agentd has its own MCP server.

## Permissions

Today `mcp-server` approves every tool call (`SetGlobalAutoApprove`). Keep
`bash` and the write tools off, or the HTTP transport on loopback with its
token, unless the client is trusted. Permission prompts over MCP (elicitation,
or the Pando UI when served from a running instance) are planned in
PANDO-EP-0024.
