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
pando mcp-server --compact                # three meta-tools for small-context agents
pando mcp config --client claude          # print a client configuration
```

## Inside a running Pando

`pando serve`, `pando app` and `pando desktop` also serve the same tool host at
`/api/v1/mcp` on their API port. This is the preferred endpoint: it shares the
instance's sessions and UI, and its language servers, so `diagnostics` works
there (it is not offered by `pando mcp-server`, which starts no LSP).

- Authentication: the instance's API token, as `X-Pando-Token: <token>` or
  `Authorization: Bearer <token>` (the bearer form is accepted on this path
  only). On a loopback bind the token is at `GET /api/v1/token`.
- The endpoint is built on the first MCP request, so an instance that never
  sees an MCP client does not connect to its MCP servers for it.
- The `[MCPServer]` settings (tool groups, `Profile`, `Permissions`) apply.
- Permissions: with `ask`, a client that declared elicitation is asked through
  it; any other client's prompts appear in Pando's own UI for that session
  (WebUI, TUI, desktop), like the agent's. `auto` is honoured only on a
  loopback host and approves the MCP sessions only, never the rest of the app.

```bash
curl -sk -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -X POST https://localhost:8765/api/v1/mcp \
  -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"my-agent"}}}'
```

## Sessions

Every MCP client works in a Pando session (pando.db), so the per-session
tools have one to use and the work shows in the WebUI, TUI and desktop:

- A new client gets a new session titled `MCP: <clientInfo.name>`.
- An HTTP client can attach to an existing session with the
  `X-Pando-Session: <id>` header; a stdio client with `--session <id>`. An
  unknown id is refused, and so is switching sessions mid-connection.
- The bound id comes back in `initialize` (`result._meta["pando/sessionId"]`)
  and, over HTTP, in the `X-Pando-Session` response header.
- Each `tools/call` is stored in the session as an assistant tool-use message
  plus the tool result, the shape Pando's own agent writes. `session_history`
  finds them.

Session tools exposed: `session_history`, `TodoWrite`, `skill` (when
model-invocable skills exist) and `skill_propose`.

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

## Compact mode

For agents with a small context window, `--compact` (or `[MCPServer] Compact`)
replaces the 70+ tool schemas with three meta-tools (about 1 KB of
`tools/list`):

- `search_tools {query, limit, offset}`: names and one-line summaries, best
  match first; an empty query pages through everything.
- `describe_tool {name}`: full description and JSON input schema.
- `call_tool {name, arguments}`: runs the tool through the same path as a
  direct `tools/call` (session, permissions, recorded under the real name).

Over HTTP a client can choose per request with `X-Pando-Tools: compact` or
`X-Pando-Tools: full`, whatever the server default.

## Client configuration

`pando mcp config` prints what a client needs:

```bash
pando mcp config --client claude --profile readonly        # stdio: launches pando mcp-server
pando mcp config --client opencode --compact
pando mcp config --client codex --url https://localhost:8765 # a running Pando's /api/v1/mcp
pando mcp config --client generic --url https://localhost:8765 --compact
```

Clients: `claude` (Claude Code), `codex`, `opencode`, `generic` (`mcpServers`
JSON). With `--url` the snippet reads the API token from `PANDO_TOKEN`; the
token itself is never printed.

## Tools the agent has and MCP does not

`cmd/mcp_server_catalog_test.go` keeps the agent's catalog and this one in
step: an agent tool must be exposed or listed with a reason. Today's
exclusions:

- `cron_*`, `schedule_wakeup`: they fire prompts into Pando's own agent loop.
- `mesnada_await`, `mesnada_note`, `mesnada_swarm`: they rely on Pando's own
  agent loop (idle-loop wake-up, notes and conclusions for a parent run).
- `pando_setup`: changes Pando's own configuration.
- agentd tools: agentd has its own MCP server.

## Permissions

`--permissions` (or `[MCPServer] Permissions`) decides how the permission
prompts of Pando's tools (`write`, `bash`, `fetch`, desktop clicks...) are
answered:

- `ask` (default): the prompt goes to the person behind the client through MCP
  elicitation (`elicitation/create`). The answer can be *Allow once*, *Allow for
  this session* or *Deny*. Dangerous requests (the ones Pando always prompts:
  commands matching the dangerous patterns such as `sudo`, `rm -rf /`, `mkfs`,
  `dd if=` or `[Goal] DangerousPatterns`, and commands chained to a read-only
  one) never offer or reuse a session grant. A client that did not declare the `elicitation`
  capability at `initialize` cannot be asked, so its prompts are denied. No
  answer within 5 minutes is a denial.
- `auto`: every prompt is approved, as earlier versions of `mcp-server` did. Only
  accepted when the HTTP transport is off or bound to loopback.
- `deny`: every prompt is refused.

`ask_user_question` uses the same channel: the question becomes an
elicitation form, and it is cancelled at once when the client cannot be asked.

Transport details: on stdio the elicitation request is written to stdout while
the tool call waits, and the client's response is read back on stdin. Over
HTTP, a client that declared elicitation and sends
`Accept: application/json, text/event-stream` gets its `tools/call` answered as
an SSE stream that carries the elicitation request and then the result; the
client POSTs its answer to `/mcp` with the same `Mcp-Session-Id`.

Tools that do not ask for permission (KB, code search, memory...) are not
affected by the mode.

`bash` (`--system-exec`) follows the same rules as inside Pando: while the
command sandbox is enforced, an ordinary command runs confined to the project
without a prompt, so it runs in `ask` and `deny` too, including destructive
commands inside the project such as `rm -rf build`. Only dangerous commands
still prompt. Set `[Sandbox] AutoAllowBashDisabled = true` to send every
non read-only command through the permission mode (see
[sandbox.md](sandbox.md)).

A project `.pando.toml` can only tighten `[MCPServer] Permissions`
(`auto` < `ask` < `deny`): a cloned repository cannot switch approvals off.
A looser project value is ignored with a warning. The `--permissions` flag and
an overlay that sets the key still apply.
