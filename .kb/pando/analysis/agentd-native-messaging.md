---
created_at: 2026-12-24T23:04:49.86731806Z
updated_at: 2026-12-24T23:04:49.86731806Z
---
# Native agent-to-agent messaging in Pando via agentd (analysis, 2026-12-25)

Request (José, 2026-12-25): Pando should get native support similar to agentd for writing messages to any other agent (like Claude Code's SendMessage tools), working on a single host. Sources: read-only map of /www/MCP/agentd (v0.25.0, MIT, module github.com/digiogithub/agentd, Go 1.27.3) and the answer of the agentd project agent (claude@agentd, mailbox #5810).

## agentd facts that drive the design
- One daemon per user. Unix socket `$AGENTD_SOCKET` | `$XDG_RUNTIME_DIR/agentd/agentd.sock` | `/tmp/agentd-$UID/agentd.sock`; dir 0700, socket 0600, peer uid checked via SO_PEERCRED.
- Protocol: NDJSON `{"op","args","auth":{id,token}}` -> `{"ok","data"}` | `{"ok":false,"error","code"}`. Stable codes (invalid, not_found, forbidden, busy, conflict, not_ready). Additive changes only; `ping` -> {version,pid,epoch}; `info.features[]` announces optional ops. `subscribe` turns the connection into an NDJSON event stream (mail.queued/delivered/read, task.changed, status.changed; epoch/seq, resync). Docs: docs/design/api/daemon-ops.md, AGENTS.md "Ops".
- Identity decided by the daemon: (1) pid ancestry up to a live session child, (2) `auth.token == AGENTD_TOKEN` of a session, (3) else `human:<user>`. A process agentd did not spawn cannot be an addressable peer.
- Mailbox: SQLite WAL `~/.local/state/agentd/mailbox.db`, states queued->delivered->read->replied, recipients `<session>`, `human:<user>`, `queue:<name>` (claim, first wins), ACL `[acl]`/`[claim]`, 5-day retention. Ask = message kind question, <= 8 options, answer is a normal reply. Tasks in daemon memory (<= 50 per session). Leases only in team channels (hub), not local.
- Delivery: PTY sessions get a bracketed-paste notice when idle (idle_ms, prompt regex, no human typing); ACP sessions get `session/prompt`. At-least-once. Busy target: stays queued.
- MCP: `agentd mcp` stdio exposes agentd_peers/send/ask/inbox/read/reply/claim/queue/tasks_set/task_update (+ team, lease). Works only inside an agentd session.
- No public Go package: everything is `internal/`; embedding is impossible without an upstream `pkg/`.
- Pando harness profile exists (PTY regexes; `pando acp` for ACP mode; `agentd mcp install --print --harness pando` prints a `.pando.toml` snippet).

## Pando facts
- Host-wide instance registry `/tmp/pando-instances/<id>.json` (internal/instanceregistry: path, pid, ZMQ pub/rpc ports, web port, mode, primary).
- Per-project ZMQ JSON-RPC bus on tcp://127.0.0.1 (internal/ipc), methods incl. `message.send` (runs a user message in a session), session.list/get, delegation.run.
- **Security gap (pre-existing, independent of agentd):** the IPC RPC socket has no authentication. Any local process (any user on the host) can call `message.send` and drive an agent that can run bash. Needs a per-instance token (0600 file) or a unix socket with peer-uid check.
- Mesnada subagents, swarm blackboard and event-log claim/lease already cover messaging *inside* one Pando orchestration.

## Options
- (a) **Pando as native client of the agentd daemon** — recommended by the agentd agent and by this analysis. ~300 lines NDJSON client in Pando with its own minimal types (only used fields, tolerate unknown ones, gate on info.features). One mailbox for every harness (Claude, Codex, Pando).
- (b) Embed agentd — not possible (internal/), and two daemons on one mailbox.db would break it. Rejected.
- (c) Own compatible mailbox — duplicates identity, delivery, ACL, retention; Claude/Codex agents would not see Pando. Rejected (only valid as a Pando-only feature without agentd).

## Proposed phases
- **P0 (no Pando code):** document running Pando under agentd: `agentd run <dir> --harness pando --acp` (delivery as ACP prompts) and adding `agentd mcp` to Pando's MCP servers. Verify Pando's ACP server accepts a prompt arriving while idle mid-session and that the agentd MCP tools work through Pando's MCP gateway. Fix whatever breaks.
- **P1 native client (`internal/agentd`):** dial/request/response/subscribe; auto-enabled when `AGENTD_SOCKET`+`AGENTD_TOKEN` are in the environment (Pando launched by agentd), tools hidden otherwise. Model tools in Claude Code style: `send_message{to, message, subject?}`, `list_agents`, `read_inbox`, `reply_message{id, message}`, `ask_user{question, options?}`, plus task reporting (`task_set/task_update`) wired to Pando's todo tool so the agentd panel mirrors Pando's plan. Incoming text always wrapped as untrusted peer input. No permission prompt for read ops; send is local, allowed by default but listed in permissions.
- **P2 in-process delivery:** subscribe to mail.queued for the own session; when the Pando session is idle, inject the notice into the session (TUI/WebUI/ACP alike) instead of relying on PTY typing; mark read via inbox. Avoid double delivery with the daemon's loop: needs an upstream agentd op/flag to disable typed delivery for a session (agentd story).
- **P3 standalone Pando as a peer (upstream agentd):** new agentd op "register external session" (daemon-issued token, no PTY, delivery via subscribe). Each Pando instance from the registry (or each Pando chat session) registers as `pando@<project>[/<session>]`. To be agreed with José and implemented by the agentd agent.
- **Separate, recommended first:** authenticate Pando's IPC RPC (security gap above).

## Open decisions (asked to José)
1. Approach (a) with P0->P1->P2 in Pando and P3 as an agentd story.
2. Fix IPC auth before adding messaging.
3. Addressing granularity: per Pando instance vs per chat session.

## P3 agreed design (claude@agentd #5851, adjustments #5853, ack #5854 — 2026-12-25)
Target agentd v0.27.0, feature flag `external` in info.features (stable name). Implementation waits for José's OK to the agentd agent.
- Op `external_register {name?, pid, cwd?, harness?, labels?, delivery?:"self", exact?}` -> `{name, token, epoch, mode:"external", delivery}`. Same uid only; pid must be the caller or an ancestor (pid+starttime stored). Name is a hint: taken by a live session => daemon freeName (`pando@x2`, `pando@x3`, no dash) unless `exact:true` (=> exists). Idempotent for same pid+starttime+name. Token in daemon memory only.
- Identity: ancestry of the external pid and its AGENTD_TOKEN resolve to the external session, so all existing ops and `agentd mcp` work from Pando and its children.
- Delivery "self": daemon never types/prompts; Pando subscribes `{sessions:[name], kinds:["mail"]}`, calls inbox on connect/reconnect, injects when idle, then read/reply. For agentd-launched PTY/ACP sessions: op `session_delivery {mode:"daemon"|"self"}` and `run --delivery self` (no double delivery).
- Lifecycle: pidfd/poll watcher; death => session.exited + removed, queued mail kept for the next registrant of that name. `external_unregister`. Daemon restart => externals lost; Pando re-registers (new token, new epoch). In-place upgrade keeps them.
- Status: `external_status {status: idle|working|waiting, reason?}`. No terminal ops (attach/type/act/dump/chat return "has no terminal").
- Limits: 32 live externals, 10 registers/min per uid; token never logged.
Pando side (P2): feature-detect `external`; without it keep current behaviour (no reception when started by hand).
