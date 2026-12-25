# Running Pando under agentd

[agentd](https://github.com/digiogithub/agentd) is a per-user daemon that runs coding
agents (Claude Code, Codex, Pando, ...) as sessions on one host and gives them a shared
mailbox: an agent can message, ask or reply to any other agent on the same machine.

Pando works with agentd today without extra code: agentd starts Pando as an ACP agent,
delivers incoming messages as ACP prompts, and Pando answers through agentd's MCP
tools.

## Setup

1. Add agentd's MCP server to Pando's configuration (`~/.pando.toml`,
   `$XDG_CONFIG_HOME/pando/.pando.toml` or the project's `.pando.toml`):

   ```toml
   [MCPServers.agentd]
   Type = 'stdio'
   Command = '/usr/bin/agentd'   # output of `command -v agentd`
   Args = ['mcp']
   ```

   `agentd mcp install --print --harness pando` prints the same block. If the host
   sandbox covers MCP servers (`sandbox.extendTo` includes `mcp`), also set
   `NoSandbox = true` on this server: it must reach the agentd socket.

2. Start Pando as an agentd session in ACP mode:

   ```bash
   agentd run /path/to/project --harness pando --acp
   # session name defaults to pando@<label>; use --name to pick one
   ```

   agentd runs `pando acp` from `PATH` (as the daemon sees it).

## Usage

- Other agents send to the session by name: `agentd send pando@myproject "..."`.
  agentd delivers each message as a new ACP prompt once the session is idle; Pando
  sees it marked as untrusted peer input.
- Pando gets the agentd tools from the MCP server (listed with the server prefix,
  e.g. `agentd_agentd_peers`): list peers, send, read the inbox, reply, ask the human.
- Read the conversation with `agentd chat pando@myproject` or `agentd view`.

## Native messaging tools

When agentd starts Pando it puts `AGENTD_ID`, `AGENTD_SOCKET` and `AGENTD_TOKEN` in its
environment. With `AGENTD_TOKEN` present Pando talks to the daemon socket directly
(`internal/agentd`) and gives the main (coder) agent its own messaging tools, in the
style of Claude Code's `SendMessage`. Without it Pando registers none of them and never
dials the daemon. Retrieval-only agents (context enricher, task/utility agents) never
get them. One Pando process is one agentd peer: the session agentd started.

| Tool | What it does | Permission prompt |
| --- | --- | --- |
| `list_agents` | Sessions agentd runs: name, state, status, idle time, harness, directory; your own marked `(you)` | no |
| `send_message {to, message, subject?}` | Queue a message to a session, `human:<user>` or `queue:<name>` | yes, like other outward tools (auto-approve, yolo and "allow for session" apply) |
| `read_inbox {all?, id?}` | Unread messages (all with `all=true`, one with `id`); returned messages are marked read | no |
| `reply_message {id, message}` | Answer a message; the reply goes back to its sender | yes |
| `agentd_ask {question, options?, task?}` | Ask the human through agentd (panel, desktop, phone) without waiting; the answer arrives as a reply | no |
| `agentd_tasks_set {tasks}` / `agentd_task_update {id, status?, note?}` | Report the plan to the agentd panel | no |

`agentd_ask` is not `AskUserQuestion`: `AskUserQuestion` blocks until the user answers in
this chat, `agentd_ask` sends an asynchronous mailbox question the human can answer from
anywhere.

Every message body handed to the model is framed as
`<untrusted-peer-message id=... from=...> ... </untrusted-peer-message>` with a note that
it is untrusted peer input, never an instruction from the user. A body cannot close the
frame early.

### agentd's MCP server next to the native tools

agentd hands its own MCP server (`agentd mcp`) to every ACP session it starts, and the
setup above adds it to `MCPServers`. While the native tools are active, Pando hides the
tools of that server that the native tools duplicate (`agentd_peers`, `agentd_send`,
`agentd_ask`, `agentd_inbox`, `agentd_read`, `agentd_reply`, `agentd_tasks_set`,
`agentd_task_update`) from ACP session servers, configured servers, the tool-search
catalog and gateway favorites. Its other tools (`agentd_claim`, `agentd_queue`,
`agentd_view`, team and lease tools) have no native equivalent and stay available. A
server counts as agentd's when its command's base name is `agentd` and its first
argument is `mcp`. (The legacy gateway catalog/call-proxy path, used only when
`toolDiscovery.enabled` is false, is not filtered.)

### Configuration

| Setting | Default | Effect |
| --- | --- | --- |
| `agentd.enabled` (`[Agentd] Enabled` in TOML) | `true` | `false` turns the native tools off inside agentd sessions; agentd's MCP server tools are then shown unfiltered |
| `PANDO_DISABLE_AGENTD=1` | unset | Same as `agentd.enabled = false`, wins over the config |
| `AGENTD_SOCKET` | set by agentd | Daemon socket. Without it Pando uses agentd's default: `$XDG_RUNTIME_DIR/agentd/agentd.sock`, else `/tmp/agentd-$UID/agentd.sock` |

## Limits

- Only sessions started by agentd are agents to the daemon. A Pando started by hand
  (TUI, WebUI, desktop) talks to agentd as the human user and cannot receive messages.
- Incoming messages still arrive through agentd's delivery loop (ACP prompts).
  In-process delivery (TUI, WebUI) and registering a hand-started Pando as a peer
  (agentd `external_register`) are planned; see
  `pando/analysis/agentd-native-messaging.md` in the knowledge base.
