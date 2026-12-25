---
created_at: 2026-12-25T08:41:25.96987193Z
updated_at: 2026-12-25T08:41:25.96987193Z
tags:
    - fix
    - security
    - ipc
---
# IPC bus: zmq4 pre-auth hardening + lock-file read retry (2026-12-25)

Status: implemented in agent worktree `.claude/worktrees/agent-a537c47161372af87` (base main b4fe081b), uncommitted, not pushed. Follow-up of [[pando/fixes/ipc-bus-token-auth.md]].

## Problem
go-zeromq/zmq4 v0.17.0 (latest release, last upstream commit 2024-06, no fix) had three weaknesses reachable by any local process before the IPC token check:
- (a) `socket.accept` runs each ZMTP handshake inline: one stalled peer blocks every later connection (bus DoS).
- (b) `Conn.read` does `make([]byte, size)` for any announced frame length (up to 2^63-1), also during greeting/HELLO.
- (c) when `Open` fails (e.g. NULL-mechanism greeting) the accepted net.Conn is never closed (fd leak). Same for incompatible peer socket type.
Also found: `Metadata.UnmarshalZMTP` (zmq4 `Property.Write`) can panic on a truncated property (process crash from the accept goroutine; reachable only after token).

## Fix (no zmq4 patch, no vendoring)
New `internal/ipc/guard.go`: transport `pando-tcp` registered with zmq4's public `RegisterTransport`. Bus `Listen` and client `Dial` use `guardedEndpoint("tcp://...")` -> `pando-tcp://...`; the public endpoint format stays `tcp://` (lock file, payloads, logs).
- Listener runs its own accept loop and screens each connection in a goroutine: sends the server greeting (identical to zmq4's: 3.0, PLAIN, as-server 0), reads the peer greeting (must be ZMTP>=3, PLAIN) and the full HELLO. Only then zmq4's Accept gets the conn, with those bytes replayed; zmq4's own greeting write is swallowed (checked for signature/version/mechanism, fails closed on mismatch). zmq4's sequential loop is left with CPU-only work for token-less peers; only token holders reach the INITIATE read. Fixes (a).
- `frameParser` follows the inbound stream on every guarded conn (accepted and dialed) and fails the read on the header byte that would announce a frame > 8 KiB during handshake (handshake frames must be single command frames) or > 256 MiB afterwards. Fixes (b), also client-side vs a fake bus.
- Handshake timer (5s) closes any conn that has not received its 2 handshake commands; screening failures close at once; pending set capped at 128 (oldest evicted). Fixes (c).
- `security.go`: `readPeerMeta` validates metadata bounds before `UnmarshalZMTP` (no panic) and checks peer socket type compatibility itself, closing the conn (zmq4 would leak it).
Tunables are package vars (`guardHandshakeTimeout`, `guardHandshakeFrameMax`, `guardFrameMax`, `guardMaxPending`).

## Flaky TestReadLockForPathRetriesEmptyFile
Root cause: `waitForLockInfoRetry` bounded the retry by attempts (10 x 20ms sleep). The lock file is legitimately empty between create and write (and torn during an in-place rewrite); a descheduled writer under a loaded parallel race suite exceeded the budget -> "parse lock file: unexpected end of JSON input". The same can happen in production (contender concludes it cannot read a held lock). Fix: wall-clock bound `lockInfoReadTimeout = 1s`. Atomic rename was rejected: it replaces the inode the leader's flock is on, allowing a second leader. Windows `waitForLockInfo` (20x25ms) removed; it uses the common function.

## Files
- internal/ipc/guard.go (new), guard_test.go (new)
- internal/ipc/security.go (readPeerMeta, validZMTPMetadata)
- internal/ipc/bus.go, client.go (guardedEndpoint on Listen/Dial)
- internal/ipc/lock_common.go, lock_windows.go, ipc_test.go (comment)

## Verification
Tests: TestGuardStalledPeersDoNotBlockLegitClient (handshake timeout raised to 1m; RPC+SUB within 2s next to stalled peers on both sockets), TestGuardHandshakeTimeoutClosesStalledPeer, TestGuardRejectsOversizedHandshakeFrame (16 GiB header, TotalAlloc delta < 256 MiB, bus still serves), TestFrameParserLimits, TestGuardClientRejectsOversizedServerFrame, TestGuardFailedGreetingsDoNotLeakFDs (40 NULL greetings, /proc/self/fd, linux), TestGuardEvictsOldestPendingPeer. With the guard bypassed, all guard e2e tests fail/hang (confirmed). go build ./...; go vet ./internal/ipc/...; GOOS=windows/darwin go vet ./internal/ipc ./internal/ipc/protocol; go test ./internal/ipc/... ./internal/app ./internal/project ./internal/api ./cmd/... OK; go test -race -count=3 ./internal/ipc/... OK; lock test -count=50 (with and without -race) and -race -count=200 concurrently with -race -count=3 ./internal/ipc/... ./internal/api: OK.

## Maintenance notes
Depends only on zmq4 public API (RegisterTransport, transport.Transport, Security) and on the ZMTP 3 wire format. Assumptions checked at runtime/tests on upgrade: zmq4 writes its 64-byte greeting first on the server side (swallow check fails closed otherwise), PLAIN handshake = 2 received commands per side. If upstream fixes accept/frame limits, guard.go can be dropped by removing guardedEndpoint calls. Residual: a token holder can still stall zmq4's sequential loop at INITIATE for up to 5s.
