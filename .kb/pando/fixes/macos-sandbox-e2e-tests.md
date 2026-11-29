---
created_at: 2026-11-29T20:33:28.159385131Z
updated_at: 2026-11-29T20:33:28.159385131Z
tags:
    - fix
    - sandbox
    - macos
    - tests
    - ci
---
# Fix: macOS sandbox-e2e test failures (pre-existing since 2026-09-18)

Date: 2026-11-29

## Symptom
The Sandbox E2E workflow (`macos-latest`) failed on main in run 35344044574 (2026-09-18) and again on PR #37 in run 46305683383. Two tests failed; ubuntu was green.

- `internal/sandbox` `TestSeatbeltNetwork`: `nc -U -z <sock>` should succeed: exit status 1.
- `internal/llm/tools/shell` `TestPersistentShellRespawnsOnPolicyChangeKeepingCwd`: the cwd after re-spawn was `/private/var/folders/...` while the test wanted `/var/folders/...`.

## Cause: test bugs, not sandbox bugs
1. macOS (BSD) `nc` exits 1 for `-U -z` even when the connect succeeds. This reproduces without any sandbox on macOS 27.2.1 (Mac mini). The probe never measured the policy.
2. On macOS `t.TempDir()` is under `/var`, which is a symlink to `/private/var`. The re-spawned persistent shell starts in the resolved form of the same directory. The test compared the strings literally, in two places (first and second re-spawn).

## Fix (tests only)
- `internal/sandbox/e2e_darwin_test.go`: the unix probe is now `nc -U <sock> </dev/null`. The test server closes at once, so nc exits 0 on connect and 1 when the socket is missing or the connect is refused.
- `internal/llm/tools/shell/shell_sandbox_test.go`: both cwd assertions use the new helper `sameDir`, which compares paths after `filepath.EvalSymlinks`.

## Verification
On the Mac mini (macOS 27.2.1, arm64), with the patch applied to main 241be393:
- `go test ./internal/sandbox/... ./internal/llm/tools/shell/... -count=1`: all ok.
- `go test ./internal/llm/tools/ -run 'Sandbox|Escalat'`: ok.

Linux: shell package tests ok, `GOOS=darwin go vet ./internal/sandbox` clean.
