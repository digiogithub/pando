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

// TestATaskWhoseTurnComesAfterTheGateClosedFails: it was accepted earlier, so it
// ends as failed with the reason instead of starting.
func TestATaskWhoseTurnComesAfterTheGateClosedFails(t *testing.T) {
	o, closed, ran := gatedOrchestrator(t)
	task := &models.Task{ID: "task-late", Prompt: "p", WorkDir: t.TempDir(), Engine: models.EngineClaude, Status: models.TaskStatusPending, CreatedAt: time.Now()}
	closed.Store(true)
	o.startTask(task)
	if task.Status != models.TaskStatusFailed || task.Error != errGateClosed.Error() {
		t.Fatalf("task = %s %q, want failed with the gate refusal", task.Status, task.Error)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("the engine ran behind a closed gate")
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
