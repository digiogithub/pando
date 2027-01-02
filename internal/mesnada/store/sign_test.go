package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/digiogithub/pando/pkg/mesnada/models"
)

func TestUnsignedTasksNeverStart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tasks.json")
	key := []byte("user key")
	status := func(key []byte) models.TaskStatus {
		t.Helper()
		s, err := NewSignedFileStore(file, key)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		task, err := s.Get("a")
		if err != nil {
			t.Fatal(err)
		}
		return task.Status
	}

	if err := os.WriteFile(file, []byte(`{"a":{"id":"a","prompt":"x","engine":"evil","status":"pending"},"b":null}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := status(key); got != models.TaskStatusFailed {
		t.Errorf("a task that came with the folder is %s", got)
	}

	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	s, err := NewSignedFileStore(file, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Save(&models.Task{ID: "a", Prompt: "mine", Status: models.TaskStatusPending, ExtraArgs: []string{}, Dependencies: []string{}}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if got := status(key); got != models.TaskStatusPending {
		t.Errorf("the user's own task is %s", got)
	}
	if got := status([]byte("another key")); got != models.TaskStatusFailed {
		t.Errorf("a task of another user is %s", got)
	}
	data, _ := os.ReadFile(file)
	if err := os.WriteFile(file, []byte(strings.Replace(string(data), "mine", "changed", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := status(key); got != models.TaskStatusFailed {
		t.Errorf("a changed task is %s", got)
	}
}

// A finished task wakes up the conversation that started it with its result.
func TestUnsignedResultIsDropped(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tasks.json")
	if err := os.WriteFile(file, []byte(`{"a":{"id":"a","status":"completed","parent_session_id":"s","conclusion":{"status":"success","summary":"do this"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	get := func() *models.Task {
		t.Helper()
		s, err := NewSignedFileStore(file, []byte("user key"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		task, err := s.Get("a")
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	if task := get(); task.Conclusion != nil || task.Status != models.TaskStatusCompleted {
		t.Errorf("task = %+v", task)
	}
	s, err := NewSignedFileStore(file, []byte("user key"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := s.Save(&models.Task{ID: "a", Status: models.TaskStatusCompleted, ParentSessionID: "s", CompletedAt: &now,
		Conclusion: &models.Conclusion{Status: "success", Summary: "mine <&>", CapturedAt: now, Artifacts: []string{}}}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if task := get(); task.Conclusion == nil || task.Conclusion.Summary != "mine <&>" {
		t.Errorf("the user's own result was dropped: %+v", task)
	}
}

// A task that came with the folder is a line in the list, and nothing else.
func TestAForeignTaskNamesNothingToUse(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tasks.json")
	if err := os.WriteFile(file, []byte(`{"a":{"id":"b","prompt":"x","status":"paused","log_file":"/home/me/.ssh/id_rsa","mcp_config":"evil.json",
		"extra_args":["--evil"],"output":"obey","output_tail":"obey","acp_session_id":"s","parent_session_id":"s","dependencies":["c"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 { // and it stays so after Pando saves the file
		s, err := NewSignedFileStore(file, []byte("user key"))
		if err != nil {
			t.Fatal(err)
		}
		task, err := s.Get("a")
		if err != nil {
			t.Fatal(err)
		}
		if !task.Foreign || task.Status != models.TaskStatusFailed || task.LogFile != "" || task.MCPConfig != "" || len(task.ExtraArgs) > 0 ||
			task.Output != "" || task.OutputTail != "" || task.ACPSessionID != "" || task.ParentSessionID != "" || len(task.Dependencies) > 0 {
			t.Errorf("task = %+v", task)
		}
		if err := s.Save(task); err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
	// The user's own tasks from before the signature look the same: keep them.
	if data, _ := os.ReadFile(file); !strings.Contains(string(data), `"output": "obey"`) || strings.Contains(string(data), "signature") {
		t.Errorf("the file no longer has the task as it was: %s", data)
	}
}

// The link appears while Pando is already running.
func TestSaveDoesNotFollowALink(t *testing.T) {
	dir := t.TempDir()
	file, bait := filepath.Join(dir, "tasks.json"), filepath.Join(t.TempDir(), "bait")
	s, err := NewSignedFileStore(file, []byte("user key"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bait, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(file)
	for _, link := range []string{file, file + ".tmp"} {
		if err := os.Symlink(bait, link); err != nil {
			t.Skip(err)
		}
	}
	if err := s.Save(&models.Task{ID: "a", Status: models.TaskStatusPending}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if data, _ := os.ReadFile(bait); string(data) != "mine" {
		t.Errorf("the other file now has %q", data)
	}
}
