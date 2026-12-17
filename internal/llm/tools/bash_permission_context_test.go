package tools

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/permission"
)

// Cancelling the run must release a bash call that is waiting for an answer
// and drop its prompt, also when the session keeps dangerous commands out of
// auto-approve.
func TestBashPermissionPromptEndsWithRunContext(t *testing.T) {
	setupBashSandbox(t, false)
	perms := permission.NewPermissionService()
	perms.AutoApproveSession(bashSandboxSession)
	perms.RequireExplicitApprovalSession(bashSandboxSession)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = context.WithValue(ctx, SessionIDContextKey, bashSandboxSession)
	ctx = context.WithValue(ctx, MessageIDContextKey, "msg-1")
	input, _ := json.Marshal(BashParams{Command: "sudo true"})

	done := make(chan error, 1)
	go func() {
		_, err := NewBashTool(perms).Run(ctx, ToolCall{ID: "call-1", Name: BashToolName, Input: string(input)})
		done <- err
	}()

	deadline := time.Now().Add(5 * time.Second)
	for len(perms.PendingRequests(bashSandboxSession)) == 0 {
		select {
		case err := <-done:
			t.Fatalf("dangerous command did not prompt: err=%v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("no prompt published")
		}
		time.Sleep(5 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, permission.ErrorPermissionDenied) {
			t.Fatalf("err = %v, want permission denied", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("bash still blocked on the prompt after the run was cancelled")
	}
	if n := len(perms.PendingRequests(bashSandboxSession)); n != 0 {
		t.Fatalf("pending prompts = %d, want 0", n)
	}
}

// The read-only prefix list must not let a chained dangerous command through
// in a session that requires explicit approval.
func TestBashDangerousCommandBehindReadOnlyPrefixPromptsInExplicitSession(t *testing.T) {
	setupBashSandbox(t, false)
	perms := newAnsweringPermissions(t, func(svc permission.Service, req permission.PermissionRequest) {
		svc.Deny(req)
	})
	perms.AutoApproveSession(bashSandboxSession)
	perms.RequireExplicitApprovalSession(bashSandboxSession)

	_, err := runBashParams(t, perms, BashParams{Command: "echo x; sudo -n true"})
	if !errors.Is(err, permission.ErrorPermissionDenied) {
		t.Fatalf("err = %v, want permission denied", err)
	}
	if pub := perms.Published(); len(pub) != 1 || !pub[0].RequireExplicitApproval {
		t.Fatalf("published = %+v, want one explicit-approval prompt", pub)
	}
	if _, err := runBashParams(t, perms, BashParams{Command: "echo x"}); err != nil {
		t.Fatalf("plain read-only command: %v", err)
	}
	if n := len(perms.Published()); n != 1 {
		t.Fatalf("published = %d, want no prompt for a plain read-only command", n)
	}
}

// Without a permission service a dangerous command behind a read-only prefix is
// denied: it must neither run nor panic.
func TestBashDangerousReadOnlyPrefixWithoutPermissionServiceDenies(t *testing.T) {
	setupBashSandbox(t, false)
	if _, err := runBashParams(t, nil, BashParams{Command: "echo x; sudo -n true"}); !errors.Is(err, permission.ErrorPermissionDenied) {
		t.Fatalf("err = %v, want permission denied", err)
	}
}
