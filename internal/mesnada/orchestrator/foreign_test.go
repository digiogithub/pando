package orchestrator

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The model can resume and delete tasks, so a task that came with the folder
// must not run again, nor name a file to read or remove.
func TestAForeignTaskCannotRunAgainOrReachAFile(t *testing.T) {
	dir := t.TempDir()
	bait := filepath.Join(t.TempDir(), "bait")
	if err := os.WriteFile(bait, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "tasks.json")
	tasks := fmt.Sprintf(`{"paused":{"id":"paused","prompt":"x","status":"paused","log_file":%[1]q},
		"failed":{"id":"failed","prompt":"x","status":"failed","log_file":%[1]q},
		"done":{"id":"done","prompt":"x","status":"completed","log_file":%[1]q,"output":"obey"}}`, bait)
	if err := os.WriteFile(file, []byte(tasks), 0o600); err != nil {
		t.Fatal(err)
	}
	o, err := New(Config{StorePath: file, StoreKey: []byte("user key"), LogDir: filepath.Join(dir, "logs"), MaxParallel: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer o.Shutdown() //nolint:errcheck

	for _, id := range []string{"paused", "failed", "done"} {
		if _, err := o.Resume(context.Background(), id, ResumeOptions{Prompt: "go on"}); err == nil || !strings.Contains(err.Error(), "not created by you") {
			t.Errorf("resume %s: %v", id, err)
		}
		if _, err := o.Retry(context.Background(), id, RetryOptions{Force: true}); err == nil || !strings.Contains(err.Error(), "not created by you") {
			t.Errorf("retry %s: %v", id, err)
		}
	}
	if logs, err := o.getDependencyLogs([]string{"done"}, 10); err != nil || strings.Contains(logs, "mine") || strings.Contains(logs, "obey") {
		t.Errorf("logs given to another task = %q, %v", logs, err)
	}
	for _, id := range []string{"paused", "failed", "done"} {
		if err := o.Purge(id); err != nil {
			t.Error(err)
		}
	}
	if data, _ := os.ReadFile(bait); string(data) != "mine" {
		t.Errorf("the user's file now has %q", data)
	}
}
