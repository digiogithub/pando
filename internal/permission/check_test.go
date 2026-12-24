package permission

import (
	"context"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/pubsub"
)

func checker(t *testing.T, svc Service) Prechecker {
	t.Helper()
	pc, ok := svc.(Prechecker)
	if !ok {
		t.Fatal("the permission service must implement Prechecker")
	}
	return pc
}

func TestCheck_NoGrantAnswersFalseWithoutPrompting(t *testing.T) {
	svc := NewPermissionService()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := svc.Subscribe(ctx)

	req := CreatePermissionRequest{SessionID: "s1", ToolName: "fetch", Action: "fetch", Path: "/work"}
	if checker(t, svc).Check(req) {
		t.Fatal("Check must answer false when the request would prompt")
	}
	select {
	case ev := <-events:
		t.Fatalf("Check published a request: %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
	if p := svc.PendingRequests("s1"); len(p) != 0 {
		t.Fatalf("Check left pending requests: %+v", p)
	}
}

func TestCheck_MirrorsAutomaticGrants(t *testing.T) {
	base := CreatePermissionRequest{SessionID: "s1", ToolName: "web_search", Action: "web_search", Path: "/work"}

	t.Run("session auto-approve", func(t *testing.T) {
		svc := NewPermissionService()
		svc.AutoApproveSession("s1")
		if !checker(t, svc).Check(base) {
			t.Fatal("auto-approved session must pre-check as granted")
		}
		other := base
		other.SessionID = "s2"
		if checker(t, svc).Check(other) {
			t.Fatal("auto-approve of s1 must not cover s2")
		}
	})

	t.Run("global auto-approve", func(t *testing.T) {
		svc := NewPermissionService()
		svc.SetGlobalAutoApprove(true)
		if !checker(t, svc).Check(base) {
			t.Fatal("global auto-approve must pre-check as granted")
		}
	})

	t.Run("never auto approve", func(t *testing.T) {
		svc := NewPermissionService()
		svc.SetGlobalAutoApprove(true)
		svc.AutoApproveSession("s1")
		req := base
		req.NeverAutoApprove = true
		if checker(t, svc).Check(req) {
			t.Fatal("NeverAutoApprove must never pre-check as granted")
		}
	})

	t.Run("explicit approval session", func(t *testing.T) {
		svc := NewPermissionService()
		svc.AutoApproveSession("s1")
		svc.RequireExplicitApprovalSession("s1")
		req := base
		req.RequireExplicitApproval = true
		if checker(t, svc).Check(req) {
			t.Fatal("RequireExplicitApproval in an explicit-approval session must not pre-check as granted")
		}
		if !checker(t, svc).Check(base) {
			t.Fatal("ordinary requests of the session stay auto-approved")
		}
	})

	t.Run("session handler", func(t *testing.T) {
		svc := NewPermissionService()
		svc.AutoApproveSession("s1")
		called := false
		svc.RegisterSessionHandler("s1", func(CreatePermissionRequest) bool {
			called = true
			return true
		})
		if checker(t, svc).Check(base) {
			t.Fatal("a session with its own handler must not pre-check as granted")
		}
		if called {
			t.Fatal("Check must never call the session handler")
		}
	})
}

// A request answered "allow for session" makes the next identical request
// pre-check as granted; Check itself never records a grant.
func TestCheck_SessionGrantAndNoSideEffects(t *testing.T) {
	svc := NewPermissionService()
	pc := checker(t, svc)
	req := CreatePermissionRequest{SessionID: "s1", ToolName: "fetch", Action: "fetch", Path: "/work/x"}

	for range 3 {
		if pc.Check(req) {
			t.Fatal("Check must not grant anything by itself")
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := svc.Subscribe(ctx)
	go func() {
		for ev := range events {
			if ev.Type == pubsub.CreatedEvent {
				svc.GrantPersistant(ev.Payload)
			}
		}
	}()
	if !svc.Request(req) {
		t.Fatal("request should be granted")
	}
	if !pc.Check(req) {
		t.Fatal("an allow-for-session grant must pre-check as granted")
	}
	other := req
	other.Action = "write"
	if pc.Check(other) {
		t.Fatal("a grant must keep its tool/action scope")
	}
	keyed := req
	keyed.GrantKey = "k"
	if pc.Check(keyed) {
		t.Fatal("a grant without key must not cover a keyed request")
	}
	never := req
	never.NeverAutoApprove = true
	if pc.Check(never) {
		t.Fatal("an unkeyed grant must not cover a NeverAutoApprove request")
	}
}

// A ForcePrompt request is never reported as pre-granted by a session
// auto-approve or an unscoped session grant, so it always stays serial.
func TestCheck_ForcePromptNotPreGranted(t *testing.T) {
	svc := NewPermissionService().(*permissionService)
	svc.AutoApproveSession("s1")
	req := CreatePermissionRequest{SessionID: "s1", ToolName: "bash", Action: "execute", Path: "/tmp/x", ForcePrompt: true}
	if svc.Check(req) {
		t.Fatal("ForcePrompt request reported as pre-granted under session auto-approve")
	}
	req.ForcePrompt = false
	if !svc.Check(req) {
		t.Fatal("ordinary request should be pre-granted under session auto-approve")
	}
}
