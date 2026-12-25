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

## Limits

- Only sessions started by agentd are agents to the daemon. A Pando started by hand
  (TUI, WebUI, desktop) talks to agentd as the human user and cannot receive messages.
- Native messaging tools and in-process delivery (TUI, WebUI) are planned; see
  `pando/analysis/agentd-native-messaging.md` in the knowledge base.
