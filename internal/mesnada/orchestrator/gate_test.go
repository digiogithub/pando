//go:build !windows

package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/cronjob"
	"github.com/digiogithub/pando/internal/hostgate"
	"github.com/digiogithub/pando/pkg/mesnada/models"
)

var errGateClosed = errors.New("sign in first")

// gatedOrchestrator returns an orchestrator whose claude engine is a script that
// records that it ran and then sleeps, and the switch that closes the gate.
func gatedOrchestrator(t *testing.T) (o *Orchestrator, closed *atomic.Bool, ran string) {
	t.Helper()
	dir := t.TempDir()
	ran = filepath.Join(dir, "ran")
	script := "#!/bin/sh\necho $$ > '" + ran + ".tmp' && mv '" + ran + ".tmp' '" + ran + "'\nexec sleep 60\n"
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	closed = new(atomic.Bool)
	hostgate.Set(func(context.Context) error {
		if closed.Load() {
			return errGateClosed
		}
		return nil
	})
	t.Cleanup(func() { hostgate.Set(nil) })

	o, err := New(Config{
		StorePath:  filepath.Join(dir, "tasks.json"),
		LogDir:     filepath.Join(dir, "logs"),
		EnginesDir: filepath.Join(dir, "engines"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = o.Shutdown() })
	return o, closed, ran
}

// TestAClosedGateRefusesASpawn covers the tool, the HTTP API and the cron jobs,
// which all go through Spawn.
func TestAClosedGateRefusesASpawn(t *testing.T) {
	o, closed, ran := gatedOrchestrator(t)
	closed.Store(true)

	req := models.SpawnRequest{Prompt: "p", WorkDir: t.TempDir(), Engine: models.EngineClaude, Background: true}
	if _, err := o.Spawn(context.Background(), req); !errors.Is(err, errGateClosed) {
		t.Fatalf("Spawn error = %v, want the gate refusal", err)
	}

	cron := cronjob.NewService(o, t.TempDir(), nil)
	if err := cron.Reload(config.CronJobsConfig{
		Jobs: []config.CronJob{{Name: "nightly", Schedule: "@daily", Prompt: "p", Engine: string(models.EngineClaude)}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := cron.RunNow(context.Background(), "nightly"); !errors.Is(err, errGateClosed) {
		t.Fatalf("cron job error = %v, want the gate refusal", err)
	}

	tasks, err := o.ListTasks(models.ListRequest{})
	if err != nil || len(tasks) != 0 {
		t.Fatalf("a refused spawn left tasks behind: %v (%v)", tasks, err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("the engine ran behind a closed gate")
	}
}

// TestATaskWhoseTurnComesAfterTheGateClosedWaits: it was accepted earlier, so it
// stays pending, is not counted as a failure and starts once the gate opens.
func TestATaskWhoseTurnComesAfterTheGateClosedWaits(t *testing.T) {
	o, closed, ran := gatedOrchestrator(t)
	task := &models.Task{ID: "task-late", Prompt: "p", WorkDir: t.TempDir(), Engine: models.EngineClaude, Status: models.TaskStatusPending, CreatedAt: time.Now()}
	closed.Store(true)
	o.startTask(task)
	o.dispatchTick()
	if task.Status != models.TaskStatusPending || task.ConsecutiveFailures != 0 || task.Error != "" {
		t.Fatalf("task = %s %q, %d failures, want it pending", task.Status, task.Error, task.ConsecutiveFailures)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("the engine ran behind a closed gate")
	}
	closed.Store(false)
	o.dispatchTick()
	waitUntil(t, "the engine to start", func() bool { _, err := os.Stat(ran); return err == nil })
}

// TestAClosedGateRefusesARelaunch before the previous output is discarded.
func TestAClosedGateRefusesARelaunch(t *testing.T) {
	o, closed, _ := gatedOrchestrator(t)
	task := &models.Task{ID: "task-done", Prompt: "p", WorkDir: t.TempDir(), Engine: models.EngineClaude, Status: models.TaskStatusCompleted, Output: "kept", CreatedAt: time.Now()}
	if err := o.store.Save(task); err != nil {
		t.Fatal(err)
	}
	closed.Store(true)
	if _, err := o.Relaunch(context.Background(), task.ID, RelaunchOptions{Force: true}); !errors.Is(err, errGateClosed) {
		t.Fatalf("Relaunch error = %v, want the gate refusal", err)
	}
	if _, err := o.Retry(context.Background(), task.ID, RetryOptions{}); !errors.Is(err, errGateClosed) {
		t.Fatalf("Retry error = %v, want the gate refusal", err)
	}
	if got, _ := o.store.Get(task.ID); got.Status != models.TaskStatusCompleted || got.Output != "kept" {
		t.Fatalf("a refused relaunch changed the task: %s %q", got.Status, got.Output)
	}
}

// blockingWarm has no warm target to offer, and says so only when told to or
// when its context ends.
type blockingWarm struct{ entered, leave, ended chan struct{} }

func (b *blockingWarm) RunWarm(ctx context.Context, _, _, _, _ string) (*WarmRunResult, error) {
	close(b.entered)
	<-b.leave
	select {
	case <-ctx.Done():
		close(b.ended)
	case <-time.After(10 * time.Second):
	}
	return nil, ErrNoWarmTarget
}

// TestAGateThatClosesDuringAWarmAttempt ends the attempt, and the cold engine
// does not start after it.
func TestAGateThatClosesDuringAWarmAttempt(t *testing.T) {
	o, closed, ran := gatedOrchestrator(t)
	warm := &blockingWarm{entered: make(chan struct{}), leave: make(chan struct{}), ended: make(chan struct{})}
	// Only the attempt's own watch is under test. The one that lists the running
	// tasks reads the pointers this goroutine writes to.
	o.releaseGate()
	o.warmResolver = warm
	o.delegation.Enabled = true
	o.delegation.ReuseWarmInstances = true
	task := &models.Task{ID: "task-warm", Prompt: "p", ProjectPath: t.TempDir(), WorkDir: t.TempDir(), Engine: models.EnginePando, Status: models.TaskStatusPending, CreatedAt: time.Now()}
	done := make(chan struct{})
	go func() { o.startTask(task); close(done) }()
	<-warm.entered
	closed.Store(true)
	close(warm.leave)
	select {
	case <-warm.ended:
	case <-time.After(8 * time.Second):
		t.Fatal("the warm run outlived the gate")
	}
	<-done
	if task.Status != models.TaskStatusPending {
		t.Fatalf("task = %s %q, want it pending", task.Status, task.Error)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("the cold engine started behind a closed gate")
	}
}

// TestAGateThatClosesCancelsRunningTasks: the subprocess does not outlive it.
func TestAGateThatClosesCancelsRunningTasks(t *testing.T) {
	o, closed, ran := gatedOrchestrator(t)
	_, err := o.Spawn(context.Background(), models.SpawnRequest{Prompt: "p", WorkDir: t.TempDir(), Engine: models.EngineClaude, Background: true})
	if err != nil {
		t.Fatal(err)
	}
	// The process is observed rather than the task: the store hands out the
	// pointer the spawner keeps writing to.
	var pid int
	waitUntil(t, "the engine to start", func() bool {
		raw, err := os.ReadFile(ran)
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(raw)))
		return err == nil
	})
	closed.Store(true)
	waitUntil(t, "the engine to be killed", func() bool {
		return syscall.Kill(pid, 0) != nil
	})
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
