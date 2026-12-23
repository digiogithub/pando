package search

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestLineScannerLongLines(t *testing.T) {
	long := strings.Repeat("x", 3*MaxScanLineBytes)
	sc := NewLineScanner(strings.NewReader("a\r\n"+long+"\nlast"), 0)
	var got []string
	for sc.Scan() {
		got = append(got, sc.Text())
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0] != "a" || len(got[1]) != MaxScanLineBytes || got[2] != "last" {
		t.Fatalf("unexpected lines: %d %v", len(got), len(got[1]))
	}
}

func TestSearchFilesHandlesLongLines(t *testing.T) {
	dir := t.TempDir()
	content := "needle first\n" + strings.Repeat("y", 200*1024) + "\nneedle last\n"
	if err := os.WriteFile(filepath.Join(dir, "big.txt"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile("needle")
	for _, mode := range []OutputMode{OutputModeContent, OutputModeCount} {
		res, _, err := SearchFiles(context.Background(), WalkOptions{
			RootPath: dir, Pattern: re, SearchOpts: SearchOptions{Pattern: re, OutputMode: mode},
		})
		if err != nil || len(res) != 1 {
			t.Fatalf("mode %v: %v %v", mode, res, err)
		}
		if mode == OutputModeCount && res[0].Count != 2 {
			t.Fatalf("count = %d", res[0].Count)
		}
		if mode == OutputModeContent && len(res[0].Lines) != 2 {
			t.Fatalf("lines = %d", len(res[0].Lines))
		}
	}
}
