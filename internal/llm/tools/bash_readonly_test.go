package tools

import (
	"errors"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/permission"
)

func TestIsReadOnlyCommand(t *testing.T) {
	for command, want := range map[string]bool{
		"ls":                              true,
		"ls -la /tmp\n":                   true,
		"git status":                      true,
		"go vet ./... 2>&1":               true,
		"ls missing 2>/dev/null":          true,
		"ls &>/dev/null":                  false,
		"ls &>x touch y":                  false,
		`echo \>& touch y`:                false,
		`echo ">"& touch y`:               false,
		"ls 2>&1 & touch y":               false,
		`git log --grep="a; b && c | d"`:  true,
		`git log --grep='a; $(b) && c'`:   true,
		`echo a\;b`:                       true,
		`echo "$HOME ${USER:-x}"`:         true,
		"ls \\\n -la":                     true,
		"touch x":                         false,
		"lsof":                            false,
		"echo x; touch y":                 false,
		"echo x;touch y":                  false,
		"git status && git push":          false,
		"ls || touch y":                   false,
		"ls | xargs rm":                   false,
		"ls & touch y":                    false,
		"ls&touch y":                      false,
		"ls\ntouch y":                     false,
		"echo $(touch y)":                 false,
		`echo "$(touch y)"`:               false,
		"echo `touch y`":                  false,
		"echo \"`touch y`\"":              false,
		"echo <(touch y)":                 false,
		"echo ${ touch y; }":              false,
		`echo "${ touch y; }"`:            false,
		`echo "${x:-$(touch y)}"`:         false,
		`echo $'\'' ; touch y #'`:         false,
		`echo "\"; touch y`:               false,
		`echo 'open`:                      false,
		`echo "a" ; touch y "b"`:          false,
		`echo "it's" ; touch y; echo "'"`: false,

		// Command wrappers are judged by the command they run, or ask.
		"timeout 10 rm -rf /tmp/x":     false,
		"timeout 10 go vet ./...":      true,
		"timeout 10 go test ./...":     false,
		"timeout -s KILL 5 git status": true,
		"timeout --signal=TERM 5 ls":   true,
		"timeout 5":                    false,
		"time go list ./...":           true,
		"time go test ./...":           false,
		"time rm x":                    false,
		"nice -n 5 go vet ./...":       true,
		"nice -n 5 go build ./...":     false,
		"nice rm x":                    false,
		"env":                          true,
		"env rm x":                     false,
		"env FOO=1 ls":                 false,
		"nohup ls":                     false,
		"xargs rm":                     false,
		"sudo ls":                      false,
		"command ls":                   false,
		"exec ls":                      false,
		"stdbuf -oL ls":                false,
		"ionice -c3 ls":                false,
		"watch ls":                     false,
		"unset PATH":                   false,
		"ls-evil":                      false,

		// Output redirection to a file asks.
		"echo x > ~/.bashrc":                 false,
		"echo key >> ~/.ssh/authorized_keys": false,
		"echo x >| f":                        false,
		"echo x>f":                           false,
		"ls 2>err.log":                       false,
		"ls >&f":                             false,
		"ls <>f":                             false,
		`echo x > "/dev/null"`:               false,
		"ls > /dev/null 2>&1":                true,
		"ls >/dev/null":                      true,
		"ls 1>&2":                            true,
		"go vet ./... 2>&1 >/dev/null":       true,
		"cat < input.txt":                    false, // cat is not listed

		// Process control and code generation/execution ask.
		"kill -9 1":                         false,
		"killall pando":                     false,
		"pkill pando":                       false,
		"go run .":                          false,
		"go generate ./...":                 false,
		"go install ./cmd/x":                false,
		"go clean -cache":                   false,
		"go fmt ./...":                      false,
		"go mod tidy":                       false,
		"go mod graph":                      true,
		"go build -o /tmp/x .":              false,
		"go build -o=/tmp/x .":              false,
		"go test -exec 'rm -rf ~' ./...":    false,
		"go test -toolexec=x ./...":         false,
		"go vet -vettool=/tmp/x ./...":      false,
		"go test -coverprofile=c.out ./...": false,
		"go env -w GOFLAGS=-x":              false,
		"go env GOPATH":                     true,

		// Go subcommands that run repo code, write files or fetch modules ask.
		"go test ./...":                 false,
		"go test -run TestX ./pkg":      false,
		"go build ./...":                false,
		"go tool pprof x":               false,
		"go mod download":               false,
		"go mod vendor":                 false,
		"go get example.com/x":          false,
		"go vet ./...":                  true,
		"go list -m all":                true,
		"go doc fmt.Println":            true,
		"go version":                    true,
		"gofmt -l .":                    true,
		"gofmt -d ./internal":           true,
		"gofmt -s -l .":                 true,
		"gofmt -ls .":                   true,
		"gofmt -w .":                    false,
		"gofmt -l -w .":                 false,
		"gofmt -lw .":                   false,
		"gofmt .":                       false,
		"gofmt -cpuprofile=/tmp/p -l .": false,
		"gofmt -r 'a -> b' -l .":        false,
		"gofmt --l .":                   false,

		// Other ecosystems' build/test runners are not listed: they run repo code.
		"npm test":         false,
		"npm run build":    false,
		"bun run test":     false,
		"bun test":         false,
		"cargo test":       false,
		"cargo build":      false,
		"make":             false,
		"make test":        false,
		"pytest":           false,
		"python -m pytest": false,
		"yarn test":        false,
		"pnpm test":        false,

		// Mutating git subcommands ask.
		"git branch -D x":                       false,
		"git branch -d x":                       false,
		"git branch --delete x":                 false,
		"git branch -m a b":                     false,
		"git branch -f main HEAD~1":             false,
		"git branch newbranch":                  false,
		"git branch --set-upstream-to=o/m":      false,
		"git branch":                            true,
		"git branch -a":                         true,
		"git branch -vv":                        true,
		"git branch --list 'feat/*'":            true,
		"git branch --contains HEAD":            true,
		"git tag -d v1":                         false,
		"git tag v2":                            false,
		"git tag -a v2 -m x":                    false,
		"git tag":                               true,
		"git tag -l 'v1.*'":                     true,
		"git remote add x url":                  false,
		"git remote remove origin":              false,
		"git remote set-url origin u":           false,
		"git remote -v":                         true,
		"git remote get-url origin":             true,
		"git diff --output=/tmp/x":              false,
		`git log "--output=x"`:                  false,
		"git grep -O foo":                       false,
		"git grep --open-files-in-pager=vi foo": false,
		"git grep foo":                          true,
		"git config --get --add a b":            false,
		"git reset --hard":                      false,
		"git clean -fdx":                        false,
		"git push":                              false,
		"git checkout -- .":                     false,
		"git restore .":                         false,
		"git rebase main":                       false,
		"date -s 2020-01-01":                    false,
		"hostname evil":                         false,
		"hostname -s":                           true,
	} {
		if got := isReadOnlyCommand(command); got != want {
			t.Errorf("isReadOnlyCommand(%q) = %v, want %v", command, got, want)
		}
	}
}

// A chained command asks in every session, not only in explicit-approval ones.
func TestBashChainedCommandBehindReadOnlyPrefixPrompts(t *testing.T) {
	setupBashSandbox(t, false)
	perms := newAnsweringPermissions(t, func(svc permission.Service, req permission.PermissionRequest) {
		svc.Deny(req)
	})

	_, err := runBashParams(t, perms, BashParams{Command: "echo x; true"})
	if !errors.Is(err, permission.ErrorPermissionDenied) {
		t.Fatalf("err = %v, want permission denied", err)
	}
	if n := len(perms.Published()); n != 1 {
		t.Fatalf("published = %d, want 1", n)
	}
	if _, err := runBashParams(t, perms, BashParams{Command: `echo "x; true"`}); err != nil {
		t.Fatalf("simple read-only command: %v", err)
	}
	if n := len(perms.Published()); n != 1 {
		t.Fatalf("published = %d, want no prompt for a simple read-only command", n)
	}
}

// Commands that used to pass the read-only list now prompt in a normal session
// (no explicit approval).
func TestBashUnsafeCommandsPromptInNormalSession(t *testing.T) {
	setupBashSandbox(t, false)
	perms := newAnsweringPermissions(t, func(svc permission.Service, req permission.PermissionRequest) {
		svc.Deny(req)
	})
	commands := []string{
		"timeout 10 rm -rf ./nothing-here",
		"env rm ./nothing-here",
		"echo x > ~/.bashrc",
		"kill -9 1",
		"go run .",
		"git branch -D x",
		"go test ./...",
		"go build ./...",
	}
	for i, command := range commands {
		_, err := runBashParams(t, perms, BashParams{Command: command})
		if !errors.Is(err, permission.ErrorPermissionDenied) {
			t.Fatalf("%q: err = %v, want permission denied", command, err)
		}
		if n := len(perms.Published()); n != i+1 {
			t.Fatalf("%q: published = %d, want %d", command, n, i+1)
		}
	}
}

// A command matching a dangerous pattern is never auto-approved by the
// read-only list, also outside explicit-approval sessions.
func TestBashDangerousReadOnlyCommandPromptsInNormalSession(t *testing.T) {
	cfg := setupBashSandbox(t, false)
	cfg.Goal.DangerousPatterns = []string{"git status"}
	perms := newAnsweringPermissions(t, func(svc permission.Service, req permission.PermissionRequest) {
		svc.Deny(req)
	})
	_, err := runBashParams(t, perms, BashParams{Command: "git status"})
	if !errors.Is(err, permission.ErrorPermissionDenied) {
		t.Fatalf("err = %v, want permission denied", err)
	}
	if pub := perms.Published(); len(pub) != 1 || !pub[0].RequireExplicitApproval {
		t.Fatalf("published = %+v, want one explicit-approval prompt", pub)
	}
}

// A whitespace-only command is a tool error, not a panic.
func TestBashWhitespaceOnlyCommand(t *testing.T) {
	setupBashSandbox(t, false)
	for _, command := range []string{" ", "\n", "\t \n"} {
		resp, err := runBashParams(t, nil, BashParams{Command: command})
		if err != nil {
			t.Fatalf("%q: err = %v", command, err)
		}
		if !resp.IsError || resp.Content != "missing command" {
			t.Fatalf("%q: resp = %+v, want missing command error", command, resp)
		}
	}
}

func TestBannedCommandIn(t *testing.T) {
	banned := []string{"curl", "wget", "nc"}
	for command, want := range map[string]string{
		"curl https://x":              "curl",
		"timeout 5 curl https://x":    "curl",
		"timeout -s KILL 5 curl x":    "curl",
		"nice curl x":                 "curl",
		"nice -n 5 curl x":            "curl",
		"env FOO=1 curl x":            "curl",
		"env -i FOO=1 curl x":         "curl",
		"FOO=1 curl x":                "curl",
		"time wget x":                 "wget",
		"sudo -u root curl x":         "curl",
		"nohup curl x":                "curl",
		"xargs -n 1 curl < urls":      "curl",
		"/usr/bin/curl x":             "curl",
		`"curl" x`:                    "curl",
		"ls && curl x":                "curl",
		"ls; wget x":                  "wget",
		"ls | nc host 1":              "nc",
		"echo $(curl x)":              "curl",
		"echo `curl x`":               "curl",
		"(cd /tmp && curl x)":         "curl",
		"timeout 5 env curl x":        "curl",
		"ls":                          "",
		"echo curl":                   "",
		`echo "a; curl x"`:            "",
		"git log --grep='curl; wget'": "",
		"go test ./... 2>&1":          "",
		"timeout 5 go test ./...":     "",
		"grep -r curl .":              "",
	} {
		if got := bannedCommandIn(command, banned); got != want {
			t.Errorf("bannedCommandIn(%q) = %q, want %q", command, got, want)
		}
	}
}

// Banned commands behind wrappers or after a separator are rejected like a
// bare one, before any permission prompt.
func TestBashBannedCommandBehindWrapperRejected(t *testing.T) {
	setupBashSandbox(t, false)
	perms := newAnsweringPermissions(t, func(svc permission.Service, req permission.PermissionRequest) {
		svc.Grant(req)
	})
	for _, command := range []string{
		"timeout 5 curl https://example.com",
		"nice curl https://example.com",
		"env FOO=1 curl https://example.com",
		"time wget https://example.com",
		"ls && curl https://example.com",
		"ls; curl https://example.com",
		"echo x | nc example.com 80",
	} {
		resp, err := runBashParams(t, perms, BashParams{Command: command})
		if err != nil {
			t.Fatalf("%q: err = %v", command, err)
		}
		if !resp.IsError || !strings.Contains(resp.Content, "is not allowed") {
			t.Fatalf("%q: resp = %+v, want not allowed", command, resp)
		}
	}
	if n := len(perms.Published()); n != 0 {
		t.Fatalf("published = %d, want no prompt for banned commands", n)
	}
}

// A dangerous command asks even in a session in auto-approve without explicit
// approval, while an ordinary command in the same session is still
// auto-approved.
func TestBashDangerousCommandPromptsInAutoApproveSession(t *testing.T) {
	cfg := setupBashSandbox(t, false)
	cfg.Goal.DangerousPatterns = []string{"git status"}
	perms := newAnsweringPermissions(t, func(svc permission.Service, req permission.PermissionRequest) {
		svc.Deny(req)
	})
	perms.AutoApproveSession(bashSandboxSession)

	_, err := runBashParams(t, perms, BashParams{Command: "git status"})
	if !errors.Is(err, permission.ErrorPermissionDenied) {
		t.Fatalf("err = %v, want permission denied", err)
	}
	if pub := perms.Published(); len(pub) != 1 || !pub[0].RequireExplicitApproval {
		t.Fatalf("published = %+v, want one explicit-approval prompt", pub)
	}

	if _, err := runBashParams(t, perms, BashParams{Command: "true"}); err != nil {
		t.Fatalf("ordinary command in auto-approve session: %v", err)
	}
	if n := len(perms.Published()); n != 1 {
		t.Fatalf("published = %d, want no prompt for an ordinary command", n)
	}
}
