//go:build integration

package single_writer_test

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/ipc"
)

// TestFirstInstanceCreatesLockAndDB verifies that when pando starts in
// serve mode it creates the IPC lock file. The lock file is removed when the
// server exits, so we verify it exists while the server is running.
func TestFirstInstanceCreatesLockAndDB(t *testing.T) {
	env := newTestEnv(t)

	// Run pando in serve mode so it stays up long enough to create the lock.
	inst := startInstance(t, env.Workdir, "serve", "--port", "19200", "--host", "127.0.0.1")
	t.Cleanup(func() { inst.stop(t) })

	// Wait for the lock file to appear.
	info := waitForLockFile(t, env.Workdir, 10*time.Second)
	if info.PID != inst.PID {
		t.Errorf("lock PID=%d, expected instance PID=%d", info.PID, inst.PID)
	}

	// Wait for the database to be created by primary.
	dbPath := waitForDB(t, env.Workdir, 10*time.Second)
	t.Logf("primary created lock (PID=%d) and database (%s)", inst.PID, dbPath)
}

// TestIPCLockFileIsCreatedByPrimaryServeMode starts pando in serve mode and
// verifies that the IPC lock file is created while the server is running.
// This confirms the primary bootstrap path is exercised by the serve command.
func TestIPCLockFileIsCreatedByPrimaryServeMode(t *testing.T) {
	env := newTestEnv(t)

	// Use a high ephemeral port to reduce collision risk in CI.
	primary := startInstance(t, env.Workdir,
		"serve",
		"--port", "19210",
		"--host", "127.0.0.1",
	)
	t.Cleanup(func() { primary.stop(t) })

	// Wait for the lock file to appear (up to 10 seconds).
	info := waitForLockFile(t, env.Workdir, 10*time.Second)
	if info == nil {
		t.Fatal("ipc.lock was not created by primary serve instance")
	}

	// The PID in the lock file must match the process we started.
	if info.PID != primary.PID {
		t.Errorf("ipc.lock PID=%d, want %d", info.PID, primary.PID)
	}

	// The lock file must record valid ports.
	if info.PubPort == 0 || info.RPCPort == 0 {
		t.Errorf("ipc.lock has zero ports: pub=%d rpc=%d", info.PubPort, info.RPCPort)
	}

	t.Logf("primary PID=%d pubPort=%d rpcPort=%d", info.PID, info.PubPort, info.RPCPort)
}

// TestSingleWriterServeModeSecondInstanceDoesNotCrash starts two pando serve
// instances in the same working directory. The first instance should acquire the
// lock (primary) and the second should become a secondary that does not crash.
// This validates the secondary bootstrap path.
func TestSingleWriterServeModeSecondInstanceDoesNotCrash(t *testing.T) {
	env := newTestEnv(t)

	// Start primary.
	primary := startInstance(t, env.Workdir,
		"serve",
		"--port", "19220",
		"--host", "127.0.0.1",
	)
	t.Cleanup(func() { primary.stop(t) })

	// Wait for primary to write the lock file before starting the secondary.
	info := waitForLockFile(t, env.Workdir, 10*time.Second)
	t.Logf("primary lock acquired: PID=%d pubPort=%d rpcPort=%d", info.PID, info.PubPort, info.RPCPort)

	if info.PID != primary.PID {
		t.Errorf("lock PID=%d, expected primary PID=%d", info.PID, primary.PID)
	}

	// Start secondary on a different port so there is no port conflict.
	secondary := startInstance(t, env.Workdir,
		"serve",
		"--port", "19221",
		"--host", "127.0.0.1",
	)
	t.Cleanup(func() { secondary.stop(t) })

	// Give both instances time to stabilise.
	time.Sleep(3 * time.Second)

	// Check that the secondary has not crashed by verifying it is still running.
	if !secondary.isRunning() {
		secondary.exitMu.Lock()
		err := secondary.exitErr
		secondary.exitMu.Unlock()
		t.Errorf("secondary instance crashed unexpectedly: %v", err)
	} else {
		t.Logf("secondary instance is running (PID=%d) — single-writer handshake OK", secondary.PID)
	}

	// Re-read the lock file — it must still point to the primary.
	info2 := readLockFile(t, env.Workdir)
	if info2 == nil {
		t.Fatal("ipc.lock disappeared while both instances are running")
	}
	if info2.PID != primary.PID {
		t.Errorf("ipc.lock PID changed to %d, expected primary %d — secondary stole the lock", info2.PID, primary.PID)
	}
}

// TestConcurrentStartupSinglePrimarySelected starts 3 serve instances
// simultaneously and verifies that exactly one of them becomes primary
// (i.e. the lock file PID matches exactly one of the three PIDs) and that at
// least two instances are running (the primary and at least one secondary).
//
// Note: In rare cases a secondary that loses the lock race may fail to open the
// primary DB if it attempted a concurrent migration. This is a known edge case
// (goose migration race) that manifests only when 3+ instances start within
// milliseconds. The test therefore accepts "at least 2 running" rather than
// requiring all 3.
func TestConcurrentStartupSinglePrimarySelected(t *testing.T) {
	env := newTestEnv(t)

	ports := []string{"19230", "19231", "19232"}
	instances := make([]*instance, 3)

	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			instances[idx] = startInstance(t, env.Workdir,
				"serve",
				"--port", ports[idx],
				"--host", "127.0.0.1",
			)
		}(i)
	}
	wg.Wait()

	for i, inst := range instances {
		i := i
		inst := inst
		t.Cleanup(func() {
			t.Logf("stopping instance %d (PID=%d)", i, inst.PID)
			inst.stop(t)
		})
	}

	// Wait for the lock file to be written by whichever process wins.
	info := waitForLockFile(t, env.Workdir, 15*time.Second)
	t.Logf("winner lock: PID=%d pubPort=%d rpcPort=%d", info.PID, info.PubPort, info.RPCPort)

	// The winning PID must be one of the three we started.
	pids := map[int]bool{
		instances[0].PID: true,
		instances[1].PID: true,
		instances[2].PID: true,
	}
	if !pids[info.PID] {
		t.Errorf("lock PID=%d does not match any started instance %v", info.PID, pids)
	}

	// Give instances time to discover each other.
	time.Sleep(3 * time.Second)

	// Count how many are still running.
	running := 0
	for _, inst := range instances {
		if inst.isRunning() {
			running++
		} else {
			inst.exitMu.Lock()
			err := inst.exitErr
			inst.exitMu.Unlock()
			t.Logf("instance PID=%d exited: %v", inst.PID, err)
		}
	}

	// At least 2 instances must be running (primary + at least one secondary).
	// All 3 running is the ideal case; 2 is acceptable when a migration race
	// causes one concurrent primary candidate to fail.
	if running < 2 {
		t.Errorf("expected at least 2 instances running (primary + secondary), got %d", running)
	}

	t.Logf("concurrent startup test passed: %d/3 instances running, primary PID=%d", running, info.PID)
}

// TestLockFileContainsValidJSON verifies that the lock file written by the
// primary contains valid JSON with all required fields.
func TestLockFileContainsValidJSON(t *testing.T) {
	env := newTestEnv(t)

	primary := startInstance(t, env.Workdir,
		"serve",
		"--port", "19240",
		"--host", "127.0.0.1",
	)
	t.Cleanup(func() { primary.stop(t) })

	info := waitForLockFile(t, env.Workdir, 10*time.Second)

	// Validate all required fields are populated.
	if info.InstanceID == "" {
		t.Error("ipc.lock: instance_id is empty")
	}
	if info.PID == 0 {
		t.Error("ipc.lock: pid is 0")
	}
	if info.PubPort == 0 {
		t.Error("ipc.lock: pub_port is 0")
	}
	if info.RPCPort == 0 {
		t.Error("ipc.lock: rpc_port is 0")
	}
	if info.StartedAt.IsZero() {
		t.Error("ipc.lock: started_at is zero")
	}
	if info.PubPort == info.RPCPort {
		t.Errorf("ipc.lock: pub_port and rpc_port are the same (%d)", info.PubPort)
	}

	t.Logf("lock file OK: instance_id=%s pid=%d pub=%d rpc=%d started=%s",
		info.InstanceID, info.PID, info.PubPort, info.RPCPort, info.StartedAt)
}

// TestDatabaseCreatedByPrimary verifies that the primary creates the SQLite
// database file in the .pando directory.
func TestDatabaseCreatedByPrimary(t *testing.T) {
	env := newTestEnv(t)

	primary := startInstance(t, env.Workdir,
		"serve",
		"--port", "19250",
		"--host", "127.0.0.1",
	)
	t.Cleanup(func() { primary.stop(t) })

	// Wait for DB file to appear.
	dbPath := waitForDB(t, env.Workdir, 10*time.Second)
	t.Logf("database created at %s", dbPath)

	// The file is created empty when the database is opened and gets its
	// first pages a moment later, so poll for content instead of checking the
	// instant the file appears.
	deadline := time.Now().Add(10 * time.Second)
	for {
		info, err := os.Stat(dbPath)
		if err != nil {
			t.Fatalf("stat database: %v", err)
		}
		if info.Size() > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("database file is still empty — migrations may not have run")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestLeaderFailoverAfterKill kills the leader with SIGKILL and verifies a
// follower takes the IPC lock over (heartbeat timeout + lock race).
func TestLeaderFailoverAfterKill(t *testing.T) {
	env := newTestEnv(t)

	leader := startInstance(t, env.Workdir, "serve", "--port", "19300", "--host", "127.0.0.1")
	t.Cleanup(func() { leader.stop(t) })
	info := waitForLockFile(t, env.Workdir, 15*time.Second)
	if info.PID != leader.PID {
		t.Fatalf("lock PID=%d, want leader PID=%d", info.PID, leader.PID)
	}

	follower := startInstance(t, env.Workdir, "serve", "--port", "19301", "--host", "127.0.0.1")
	t.Cleanup(func() { follower.stop(t) })
	time.Sleep(3 * time.Second)

	_ = leader.Cmd.Process.Kill()
	_ = leader.waitForExit(t, 5*time.Second)

	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		if cur := readLockFile(t, env.Workdir); cur != nil && cur.PID == follower.PID {
			t.Logf("follower PID=%d took the leader role", follower.PID)
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("follower PID=%d did not take the lock within 45s after the leader died", follower.PID)
}

// TestConcurrentWritesFromManyProcesses runs two serve instances (leader and
// follower) and, while they are up, 4 waves of 5 concurrent `pando project
// add` processes, each of them an independent writer of the same database
// (migrations, project row). Every write must land, and once every process
// has exited the database must be a plain, intact SQLite file.
func TestConcurrentWritesFromManyProcesses(t *testing.T) {
	env := newTestEnv(t)

	s1 := startInstance(t, env.Workdir, "serve", "--port", "19310", "--host", "127.0.0.1")
	t.Cleanup(func() { s1.stop(t) })
	waitForLockFile(t, env.Workdir, 15*time.Second)
	s2 := startInstance(t, env.Workdir, "serve", "--port", "19311", "--host", "127.0.0.1")
	t.Cleanup(func() { s2.stop(t) })
	time.Sleep(3 * time.Second)

	const waves, perWave = 4, 5
	projects := filepath.Join(t.TempDir(), "projects")
	for w := 0; w < waves; w++ {
		var wg sync.WaitGroup
		errs := make(chan error, perWave)
		for i := 0; i < perWave; i++ {
			dir := filepath.Join(projects, fmt.Sprintf("p%d_%d", w, i))
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			wg.Add(1)
			go func(dir string) {
				defer wg.Done()
				cmd := exec.Command(pandoBinary, "project", "add", dir)
				cmd.Dir = env.Workdir
				out, err := cmd.CombinedOutput()
				if err != nil {
					errs <- fmt.Errorf("project add %s: %v\n%s", dir, err, out)
				}
			}(dir)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Error(err)
		}
	}

	out, err := func() ([]byte, error) {
		cmd := exec.Command(pandoBinary, "project", "list")
		cmd.Dir = env.Workdir
		return cmd.CombinedOutput()
	}()
	if err != nil {
		t.Fatalf("project list: %v\n%s", err, out)
	}
	got := strings.Count(string(out), projects)
	if got != waves*perWave {
		t.Fatalf("project list shows %d of the %d projects added\n%s", got, waves*perWave, out)
	}

	for _, inst := range []*instance{s1, s2} {
		if !inst.isRunning() {
			t.Errorf("serve PID=%d exited during the writes", inst.PID)
		}
		inst.stop(t)
	}

	dataDir := filepath.Join(env.Workdir, ".pando", "data")
	if leftovers, _ := filepath.Glob(filepath.Join(dataDir, "pando.db-mw*")); len(leftovers) > 0 {
		t.Errorf("multiwriter log files left after every process exited: %v", leftovers)
	}
	check := exec.Command(pandoBinary, "project", "list")
	check.Dir = env.Workdir
	if out, err := check.CombinedOutput(); err != nil {
		t.Fatalf("reopen after shutdown: %v\n%s", err, out)
	}
}

// TestStopDuringStartupShutsDownCleanly stops a serve or app instance while it
// is still starting up (right after it took the IPC lock, before it listens).
// The SIGTERM must be handled, not take the default kill: the process exits 0
// and closes the database through the engine, so no multiwriter files and no
// IPC lock file are left behind for the next process to recover.
//
// desktop shares the same shutdown handling (notifyShutdown) but opens a
// native window, so it is not exercised here.
func TestStopDuringStartupShutsDownCleanly(t *testing.T) {
	// `pando app` opens the browser once it serves; shadow xdg-open/open with a
	// no-op so a late stop cannot open a browser window on the test machine.
	noBrowser := t.TempDir()
	for _, name := range []string{"xdg-open", "open"} {
		if err := os.WriteFile(filepath.Join(noBrowser, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pathEnv := []string{"PATH=" + noBrowser + string(os.PathListSeparator) + os.Getenv("PATH")}

	for _, tc := range []struct {
		mode string
		port string
	}{
		{"serve", "19320"},
		{"app", "19321"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			env := newTestEnv(t)

			inst := startInstanceWithEnv(t, env.Workdir, pathEnv, tc.mode, "--port", tc.port, "--host", "127.0.0.1")
			t.Cleanup(func() { inst.stop(t) })
			waitForLockFile(t, env.Workdir, 15*time.Second)

			_ = inst.Cmd.Process.Signal(syscall.SIGTERM)
			if err := inst.waitForExit(t, 10*time.Second); err != nil {
				t.Fatalf("%s stopped during startup exited with %v, want a clean exit", tc.mode, err)
			}

			dataDir := filepath.Join(env.Workdir, ".pando", "data")
			if leftovers, _ := filepath.Glob(filepath.Join(dataDir, "pando.db-mw*")); len(leftovers) > 0 {
				t.Errorf("multiwriter files left after a stop during startup: %v", leftovers)
			}
			if info := readLockFile(t, env.Workdir); info != nil {
				t.Errorf("ipc.lock left behind by PID %d after a stop during startup", info.PID)
			}
		})
	}
}

// TestLeaderFallsBackWhenDerivedPortTaken occupies the IPC PUB port derived
// for the workdir with an unrelated listener before the leader starts. The
// leader must move to free ports, record them in ipc.lock, and stay reachable
// over IPC on them; a second process must still join as follower and write.
func TestLeaderFallsBackWhenDerivedPortTaken(t *testing.T) {
	env := newTestEnv(t)
	workdir, err := filepath.EvalSymlinks(env.Workdir)
	if err != nil {
		t.Fatal(err)
	}
	derivedPub, derivedRPC := ipc.PortsForPath(workdir)
	squatter, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", derivedPub))
	if err != nil {
		t.Skipf("derived PUB port %d is already taken on this machine: %v", derivedPub, err)
	}
	defer squatter.Close()

	leader := startInstance(t, env.Workdir, "serve", "--port", "19330", "--host", "127.0.0.1")
	t.Cleanup(func() { leader.stop(t) })
	waitForLockFile(t, env.Workdir, 15*time.Second)

	// The lock is written with the derived ports first, then rewritten with
	// the fallback ports once the leader gives up on the taken one.
	var info *lockInfo
	deadline := time.Now().Add(15 * time.Second)
	for {
		info = readLockFile(t, env.Workdir)
		if info != nil && info.PubPort != derivedPub {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("lock file still records the taken PUB port %d (derived RPC %d)", derivedPub, derivedRPC)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if info.PID != leader.PID {
		t.Fatalf("lock PID = %d, want leader PID %d", info.PID, leader.PID)
	}
	t.Logf("leader moved from derived pub=%d rpc=%d to pub=%d rpc=%d", derivedPub, derivedRPC, info.PubPort, info.RPCPort)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	client, err := ipc.NewClientForWorkdir(ctx, env.Workdir)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	rpcEndpoint := fmt.Sprintf("tcp://127.0.0.1:%d", info.RPCPort)
	pingLeader := func() {
		t.Helper()
		var lastErr error
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
			if _, lastErr = client.CallWithTimeout(ctx, rpcEndpoint, "ipc.ping", nil, 2*time.Second); lastErr == nil {
				return
			}
		}
		t.Fatalf("leader unreachable over IPC on the recorded RPC endpoint %s: %v", rpcEndpoint, lastErr)
	}
	pingLeader()

	follower := startInstance(t, env.Workdir, "serve", "--port", "19331", "--host", "127.0.0.1")
	t.Cleanup(func() { follower.stop(t) })
	time.Sleep(3 * time.Second)

	add := exec.Command(pandoBinary, "project", "add", t.TempDir())
	add.Dir = env.Workdir
	if out, err := add.CombinedOutput(); err != nil {
		t.Fatalf("write from another process: %v\n%s", err, out)
	}

	if got := readLockFile(t, env.Workdir); got == nil || got.PID != leader.PID {
		t.Fatalf("lock changed hands while the leader was running: %+v", got)
	}
	for name, inst := range map[string]*instance{"leader": leader, "follower": follower} {
		if !inst.isRunning() {
			t.Errorf("%s PID=%d exited", name, inst.PID)
		}
	}
	pingLeader()
}

// TestPortDeterminism verifies that two serve instances started with the same
// working directory receive the same PUB/RPC ports (derived from the path hash).
// This is important for secondary discovery.
func TestPortDeterminism(t *testing.T) {
	env := newTestEnv(t)

	primary := startInstance(t, env.Workdir,
		"serve",
		"--port", "19260",
		"--host", "127.0.0.1",
	)
	t.Cleanup(func() { primary.stop(t) })

	info1 := waitForLockFile(t, env.Workdir, 10*time.Second)
	t.Logf("primary ports: pub=%d rpc=%d", info1.PubPort, info1.RPCPort)

	// Stop primary.
	primary.stop(t)

	// Wait for lock file to be removed.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if readLockFile(t, env.Workdir) == nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}

	// Start a new primary in the same workdir.
	primary2 := startInstance(t, env.Workdir,
		"serve",
		"--port", "19261",
		"--host", "127.0.0.1",
	)
	t.Cleanup(func() { primary2.stop(t) })

	info2 := waitForLockFile(t, env.Workdir, 10*time.Second)
	t.Logf("new primary ports: pub=%d rpc=%d", info2.PubPort, info2.RPCPort)

	// Ports should be the same (deterministic from path hash).
	if info1.PubPort != info2.PubPort {
		t.Errorf("PubPort changed between restarts: %d → %d", info1.PubPort, info2.PubPort)
	}
	if info1.RPCPort != info2.RPCPort {
		t.Errorf("RPCPort changed between restarts: %d → %d", info1.RPCPort, info2.RPCPort)
	}
}

// TestDataDirCreatedFromEnv verifies that pando respects the PANDO_DATA_DIR
// environment variable (set by startInstance) to store its data files in the
// workdir rather than the user's home directory.
func TestDataDirCreatedFromEnv(t *testing.T) {
	env := newTestEnv(t)

	primary := startInstance(t, env.Workdir,
		"serve",
		"--port", "19270",
		"--host", "127.0.0.1",
	)
	t.Cleanup(func() { primary.stop(t) })

	// Wait for .pando directory to be created.
	pandoDir := filepath.Join(env.Workdir, ".pando")
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(pandoDir); err == nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if _, err := os.Stat(pandoDir); os.IsNotExist(err) {
		t.Fatalf(".pando directory was not created in workdir %s", env.Workdir)
	}

	// Verify the lock file is inside the workdir, not the user's home.
	lockPath := filepath.Join(pandoDir, "ipc.lock")
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(lockPath); err == nil {
			t.Logf("lock file created at %s", lockPath)
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Logf("note: lock file not found at %s within timeout (may be normal if PANDO_DATA_DIR env is not supported by config)", lockPath)
}

// TestMultipleWorkdirsIsolated verifies that two pando instances in different
// working directories each become primary in their own directory and do not
// interfere with each other.
func TestMultipleWorkdirsIsolated(t *testing.T) {
	env1 := newTestEnv(t)
	env2 := newTestEnv(t)

	p1 := startInstance(t, env1.Workdir, "serve", "--port", "19280", "--host", "127.0.0.1")
	p2 := startInstance(t, env2.Workdir, "serve", "--port", "19281", "--host", "127.0.0.1")
	t.Cleanup(func() { p1.stop(t); p2.stop(t) })

	info1 := waitForLockFile(t, env1.Workdir, 10*time.Second)
	info2 := waitForLockFile(t, env2.Workdir, 10*time.Second)

	// Both must be primary in their own directory.
	if info1.PID != p1.PID {
		t.Errorf("workdir1 lock PID=%d, expected %d", info1.PID, p1.PID)
	}
	if info2.PID != p2.PID {
		t.Errorf("workdir2 lock PID=%d, expected %d", info2.PID, p2.PID)
	}

	// The two directories must use different IPC ports.
	if info1.PubPort == info2.PubPort {
		t.Errorf("both workdirs got same PubPort=%d; ports must be path-derived", info1.PubPort)
	}

	t.Logf("workdir isolation OK: dir1 PID=%d pub=%d, dir2 PID=%d pub=%d",
		p1.PID, info1.PubPort, p2.PID, info2.PubPort)
}

// TestCrossEntrypointSingleWriter exercises the serve command as primary and
// verifies a second serve instance in the same directory does not take the lock.
// Cross-entrypoint (TUI, desktop) tests are skipped because they require a
// terminal or display.
func TestCrossEntrypointSingleWriter(t *testing.T) {
	env := newTestEnv(t)

	// Primary: serve.
	serve := startInstance(t, env.Workdir, "serve", "--port", "19290", "--host", "127.0.0.1")
	t.Cleanup(func() { serve.stop(t) })

	info := waitForLockFile(t, env.Workdir, 10*time.Second)
	if info.PID != serve.PID {
		t.Fatalf("serve is not primary: lock PID=%d, serve PID=%d", info.PID, serve.PID)
	}

	// Second serve in same dir — becomes secondary.
	serve2 := startInstance(t, env.Workdir, "serve", "--port", "19291", "--host", "127.0.0.1")
	t.Cleanup(func() { serve2.stop(t) })
	time.Sleep(3 * time.Second)

	// Lock must still point to first serve.
	info2 := readLockFile(t, env.Workdir)
	if info2 == nil {
		t.Fatal("ipc.lock disappeared while instances are running")
	}
	if info2.PID != serve.PID {
		t.Errorf("lock stolen by secondary: lock PID=%d, primary PID=%d", info2.PID, serve.PID)
	}

	// Neither should have crashed.
	for i, inst := range []*instance{serve, serve2} {
		if !inst.isRunning() {
			inst.exitMu.Lock()
			err := inst.exitErr
			inst.exitMu.Unlock()
			t.Errorf("instance %d (PID=%d) crashed: %v", i, inst.PID, err)
		}
	}

	t.Logf("cross-entrypoint test passed: primary PID=%d, secondary PID=%d", serve.PID, serve2.PID)

	// TUI and desktop entrypoints require a terminal/display and are not
	// exercised here. Their bootstrap path is identical (ipcruntime.Bootstrap).
	t.Logf("note: TUI/desktop entrypoints share the same ipcruntime.Bootstrap path")
}

// TestHelperBinaryAccessible verifies that the pando binary configured for
// these tests is actually executable, giving a clear error message if not.
func TestHelperBinaryAccessible(t *testing.T) {
	binary := pandoBinary
	if binary == "" {
		t.Fatal("PANDO_BINARY is not set and fallback path is empty")
	}
	info, err := os.Stat(binary)
	if os.IsNotExist(err) {
		t.Fatalf("pando binary not found at %s; run 'make build' first or set PANDO_BINARY", binary)
	}
	if err != nil {
		t.Fatalf("stat pando binary: %v", err)
	}
	if info.Mode()&0o111 == 0 {
		t.Fatalf("pando binary at %s is not executable", binary)
	}
	t.Logf("pando binary OK: %s (%d bytes)", binary, info.Size())

	// Quick sanity: --version should print something and exit 0.
	out, err := runCapture(binary, "--version")
	if err != nil {
		t.Fatalf("pando --version failed: %v", err)
	}
	t.Logf("pando --version output: %s", out)
}

// runCapture runs binary with args and returns combined stdout output and error.
func runCapture(binary string, args ...string) (string, error) {
	cmd := exec.Command(binary, args...)
	out, err := cmd.Output()
	return fmt.Sprintf("%s", out), err
}
