package tools

import (
	"errors"
	"testing"

	"github.com/digiogithub/pando/internal/permission"
)

func TestIsReadOnlyCommand(t *testing.T) {
	for command, want := range map[string]bool{
		"ls":                              true,
		"ls -la /tmp\n":                   true,
		"git status":                      true,
		"go test ./... 2>&1":              true,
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
