package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/search"
)

func TestReadTextFileLongLineNoError(t *testing.T) {
	long := strings.Repeat("z", 300*1024)
	out, n, err := readTextFile([]byte("a\n"+long+"\nb\n"), 0, 10)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != 3 {
		t.Fatalf("lines = %d", n)
	}
	lines := strings.Split(out, "\n")
	if len(lines) != 3 || len(lines[1]) != MaxLineLength+3 || lines[2] != "b" {
		t.Fatalf("unexpected output (%d lines, second %d)", len(lines), len(lines[1]))
	}
}

func TestGrepFilesWithMatchesPrintsOnlyPaths(t *testing.T) {
	re := regexp.MustCompile("x")
	fm := []search.FileMatch{{Path: "/a/b.go", Lines: []search.LineMatch{{LineNum: 3, Text: "secret x line"}}}}
	out := formatGrepOutput(fm, search.OutputModeFiles, false)
	if strings.Contains(out, "secret") || strings.Contains(out, ":3:") || !strings.Contains(out, "/a/b.go\n") {
		t.Fatalf("unexpected output %q", out)
	}
	_ = re
}

func TestGrepContentTruncatesLongLines(t *testing.T) {
	fm := []search.FileMatch{{Path: "/f", Lines: []search.LineMatch{{LineNum: 1, Text: strings.Repeat("q", 5000)}}}}
	out := formatGrepOutput(fm, search.OutputModeContent, false)
	if len(out) > 1000 || !strings.Contains(out, "line truncated") {
		t.Fatalf("not truncated: %d", len(out))
	}
}

func TestToolDescriptionsNoScaffolding(t *testing.T) {
	for name, d := range map[string]string{"grep": grepDescription, "glob": globDescription} {
		for _, bad := range []string{"WHEN TO USE", "HOW TO USE", "TIPS:"} {
			if strings.Contains(d, bad) {
				t.Errorf("%s description still contains %q", name, bad)
			}
		}
	}
}

func runEditAll(t *testing.T, path, oldS, newS string, all bool) ToolResponse {
	t.Helper()
	ctx := context.WithValue(rhCtx(), MessageIDContextKey, "msg-1")
	in, _ := json.Marshal(EditParams{FilePath: path, OldString: oldS, NewString: newS, ReplaceAll: all})
	resp, err := newTestEdit(t).Run(ctx, ToolCall{ID: "c1", Name: EditToolName, Input: string(in)})
	if err != nil {
		t.Fatalf("edit run: %v", err)
	}
	return resp
}

func TestEditReplaceAll(t *testing.T) {
	wd := setupReadHistory(t)
	orig := "foo a\nbar\nfoo b\nfoo c\n"
	p := writeTemp(t, wd, "ra.txt", orig)
	installSource(viewRead(t, "view", p, orig, time.Now().Add(time.Minute)))
	resp := runEditAll(t, p, "foo", "baz", true)
	if resp.IsError || !strings.Contains(resp.Content, "3 occurrences") {
		t.Fatalf("resp: %v %q", resp.IsError, resp.Content)
	}
	data, _ := os.ReadFile(p)
	if string(data) != "baz a\nbar\nbaz b\nbaz c\n" {
		t.Fatalf("file = %q", data)
	}
}

func TestEditReplaceAllExactOnlyAndAmbiguityHint(t *testing.T) {
	wd := setupReadHistory(t)
	orig := "foo  \nx\nfoo  \n"
	p := writeTemp(t, wd, "rb.txt", orig)
	installSource(viewRead(t, "view", p, orig, time.Now().Add(time.Minute)))
	// Fuzzy (trailing-whitespace) match must not apply with replace_all.
	resp := runEditAll(t, p, "foo\nx", "y", true)
	if !resp.IsError {
		t.Fatalf("expected not-found error, got %q", resp.Content)
	}
	resp = runEditAll(t, p, "foo", "y", false)
	if !resp.IsError || !strings.Contains(resp.Content, "matches 2 locations") || !strings.Contains(resp.Content, "replace_all") {
		t.Fatalf("expected ambiguity hint, got %q", resp.Content)
	}
	if d, _ := os.ReadFile(p); string(d) != orig {
		t.Fatalf("file modified: %q", d)
	}
}

func TestResolveWaitTimeout(t *testing.T) {
	cases := map[string]time.Duration{"": defaultWaitTaskTimeout, "0s": defaultWaitTaskTimeout, "5m": 5 * time.Minute, "5h": maxWaitTaskTimeout}
	for in, want := range cases {
		got, err := resolveWaitTimeout(in)
		if err != nil || got != want {
			t.Errorf("%q: got %v, %v want %v", in, got, err, want)
		}
	}
	if _, err := resolveWaitTimeout("junk"); err == nil {
		t.Error("expected error for invalid timeout")
	}
}

var _ = filepath.Join
