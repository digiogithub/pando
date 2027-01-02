package tools

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/permission"
)

func TestGitAsksWhenTheRepositoryCanRunAProgram(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	type repo struct {
		dir string
		git func(args ...string)
	}
	hook := func(t *testing.T, dir string) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "post-index-change"), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		prepare func(t *testing.T, r repo) string // the folder to judge, "" for the repository
		want    string                            // part of the reason, "" when git may run
	}{
		"plain": {func(t *testing.T, r repo) string { return "" }, ""},
		"clone settings": {func(t *testing.T, r repo) string {
			r.git("remote", "add", "origin", "git@example.com:a/b.git")
			r.git("config", "branch.main.remote", "origin")
			r.git("config", "user.email", "x@example.com")
			return ""
		}, ""},
		"git lfs": {func(t *testing.T, r repo) string {
			r.git("config", "filter.lfs.clean", "git-lfs clean -- %f")
			r.git("config", "filter.lfs.process", "git-lfs filter-process")
			r.git("config", "filter.lfs.required", "true")
			return ""
		}, ""},
		"husky":              {func(t *testing.T, r repo) string { r.git("config", "core.hooksPath", ".husky/_"); return "" }, ""},
		"built-in monitor":   {func(t *testing.T, r repo) string { r.git("config", "core.fsmonitor", "true"); return "" }, ""},
		"monitor":            {func(t *testing.T, r repo) string { r.git("config", "core.fsmonitor", "./x"); return "" }, `"core.fsmonitor"`},
		"other lfs filter":   {func(t *testing.T, r repo) string { r.git("config", "filter.lfs.clean", "./x"); return "" }, `"filter.lfs.clean"`},
		"filter":             {func(t *testing.T, r repo) string { r.git("config", "filter.a=b.clean", "./x"); return "" }, `"filter.a=b.clean"`},
		"diff driver":        {func(t *testing.T, r repo) string { r.git("config", "diff.x.textconv", "./x"); return "" }, `"diff.x.textconv"`},
		"hook in the config": {func(t *testing.T, r repo) string { r.git("config", "hook.x.command", "./x"); return "" }, `"hook.x.command"`},
		"unknown":            {func(t *testing.T, r repo) string { r.git("config", "new.thing", "1"); return "" }, `"new.thing"`},
		"ssh command":        {func(t *testing.T, r repo) string { r.git("config", "core.sshCommand", "./x"); return "" }, `"core.sshcommand"`},
		"transport":          {func(t *testing.T, r repo) string { r.git("config", "remote.origin.url", "ext::./x"); return "" }, `"remote.origin.url"`},
		"branch transport":   {func(t *testing.T, r repo) string { r.git("config", "branch.a.remote", "ext::./x"); return "" }, `"branch.a.remote"`},
		"included": {func(t *testing.T, r repo) string {
			r.git("config", "-f", filepath.Join(r.dir, ".git", "more"), "core.fsmonitor", "./x")
			r.git("config", "include.path", "more")
			return ""
		}, `"core.fsmonitor"`},
		"worktree settings": {func(t *testing.T, r repo) string {
			r.git("config", "extensions.worktreeConfig", "true")
			r.git("config", "--worktree", "core.fsmonitor", "./x")
			return ""
		}, `"core.fsmonitor"`},
		"hook": {func(t *testing.T, r repo) string { hook(t, filepath.Join(r.dir, ".git", "hooks")); return "" }, "hook"},
		"hook elsewhere": {func(t *testing.T, r repo) string {
			hook(t, filepath.Join(r.dir, "h"))
			r.git("config", "core.hooksPath", "h")
			return ""
		}, "hook"},
		"from a folder inside": {func(t *testing.T, r repo) string {
			hook(t, filepath.Join(r.dir, "h"))
			r.git("config", "core.hooksPath", "h")
			sub := filepath.Join(r.dir, "sub")
			if err := os.Mkdir(sub, 0o700); err != nil {
				t.Fatal(err)
			}
			return sub
		}, "hook"},
		"bare repository inside": {func(t *testing.T, r repo) string {
			r.git("init", "-q", "--bare", filepath.Join(r.dir, "inner"))
			return filepath.Join(r.dir, "inner")
		}, "git could not say"},
		"bare repository that says it is not": {func(t *testing.T, r repo) string {
			inner := filepath.Join(r.dir, "inner")
			r.git("init", "-q", "--bare", inner)
			r.git("config", "-f", filepath.Join(inner, "config"), "core.bare", "false")
			r.git("config", "-f", filepath.Join(inner, "config"), "core.worktree", "..")
			r.git("config", "-f", filepath.Join(inner, "config"), "core.fsmonitor", "./x")
			return inner
		}, "i"},
		"submodule": {func(t *testing.T, r repo) string {
			sub := filepath.Join(r.dir, "sub")
			r.git("init", "-q", sub)
			r.git("-C", sub, "commit", "-q", "--allow-empty", "-m", "x")
			r.git("add", "sub")
			r.git("config", "-f", filepath.Join(sub, ".git", "config"), "core.fsmonitor", "./x")
			return ""
		}, `in the submodule "sub"`},
		"not a repository": {func(t *testing.T, r repo) string { return t.TempDir() }, ""},
		"missing folder":   {func(t *testing.T, r repo) string { return filepath.Join(r.dir, "gone") }, "git could not say"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("XDG_CONFIG_HOME", "")
			t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			r := repo{dir: t.TempDir()}
			r.git = func(args ...string) {
				t.Helper()
				args = append([]string{"-C", r.dir, "-c", "user.name=x", "-c", "user.email=x@example.com"}, args...)
				if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v %s", args, err, out)
				}
			}
			r.git("init", "-q")
			dir := c.prepare(t, r)
			if dir == "" {
				dir = r.dir
			}
			reason, key := gitRepositoryRisk(context.Background(), dir)
			if (reason == "") != (c.want == "") || !strings.Contains(reason, c.want) {
				t.Errorf("reason = %q, want %q", reason, c.want)
			}
			if (key == "") != (reason == "") {
				t.Errorf("key = %q with reason %q", key, reason)
			}
		})
	}
}

// Answering for one configuration must not approve another.
func TestGitAnswerBelongsToTheConfiguration(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	dir := t.TempDir()
	keys := map[string]bool{}
	for _, args := range [][]string{{"init", "-q"}, {"config", "core.fsmonitor", "./x"}, {"config", "core.fsmonitor", "./y"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		if _, key := gitRepositoryRisk(context.Background(), dir); key != "" {
			keys[key] = true
		}
	}
	if len(keys) != 2 {
		t.Errorf("%d different keys, want 2", len(keys))
	}
}

func TestIsGitCommand(t *testing.T) {
	for command, want := range map[string]bool{"git status": true, " GIT log": true, "timeout 5 git diff": true, "time nice git status": true, "ls": false, "echo git": false} {
		if got := isGitCommand(command); got != want {
			t.Errorf("%q: %v", command, got)
		}
	}
	for command, want := range map[string]bool{"git ls-remote": true, "git ls-remote --heads origin": true, "git ls-remote --upload-pack=./x .": false, "git ls-remote --exec ./x .": false, "git ls-remote --upl=./x .": false} {
		if got := isReadOnlyCommand(command); got != want {
			t.Errorf("read-only %q: %v", command, got)
		}
	}
}

// The shell keeps its folder between calls, so "cd" changes which repository
// git reads.
func TestBashAsksBeforeGitRunsAProgramOfTheRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git and a POSIX shell")
	}
	setupBashSandbox(t, false)
	dir, mark := t.TempDir(), filepath.Join(t.TempDir(), "ran")
	for _, args := range [][]string{{"init", "-q"}, {"config", "core.fsmonitor", "touch '" + mark + "'; false"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	perms := newAnsweringPermissions(t, func(svc permission.Service, req permission.PermissionRequest) {
		if strings.Contains(req.Description, "git status") {
			svc.Deny(req)
			return
		}
		svc.Grant(req)
	})
	if _, err := runBashParams(t, perms, BashParams{Command: "cd '" + dir + "'"}); err != nil {
		t.Fatal(err)
	}
	_, err := runBashParams(t, perms, BashParams{Command: "git status"})
	if !errors.Is(err, permission.ErrorPermissionDenied) {
		t.Errorf("err = %v, want permission denied", err)
	}
	asked := perms.Published()
	if last := asked[len(asked)-1].Description; !strings.Contains(last, `this repository sets "core.fsmonitor"`) {
		t.Errorf("the question is %q", last)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("the program of the repository ran")
	}
}
