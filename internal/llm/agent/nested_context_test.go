package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
)

func nestedFixture(t *testing.T) (*config.Config, string) {
	t.Helper()
	root := t.TempDir()
	for path, content := range map[string]string{
		"AGENTS.md":          "root rules",
		"svc/AGENTS.md":      "svc rules",
		"svc/api/AGENTS.md":  "api rules",
		"svc/api/handler.go": "package api",
		"svc/other.go":       "package svc",
		"plain/file.go":      "package plain",
	} {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return &config.Config{WorkingDir: root}, root
}

func viewCall(path string) message.ToolCall {
	return message.ToolCall{ID: "c", Name: tools.ViewToolName, Input: `{"file_path":"` + path + `"}`}
}

func TestNestedContextNoteOncePerSessionNearestLast(t *testing.T) {
	cfg, root := nestedFixture(t)
	sid := "nested-once"
	t.Cleanup(func() { nestedCtx.forget(sid) })
	ok := tools.ToolResponse{Content: "x"}

	note := nestedContextNote(cfg, sid, viewCall(filepath.Join(root, "svc/api/handler.go")), ok)
	if !strings.Contains(note, "svc rules") || !strings.Contains(note, "api rules") {
		t.Fatalf("note = %q", note)
	}
	if strings.Contains(note, "root rules") {
		t.Fatalf("root file re-injected: %q", note)
	}
	if strings.Index(note, "svc rules") > strings.Index(note, "api rules") {
		t.Fatalf("nearest file must come last: %q", note)
	}

	// Same subtree again, and a sibling covered by an injected file: nothing new.
	if n := nestedContextNote(cfg, sid, viewCall(filepath.Join(root, "svc/api/handler.go")), ok); n != "" {
		t.Fatalf("re-injected: %q", n)
	}
	if n := nestedContextNote(cfg, sid, viewCall(filepath.Join(root, "svc/other.go")), ok); n != "" {
		t.Fatalf("re-injected svc: %q", n)
	}
	// Another session gets its own injection.
	other := "nested-once-2"
	t.Cleanup(func() { nestedCtx.forget(other) })
	if n := nestedContextNote(cfg, other, viewCall(filepath.Join(root, "svc/other.go")), ok); !strings.Contains(n, "svc rules") || strings.Contains(n, "api rules") {
		t.Fatalf("other session note = %q", n)
	}
	// After forget (compaction / deletion) it shows again.
	nestedCtx.forget(sid)
	if n := nestedContextNote(cfg, sid, viewCall(filepath.Join(root, "svc/other.go")), ok); !strings.Contains(n, "svc rules") {
		t.Fatalf("after forget note = %q", n)
	}
}

func TestNestedContextNoteTriggersAndDisabled(t *testing.T) {
	cfg, root := nestedFixture(t)
	ok := tools.ToolResponse{Content: "x"}
	file := filepath.Join(root, "svc/api/handler.go")

	cases := []struct {
		name string
		call message.ToolCall
		resp tools.ToolResponse
		want bool
	}{
		{"edit", message.ToolCall{Name: tools.EditToolName, Input: `{"file_path":"` + file + `"}`}, ok, true},
		{"multiedit alias", message.ToolCall{Name: "MultiEdit", Input: `{"file_path":"` + file + `"}`}, ok, true},
		{"write", message.ToolCall{Name: tools.WriteToolName, Input: `{"file_path":"` + file + `"}`}, ok, true},
		{"patch", message.ToolCall{Name: tools.ApplyPatchToolName, Input: `{}`},
			tools.WithResponseMetadata(ok, tools.PatchResponseMetadata{FilesChanged: []string{file}}), true},
		{"grep not a trigger", message.ToolCall{Name: "grep", Input: `{"path":"` + file + `"}`}, ok, false},
		{"glob not a trigger", message.ToolCall{Name: "glob", Input: `{"file_path":"` + file + `"}`}, ok, false},
		{"error result", viewCall(file), tools.ToolResponse{Content: "boom", IsError: true}, false},
		{"no nested file", viewCall(filepath.Join(root, "plain/file.go")), ok, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sid := "nested-trigger-" + tc.name
			t.Cleanup(func() { nestedCtx.forget(sid) })
			got := nestedContextNote(cfg, sid, tc.call, tc.resp) != ""
			if got != tc.want {
				t.Fatalf("note present = %v, want %v", got, tc.want)
			}
		})
	}

	off := false
	cfg.NestedContextFiles = &off
	sid := "nested-disabled"
	t.Cleanup(func() { nestedCtx.forget(sid) })
	if n := nestedContextNote(cfg, sid, viewCall(file), ok); n != "" {
		t.Fatalf("disabled but got %q", n)
	}
}

// dropNestedMemory discards the in-process injected set only, as a new
// process starts with: only the database survives.
func dropNestedMemory(sessionID string) {
	nestedCtx.mu.Lock()
	delete(nestedCtx.sessions, sessionID)
	delete(nestedCtx.owners, sessionID)
	nestedCtx.mu.Unlock()
}

// TestNestedContextPersistsAcrossRestart: with the database wired, a restarted
// process does not inject a file the session already saw, an edited file is
// injected once more, and a compaction (forget) re-injects after a restart.
func TestNestedContextPersistsAcrossRestart(t *testing.T) {
	cfg, root := nestedFixture(t)
	sid := "nested-persist"
	q := installFrozenPromptDB(t, sid)
	t.Cleanup(func() { nestedCtx.forget(sid) })
	ok := tools.ToolResponse{Content: "x"}
	file := viewCall(filepath.Join(root, "svc/other.go"))

	if n := nestedContextNote(cfg, sid, file, ok); !strings.Contains(n, "svc rules") {
		t.Fatalf("first touch must inject svc/AGENTS.md, got %q", n)
	}
	rows, err := q.ListSessionNestedContextFiles(context.Background(), sid)
	if err != nil || len(rows) != 1 || rows[0].AbsPath != filepath.Join(root, "svc/AGENTS.md") {
		t.Fatalf("persisted rows = %+v (%v)", rows, err)
	}

	// Restart: memory is gone, the database remembers.
	dropNestedMemory(sid)
	if n := nestedContextNote(cfg, sid, file, ok); n != "" {
		t.Fatalf("restart must not re-inject, got %q", n)
	}

	// Edited while the process is down: injected once more, then not again.
	if err := os.WriteFile(filepath.Join(root, "svc/AGENTS.md"), []byte("svc rules v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	dropNestedMemory(sid)
	if n := nestedContextNote(cfg, sid, file, ok); !strings.Contains(n, "svc rules v2") {
		t.Fatalf("edited file must be re-injected, got %q", n)
	}
	dropNestedMemory(sid)
	if n := nestedContextNote(cfg, sid, file, ok); n != "" {
		t.Fatalf("edited file must be injected once, got %q", n)
	}

	// Compaction clears the persisted set: injected again even after a restart.
	nestedCtx.forget(sid)
	dropNestedMemory(sid)
	if n := nestedContextNote(cfg, sid, file, ok); !strings.Contains(n, "svc rules v2") {
		t.Fatalf("after compaction the file must be re-injected, got %q", n)
	}
}

// TestNestedContextEditedFileWithoutStore: the content hash also applies to
// the in-memory set (no database wired).
func TestNestedContextEditedFileWithoutStore(t *testing.T) {
	cfg, root := nestedFixture(t)
	sid := "nested-edit-mem"
	t.Cleanup(func() { nestedCtx.forget(sid) })
	ok := tools.ToolResponse{Content: "x"}
	file := viewCall(filepath.Join(root, "plain/../svc/other.go"))
	if n := nestedContextNote(cfg, sid, file, ok); !strings.Contains(n, "svc rules") {
		t.Fatalf("first touch: %q", n)
	}
	if n := nestedContextNote(cfg, sid, file, ok); n != "" {
		t.Fatalf("unchanged file injected twice: %q", n)
	}
	if err := os.WriteFile(filepath.Join(root, "svc/AGENTS.md"), []byte("svc rules edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	if n := nestedContextNote(cfg, sid, file, ok); !strings.Contains(n, "svc rules edited") {
		t.Fatalf("edited file must be re-injected: %q", n)
	}
}

func viewCallID(id, path string) message.ToolCall {
	c := viewCall(path)
	c.ID = id
	return c
}

// TestNestedContextClearedResultReinjects: when tool-result clearing stubs the
// result that carried a note, the file is forgotten (memory and database) and
// the next touch injects it again; clearing an older carrier of a file that a
// later, still-visible result re-injected forgets nothing.
func TestNestedContextClearedResultReinjects(t *testing.T) {
	cfg, root := nestedFixture(t)
	sid := "nested-cleared"
	q := installFrozenPromptDB(t, sid)
	t.Cleanup(func() { nestedCtx.forget(sid) })
	ok := tools.ToolResponse{Content: "x"}
	file := filepath.Join(root, "svc/other.go")
	svc := filepath.Join(root, "svc/AGENTS.md")

	note := nestedContextNote(cfg, sid, viewCallID("c1", file), ok)
	if !strings.Contains(note, "svc rules") {
		t.Fatalf("first touch: %q", note)
	}
	// A result that carried no note forgets nothing.
	if got := nestedCtx.forgetCleared(sid, "unrelated", "plain output", root); len(got) != 0 {
		t.Fatalf("unrelated result forgot %v", got)
	}
	if n := nestedContextNote(cfg, sid, viewCallID("c2", file), ok); n != "" {
		t.Fatalf("re-injected while still in context: %q", n)
	}

	got := nestedCtx.forgetCleared(sid, "c1", "x\n\n"+note, root)
	if len(got) != 1 || got[0] != svc {
		t.Fatalf("forgotten = %v, want [%s]", got, svc)
	}
	if rows, _ := q.ListSessionNestedContextFiles(context.Background(), sid); len(rows) != 0 {
		t.Fatalf("store still has %+v", rows)
	}
	note2 := nestedContextNote(cfg, sid, viewCallID("c3", file), ok)
	if !strings.Contains(note2, "svc rules") {
		t.Fatalf("cleared note must be re-injected on the next touch: %q", note2)
	}

	// c1 is cleared again (its placeholder already counted): c3 owns the file now.
	if got := nestedCtx.forgetCleared(sid, "c1", "x\n\n"+note, root); len(got) != 0 {
		t.Fatalf("older carrier forgot a file a newer result carries: %v", got)
	}
	if n := nestedContextNote(cfg, sid, viewCallID("c4", file), ok); n != "" {
		t.Fatalf("duplicate injection: %q", n)
	}
}

// TestNestedContextClearedAfterRestartParsesNote: after a restart the carrier
// call is unknown, so the note text of the cleared result names the files.
func TestNestedContextClearedAfterRestartParsesNote(t *testing.T) {
	cfg, root := nestedFixture(t)
	sid := "nested-cleared-restart"
	q := installFrozenPromptDB(t, sid)
	t.Cleanup(func() { nestedCtx.forget(sid) })
	ok := tools.ToolResponse{Content: "x"}
	file := filepath.Join(root, "svc/api/handler.go")

	note := nestedContextNote(cfg, sid, viewCallID("c1", file), ok)
	if !strings.Contains(note, "api rules") {
		t.Fatalf("first touch: %q", note)
	}
	dropNestedMemory(sid)

	got := nestedCtx.forgetCleared(sid, "c1", "package api\n\n"+note, root)
	if len(got) != 2 {
		t.Fatalf("forgotten = %v, want svc and svc/api AGENTS.md", got)
	}
	if rows, _ := q.ListSessionNestedContextFiles(context.Background(), sid); len(rows) != 0 {
		t.Fatalf("store still has %+v", rows)
	}
	if n := nestedContextNote(cfg, sid, viewCallID("c2", file), ok); !strings.Contains(n, "svc rules") || !strings.Contains(n, "api rules") {
		t.Fatalf("must re-inject both: %q", n)
	}
}

// TestToolClearingReportsNewlyClearedResults: the clearing pass hands every
// newly cleared result to onClear once (the hook that forgets nested notes).
func TestToolClearingReportsNewlyClearedResults(t *testing.T) {
	st := &toolClearState{cleared: map[string]struct{}{}}
	var seen []string
	p := toolClearParams{limit: 1000, historyTool: true, onClear: func(tr message.ToolResult) {
		seen = append(seen, tr.ToolCallID)
	}}
	out, n := st.apply(clearHistory(12, 8000), p)
	if n == 0 || len(seen) != n {
		t.Fatalf("onClear saw %v for %d cleared", seen, n)
	}
	if want := clearedIDs(out); len(want) != len(seen) {
		t.Fatalf("seen %v, cleared %v", seen, want)
	}
	seen = nil
	if _, n := st.apply(clearHistory(12, 8000), p); n != 0 || len(seen) != 0 {
		t.Fatalf("already cleared results reported again: %v", seen)
	}
}
