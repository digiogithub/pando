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
environment. With `AGENTD_TOKEN` present (or once a hand-started Pando registered itself,
see "In-process delivery" below) Pando talks to the daemon socket directly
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
catalog, gateway favorites and the legacy gateway path used when
`toolDiscovery.enabled` is false: `mcp_query_catalog` does not list them, and
`mcp_call_tool` refuses them with an error naming the native tool to call instead. Its
other tools (`agentd_claim`, `agentd_queue`, `agentd_view`, team and lease tools) have
no native equivalent and stay available. A server counts as agentd's when its command's
base name is `agentd` and its first argument is `mcp`.

### Configuration

| Setting | Default | Effect |
| --- | --- | --- |
| `agentd.enabled` (`[Agentd] Enabled` in TOML) | `true` | `false` turns the native tools off inside agentd sessions; agentd's MCP server tools are then shown unfiltered |
| `PANDO_DISABLE_AGENTD=1` | unset | Same as `agentd.enabled = false`, wins over the config |
| `AGENTD_SOCKET` | set by agentd | Daemon socket. Without it Pando uses agentd's default: `$XDG_RUNTIME_DIR/agentd/agentd.sock`, else `/tmp/agentd-$UID/agentd.sock` |

## In-process delivery and hand-started peers (agentd >= 0.27.0)

With a daemon that announces the `external` feature (`agentd info`, agentd v0.27.0 and
later) every interactive Pando instance becomes one agentd peer and takes its own mail:

- **Started by agentd** (`AGENTD_TOKEN` set): at start-up Pando calls
  `session_delivery {delivery: "self"}`, so the daemon stops typing messages into the
  terminal or sending them as ACP prompts, and Pando delivers them itself. Every message
  arrives once.
- **Started by hand** (TUI, WebUI, desktop, `pando acp` from an editor): Pando registers
  itself with `external_register` as `pando@<project directory>` (`pando@proj2`,
  `pando@proj3`... when the name is taken, for instance by a second instance of the same
  project). The token the daemon returns stays in memory only. From then on the native
  messaging tools above are active, other agents see the instance in `agentd ls` /
  `list_agents` and can message it, and Pando reports `working`/`idle` with
  `external_status` as its agent runs. On a clean exit it unregisters; if it dies the
  daemon drops it within about a second.

One peer per instance: the process that runs the chat (TUI, `pando serve` / `pando app` /
desktop, `pando acp`). One-shot runs (`-p`, `--goal`), delegated subagents
(`PANDO_DELEGATION_DEPTH` > 0), `pando mcp-server`, the AG-UI server and the cronjob
runner never register. A project child spawned by a Pando that agentd started does not
take its parent's mail.

How a message is delivered:

1. Pando subscribes to the daemon's `mail` and `session` events for its own session name
   and lists the inbox on every (re)connect, so mail queued while it was away is not lost.
2. On `mail.queued` it fetches the inbox (messages become `delivered`) and queues them.
3. When the agent is idle, the oldest message starts a new turn in the instance's
   session: the top-level session this process last created or ran a turn in. The turn
   is a harness notice holding the message framed exactly like `read_inbox` frames it
   (`<untrusted-peer-message ...>` plus the untrusted-input note). It goes through the
   same path as a session cron fire, so the WebUI and ACP clients stream it live and the
   TUI shows it through the agent's events. A system line `✉ agentd message #N from X`
   marks it.
4. Once the turn started the message is marked `read`. While the agent works, messages
   wait and are delivered one per turn.

If the process has no chat session yet (a fresh TUI or WebUI before the first prompt),
messages wait, still `delivered` and unread in agentd, until the first session exists;
Pando does not create a session on its own. A message whose turn fails to start three
times is left in the inbox (`read_inbox` still shows it).

If the daemon restarts (`bye`, new epoch) Pando reconnects with backoff and registers
again (new token, same name when free). If a human ends the registration
(`external_unregister` with the instance's name) or switches its delivery back to
`daemon`, Pando stops delivering instead of fighting it.

Without the `external` feature (older agentd) nothing changes: a hand-started Pando
receives nothing and an agentd session keeps the daemon's delivery.

| Setting | Default | Effect |
| --- | --- | --- |
| `agentd.registerExternal` (`[Agentd] RegisterExternal`) | `true` | `false` keeps a hand-started Pando off agentd (no registration, no reception). Sessions agentd started still deliver in-process |
| `agentd.enabled` / `PANDO_DISABLE_AGENTD=1` | `true` / unset | Off: no tools, no registration, no delivery switch; the daemon socket is never dialed |

## Limits

- With agentd < 0.27.0 only sessions started by agentd are agents to the daemon. A
  Pando started by hand (TUI, WebUI, desktop) talks to agentd as the human user and
  cannot receive messages, and incoming messages arrive through agentd's delivery loop
  (ACP prompts or typed text).
- A process started from inside a registered Pando (a `bash` tool, a project child)
  resolves as that Pando's session by process ancestry: it cannot register a peer of its
  own.
- Mail for a hand-started instance waits until it has a chat session.
