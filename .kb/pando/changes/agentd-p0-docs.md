---
created_at: 2026-12-25T06:53:33.666512745Z
updated_at: 2026-12-25T06:53:33.666512745Z
---
# agentd P0: Pando under agentd (docs only)

Date: 2026-12-25. Part of [[pando/analysis/agentd-native-messaging.md]].

Decisions from José (agentd asks #5811-#5813, answered 2026-12-25): approach A (Pando as native client of the agentd daemon; P0-P2 in Pando, P3 "register external session" op in agentd); authenticate Pando IPC RPC first; one agentd peer per Pando instance.

## What changed
- New `docs/agentd.md`: MCP server block (`[MCPServers.agentd]`, `agentd mcp install --print --harness pando`, `NoSandbox` when sandbox covers MCP), `agentd run <dir> --harness pando --acp`, usage (send, chat, tool names with server prefix `agentd_agentd_*`), limits (hand-started Pando is `human:<user>`).
- README.md guide table: row "Agent messaging through agentd".

## Verification
Manual: `agentd run /tmp/pando-p0/proj --harness pando --acp --name pando@p0test` (agentd ran installed /home/sevir/bin/pando v1.14.0 — daemon PATH, not caller PATH). `agentd send pando@p0test ...` was delivered as an ACP prompt while idle; Pando answered through `agentd_reply` (reply #5847, tool seen as `functions.agentd_agentd_peers`). No code change needed for P0. The user config ~/.pando.toml already had `[MCPServers.agentd]`.

Next: s1 IPC auth (subagent), then P1 native client `internal/agentd`.
