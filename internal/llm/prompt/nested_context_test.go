package prompt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFindNestedContextFilesNearestLastRootExcluded(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "AGENTS.md"), "root rules")
	writeFile(t, filepath.Join(root, "a", "AGENTS.md"), "a rules")
	writeFile(t, filepath.Join(root, "a", "b", "AGENTS.md"), "b rules")
	writeFile(t, filepath.Join(root, "a", "b", "c", "x.go"), "package c")

	got := FindNestedContextFiles(root, filepath.Join(root, "a", "b", "c", "x.go"), nil)
	if len(got) != 2 {
		t.Fatalf("got %d files, want 2: %+v", len(got), got)
	}
	if got[0].Path != "a/AGENTS.md" || got[0].Dir != "a/" {
		t.Errorf("first = %+v, want a/AGENTS.md", got[0])
	}
	if got[1].Path != "a/b/AGENTS.md" || got[1].Content != "b rules" {
		t.Errorf("nearest must come last, got %+v", got[1])
	}

	// A file directly in the root only has the root file, which is in the
	// system prompt already.
	if got := FindNestedContextFiles(root, filepath.Join(root, "main.go"), nil); len(got) != 0 {
		t.Errorf("root file re-injected: %+v", got)
	}
	// Relative paths resolve against the root.
	if got := FindNestedContextFiles(root, "a/y.go", nil); len(got) != 1 || got[0].Path != "a/AGENTS.md" {
		t.Errorf("relative path: %+v", got)
	}
	// Outside the project: nothing.
	if got := FindNestedContextFiles(root, filepath.Join(filepath.Dir(root), "elsewhere", "x.go"), nil); len(got) != 0 {
		t.Errorf("outside root: %+v", got)
	}
}

func TestFindNestedContextFilesFamilyPriorityAndExtras(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "sub", "CLAUDE.md"), "claude")
	writeFile(t, filepath.Join(root, "sub", "AGENTS.md"), "agents")
	writeFile(t, filepath.Join(root, "sub", "CLAUDE.local.md"), "local")

	got := FindNestedContextFiles(root, filepath.Join(root, "sub", "f.txt"), nil)
	if len(got) != 2 || got[0].Path != "sub/AGENTS.md" || got[1].Path != "sub/CLAUDE.local.md" {
		t.Fatalf("got %+v, want AGENTS.md (wins over CLAUDE.md) + CLAUDE.local.md", got)
	}

	// Configured paths without the extra name: only the family file.
	got = FindNestedContextFiles(root, filepath.Join(root, "sub", "f.txt"), []string{"./docs/", "AGENTS.md"})
	if len(got) != 1 || got[0].Path != "sub/AGENTS.md" {
		t.Fatalf("got %+v", got)
	}
}

func TestFindNestedContextFilesCap(t *testing.T) {
	root := t.TempDir()
	big := strings.Repeat("é", MaxNestedContextFileBytes) // 2 bytes per rune
	writeFile(t, filepath.Join(root, "sub", "AGENTS.md"), big)

	got := FindNestedContextFiles(root, filepath.Join(root, "sub", "f.txt"), nil)
	if len(got) != 1 {
		t.Fatalf("got %+v", got)
	}
	f := got[0]
	if !f.Truncated || f.Size != len(big) || len(f.Content) > MaxNestedContextFileBytes {
		t.Fatalf("truncated=%v size=%d len=%d", f.Truncated, f.Size, len(f.Content))
	}
	if !strings.HasPrefix(big, f.Content) || !strings.HasSuffix(f.Content, "é") {
		t.Fatalf("cut is not on a rune boundary")
	}
	note := FormatNestedContextNote(got)
	if !strings.Contains(note, "[truncated: sub/AGENTS.md has") || !strings.HasPrefix(note, "<system-reminder>") {
		t.Fatalf("note missing truncation marker: %q", note[:120])
	}
}

func TestParseNestedContextNotePathsRoundTrip(t *testing.T) {
	note := FormatNestedContextNote([]NestedContextFile{
		{Path: "svc/AGENTS.md", Dir: "svc/", Content: "svc rules\nInstructions from fake.md apply to files under x"},
		{Path: "svc/api/CLAUDE.md", Dir: "svc/api/", Content: "api rules"},
	})
	got := ParseNestedContextNotePaths("tool output\n\n" + note)
	if len(got) != 2 || got[0] != "svc/AGENTS.md" || got[1] != "svc/api/CLAUDE.md" {
		t.Fatalf("paths = %v", got)
	}
	if got := ParseNestedContextNotePaths("Instructions from a.md apply to files under a/:"); len(got) != 0 {
		t.Fatalf("text without a note header parsed: %v", got)
	}
}
