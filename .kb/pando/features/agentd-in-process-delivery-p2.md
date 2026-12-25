---
created_at: 2026-12-25T07:33:59.232975627Z
updated_at: 2026-12-25T07:33:59.232975627Z
---
# agentd in-process delivery and hand-started peers (P2, 2026-12-25)

Builds on [[pando/analysis/agentd-native-messaging.md]] (section "P3 final wire") and [[pando/features/agentd-native-client-p1.md]]. Implemented in agent worktree agent-a79d81bc777218b47 on top of main b023e298b (P1 + P3 wire doc), uncommitted. Needs agentd v0.27.0 (feature `external`) for e2e.

## Design
- One agentd peer per Pando INSTANCE (process). Started from app.New (last step) for interactive modes only: tui (not -p/--goal, new AppOptions.NonInteractive), acp, serve, app, desktop, project-child. Never for mcp, agui, cronjob, empty mode (tests), delegated subprocesses (PANDO_DELEGATION_DEPTH>0), nor for a project child that inherited AGENTD_TOKEN. Socket must exist (stat) before any dial.
- Launched by agentd (AGENTD_TOKEN): whoami -> ls -> require session pid == os.Getpid() (else ErrNotSessionProcess: a Pando started inside another agent's session must not steal its mail) -> session_delivery {delivery:self}. No external_status (daemon rejects it for non-externals).
- Hand-started: external_register {name: agentd.PeerName("pando", cwd) = pando@<sanitized basename>, pid: os.Getpid(), cwd, harness:"pando"} -> SetAuth({name, token}) on the process-wide client agentd.Process() (token memory only), agentd.SetRegistered(true), app.RefreshAgentTools() so P1 tools appear. P1 activation now = agentd.IsPeer() (InSession || Registered) && config.AgentdEnabled().
- Then subscribe {sessions:[name], kinds:[mail,session], heartbeat 10s}, inbox on every connect/resync/mail.queued, dedupe by id, queue. Delivery loop (1s tick + wake): external_status working/idle on change (retry failed after 10s, re-report after re-register); when idle deliver oldest via host, then read(id). ErrDeliverLater keeps it; 3 hard failures drop it from the queue (stays delivered/unread in agentd).
- Reconnect with backoff 1s..30s; after reconnect info.epoch != recorded -> setup again (new token). hello/subscribe epoch mismatch -> reconnect. session.exited exit_code 0 for own external name (outside unregister) or session.delivery=daemon -> ErrPeerRemoved, stop (no fight). Run's defer: external_unregister (2s) on shutdown; App.Shutdown -> stopAgentdPeer (waits 3s).
- Injection path reused: same as session cron fire (internal/app/session_cron.go): ResumeHandlers.Offer(target, start) so ACP/WebUI own and stream the run; else start + drain (TUI sees events through the agent broker). New agent.NoticeRunner.RunNotice(ctx, sessionID, label, notice) shares runHarnessNotice with RunScheduled (system-initiated, no-preempt, harness notice stored verbatim) and announces with AgentEventTypeSystemMessage "✉ agentd message #N from X" (no UI changes needed).
- Notice = agent.FormatAgentdNotice(m): FormatSystemUpdate("agentd delivered message #N ... started by the harness ... marked read." + tools.FormatPeerMessageNotice(m)) with NeutralizeHarnessTags; FormatPeerMessageNotice = exact read_inbox frame (untrusted note + <untrusted-peer-message>).
- Target session = top-level session this process last created (Sessions Created event, ParentSessionID=="") or ran a coder-agent turn in; cleared on delete or when Get fails. No session yet => messages wait (no auto-created session).

## Files
- internal/agentd/client.go: encodeRequest helper; SessionInfo.Pid/Delivery.
- internal/agentd/external.go (new): external ops/types/helpers, Process/SetProcess/SetRegistered/Registered/IsPeer, PeerName.
- internal/agentd/subscribe.go (new): Subscribe stream (OK response then NDJSON events, read deadline 3 heartbeats+5s, ctx closes), event kinds/data types, ErrStreamClosed on bye.
- internal/agentd/peer.go (new): MailPeer, PeerHost, ErrDeliverLater/ErrNoExternal/ErrNotSessionProcess/ErrPeerRemoved.
- internal/agentd/peer_test.go (new): stateful fake daemon with strict (DisallowUnknownFields) upstream arg shapes.
- internal/llm/agent/scheduled_run.go: NoticeRunner/RunNotice, runHarnessNotice.
- internal/llm/agent/agentd_tools.go: IsPeer activation, agentd.Process(), FormatAgentdNotice. Test added in agentd_tools_test.go.
- internal/llm/tools/agentd.go: FormatPeerMessageNotice.
- internal/app/agentd_peer.go (+_test): shouldStartAgentdPeer, startAgentdPeer/stopAgentdPeer, session tracking, agentdPeerHost.
- internal/app/app.go: agentdPeer field, AppOptions.NonInteractive, start/stop wiring. cmd/root.go: NonInteractive for -p/--goal.
- internal/config/config.go: Agentd.RegisterExternal (default true) + AgentdRegisterExternal(); cmd/schema + pando-schema.json regenerated; docs/agentd.md new section "In-process delivery and hand-started peers", Limits updated; docs/configuration.md.

## Verification
go build ./...; go vet agentd/app/llm/config/cmd; go test ./internal/agentd/... ./internal/llm/... ./internal/app/... ./internal/config/... ./cmd/... all ok; agentd tests -race -count=10 ok. Tests: register flow (args, SetAuth, tools flag, unregister on stop), launched self-delivery, foreign-session refusal, epoch re-register after bye, outside unregister stops, queue while busy then inject + read, no feature => only info, unreachable daemon, disabled => no dial, notice framing/escaping, ResumeRegistry path, deleted target.

## Open / e2e with agentd v0.27.0
- ACP launched by agentd with delivery self: the run reaches agentd's ACP client as unsolicited session/update (no session/prompt) — check agentd's ACP client accepts/shows it.
- PTY TUI launched by agentd: confirm daemon stops typing after session_delivery self and the TUI renders the injected turn.
- Processes started inside a registered Pando (bash, project children) resolve to its session by ancestry and cannot register their own peer.
- Mail waits while an instance has no session.

## E2E with agentd v0.27.0 (2026-12-25)
Isolated temp daemon (release v0.27.0 linux_amd64, SHA256 checked; XDG_* dirs and AGENTD_SOCKET under /tmp/ad27, AGENTD_TOKEN/ID unset) + Pando built from c0d6f5e6.
- Hand-started `pando serve` in /tmp/ad27/proj: registered as `pando@proj` (mode external). Message sent before any session stayed queued (UNREAD 1). After one /api/v1/chat turn created a session, the message was injected and Pando answered with reply_message ("PONG"). SIGTERM: daemon logged session exited code=0, removed, "external session unregistered" by pando@proj.
- `agentd run --harness pando --acp`: Pando called session_delivery self at start (daemon log `delivery=self caller=pando@acp`). Message injected in-process; `agentd chat` showed "✉ agentd message #3 from human:sevir", the context enricher run, reply_message -> #4 "PONG2".
Not tested: TUI under agentd PTY. Cosmetic, pre-existing: ACP streams system notices as agent text chunks without separators (notice + enricher notice appear glued); left as is (shared with Xcode/Zed formatting in internal/mesnada/acp normalizeSystemMessage). The enricher also runs for injected agentd notices.
