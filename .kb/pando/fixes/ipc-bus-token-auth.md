---
created_at: 2026-12-25T07:00:30.747452272Z
updated_at: 2026-12-25T07:00:30.747452272Z
tags:
    - fix
    - security
    - ipc
---
# IPC bus authentication with a per-workdir token (2026-12-25)

Status: implemented in agent worktree `.claude/worktrees/agent-a7df7d04b6d015583`, uncommitted, not pushed. Prerequisite for native agent messaging ([[project_agentd_native_messaging]]).

## Problem
The per-project IPC bus (ZMQ PUB + ROUTER on 127.0.0.1) had no auth: any local process of any OS user could call JSON-RPC (message.send, delegation.run, session.list) and subscribe to every PUB event (session content).

## Design
- Token: 32 random bytes hex, file `<workdir>/<product.DirName()>/ipc.token`, mode 0600, dir 0700 (`internal/ipc/token.go`). `EnsureToken` (create-if-missing, atomic via temp file + hard link, never replaces an existing token; rotates a group/other-readable or malformed file; refuses a file owned by another uid). `LoadToken` (read-only, for clients/cross-project). Stable across restarts and failover (file not removed on ReleaseLock).
- Connection-level auth on BOTH sockets (`internal/ipc/security.go`): custom `zmq4.Security` implementing ZMTP PLAIN with a real server-side `subtle.ConstantTimeCompare` of the password against the token. zmq4 v0.17.0's own PLAIN does not validate credentials and there is no CURVE. Unauthenticated peers never finish the handshake, so they can neither call methods nor receive events. No per-request auth field (redundant). PLAIN is cleartext on loopback: sniffing needs root, which can read the token anyway.
- API: `ipc.NewBus(instanceID, token)`, `Bus.Start` fails with `ErrNoToken` on empty token (fail closed; StartBusWithRetry does not retry it). `ipc.NewClient(ctx, token)`, `ipc.NewClientForWorkdir(ctx, workdir)`. `ErrUnauthorized` on rejection.
- Wiring: `ipcruntime.Bootstrap` calls EnsureToken before AcquireLock (`BootstrapResult.Token`); `App.PromoteToPrimary` re-reads it via EnsureToken; follower sync, API instance handlers, TUI instances, remoteview (`NewRemoteControl/NewRemoteSession` gained a workdir arg) and project delegation (delegateViaIPC/recoverDelegationViaIPC) read the target workdir token (registry `Entry.Path` / resolved project path).

## Compatibility / residual risks
- Older Pando binaries (NULL mechanism) cannot talk to new buses and vice versa: mixed versions in one workdir lose IPC until all are upgraded.
- Windows: no Unix perm checks; relies on the product dir ACL.
- zmq4 library: accept loop handshakes synchronously (a peer that stalls the handshake blocks new connections — pre-existing DoS), pre-auth frame length is unbounded (allocation DoS), failed handshakes on greeting mismatch leak the fd. Not fixed here.

## Verification
go build ./...; go vet on touched packages (+GOOS=windows/darwin for internal/ipc); go test ./internal/ipc/... ./internal/instanceregistry/... ./cmd/... ./internal/app ./internal/project ./internal/api ./internal/tui/components/instances; integration `PANDO_BINARY=... go test -tags integration ./test/integration/single_writer/` (incl. TestLeaderFailoverAfterKill) all pass. New tests in internal/ipc/auth_test.go.
