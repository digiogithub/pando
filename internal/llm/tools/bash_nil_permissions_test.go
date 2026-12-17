//go:build !windows

package tools

import (
	"errors"
	"testing"

	"github.com/digiogithub/pando/internal/permission"
)

// A bash tool built without a permission service must deny a command that
// needs a permission, never panic: a missing prompt is not consent.
func TestBashWithoutAPermissionServiceDeniesInsteadOfPanicking(t *testing.T) {
	setupBashSandbox(t, false) // not enforced: an ordinary command needs the prompt

	resp, err := runBash(t, nil, "touch created.txt")
	if !errors.Is(err, permission.ErrorPermissionDenied) {
		t.Fatalf("run without a permission service: resp %+v, err %v; want ErrorPermissionDenied", resp, err)
	}
}

// The escalation path asks too, with its own call; it denies the same way.
func TestBashEscalationWithoutAPermissionServiceDenies(t *testing.T) {
	setupBashSandbox(t, true) // enforced, so an escalation is meaningful

	resp, err := runBashParams(t, nil, BashParams{
		Command:            "touch outside.txt",
		SandboxPermissions: SandboxPermissionsEscalated,
		Justification:      "writes outside the workspace",
	})
	if err == nil && !resp.IsError {
		t.Fatalf("an escalation without a permission service ran: %+v", resp)
	}
	if err != nil && !errors.Is(err, permission.ErrorPermissionDenied) {
		t.Fatalf("escalation without a permission service: err %v, want a denial", err)
	}
}
