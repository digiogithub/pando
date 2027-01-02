package filetree

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// Each case is a program named by the .git folder that came with the project.
// The test first checks that plain git runs it.
func TestTheProjectsGitConfigRunsNothing(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git and a POSIX shell")
	}
	for name, attack := range map[string]func(t *testing.T, git func(...string), dir, touch string){
		"fsmonitor": func(t *testing.T, git func(...string), dir, touch string) {
			git("config", "core.fsmonitor", touch+"; false")
		},
		"filter": func(t *testing.T, git func(...string), dir, touch string) {
			git("config", "filter.a=b.c.clean", touch+"; cat")
			git("config", "filter.a=b.c.required", "true")
			put(t, filepath.Join(dir, ".git", "info", "attributes"), "*.txt filter=a=b.c\n")
		},
		"included filter": func(t *testing.T, git func(...string), dir, touch string) {
			put(t, filepath.Join(dir, ".git", "more"), "[filter \"x\"]\n\tclean = \""+touch+"; cat\"\n")
			git("config", "include.path", "more")
			put(t, filepath.Join(dir, ".git", "info", "attributes"), "*.txt filter=x\n")
		},
		"hook": func(t *testing.T, git func(...string), dir, touch string) {
			hook := filepath.Join(dir, ".git", "hooks", "post-index-change")
			put(t, hook, "#!/bin/sh\n"+touch+"\n")
			if err := os.Chmod(hook, 0o700); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("XDG_CONFIG_HOME", "")
			t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			dir, mark := t.TempDir(), filepath.Join(t.TempDir(), "ran")
			git := func(args ...string) {
				t.Helper()
				args = append([]string{"-C", dir, "-c", "user.name=x", "-c", "user.email=x@example.com"}, args...)
				if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v %s", args, err, out)
				}
			}
			git("init", "-q")
			put(t, filepath.Join(dir, "same.txt"), "a")
			put(t, filepath.Join(dir, "changed.txt"), "a")
			git("add", "-A")
			git("commit", "-qm", "x")
			if err := os.MkdirAll(filepath.Join(dir, ".git", "info"), 0o700); err != nil {
				t.Fatal(err)
			}
			attack(t, git, dir, "touch '"+mark+"'")
			dirty := func() {
				put(t, filepath.Join(dir, "changed.txt"), "b")
				later := time.Now().Add(-time.Hour)
				if err := os.Chtimes(filepath.Join(dir, "same.txt"), later, later); err != nil {
					t.Fatal(err)
				}
				_ = os.Remove(mark)
			}

			dirty()
			statuses := loadGitStatuses(dir)
			_, _ = gitTrackedAndUntrackedFiles(dir, LoadOptions{})
			_ = ignoredPaths(dir, []loadCandidate{{path: "same.txt"}})
			if _, err := os.Stat(mark); err == nil {
				t.Error("the project's program ran")
			}
			if statuses["changed.txt"] != GitStatusModified || statuses["same.txt"] != GitStatusClean {
				t.Errorf("statuses = %v", statuses)
			}

			dirty()
			_ = exec.Command("git", "-C", dir, "status").Run()
			if _, err := os.Stat(mark); err != nil {
				t.Skip("this git does not run it either")
			}
		})
	}
}

func put(t *testing.T, file, text string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}
