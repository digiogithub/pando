package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/permission"
)

func autoApproveCall(t *testing.T, s *Server, method, body string) map[string]any {
	t.Helper()
	req := httptest.NewRequest(method, "/api/v1/sessions/s1/auto-approve", strings.NewReader(body))
	req.SetPathValue("id", "s1")
	rec := httptest.NewRecorder()
	if method == http.MethodPost {
		s.handleSetAutoApprove(rec, req)
	} else {
		s.handleGetAutoApprove(rec, req)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("%s %s: status %d: %s", method, body, rec.Code, rec.Body)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out
}

func TestAutoApproveExplicitApprovalField(t *testing.T) {
	s := newResumeTestServer(newResumeFakeAgent())

	steps := []struct {
		body              string
		enabled, explicit bool
	}{
		{`{"enabled":true}`, true, false},
		{`{"enabled":true,"explicitApproval":true}`, true, true},
		// Omitted: the flag survives turning auto-approve off and on.
		{`{"enabled":false}`, false, true},
		{`{"enabled":true}`, true, true},
		{`{"enabled":true,"explicitApproval":false}`, true, false},
	}
	for _, step := range steps {
		for _, got := range []map[string]any{
			autoApproveCall(t, s, http.MethodPost, step.body),
			autoApproveCall(t, s, http.MethodGet, ""),
		} {
			if got["sessionId"] != "s1" || got["enabled"] != step.enabled || got["explicitApproval"] != step.explicit {
				t.Fatalf("after %s: state = %v, want enabled=%v explicitApproval=%v", step.body, got, step.enabled, step.explicit)
			}
		}
	}
}

// A dangerous command must reach the client, flagged, through /pending while an
// ordinary request of the same auto-approved session is granted silently.
func TestExplicitApprovalSessionPromptsAndPendingCarriesFlags(t *testing.T) {
	s := newResumeTestServer(newResumeFakeAgent())
	autoApproveCall(t, s, http.MethodPost, `{"enabled":true,"explicitApproval":true}`)

	if !s.app.Permissions.RequestWithContext(t.Context(), permission.CreatePermissionRequest{
		SessionID: "s1", ToolName: "bash", Action: "execute", Path: "/tmp/x",
	}) {
		t.Fatal("ordinary request must be auto-approved")
	}

	done := make(chan bool, 1)
	go func() {
		done <- s.app.Permissions.RequestWithContext(t.Context(), permission.CreatePermissionRequest{
			SessionID: "s1", ToolName: "bash", Action: "execute", Path: "/tmp/x",
			RequireExplicitApproval: true, NeverAutoApprove: false,
			Justification: "why", GrantKey: "key",
		})
	}()
	waitUntil(t, func() bool { return len(s.app.Permissions.PendingRequests("s1")) == 1 })

	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/s1/pending", nil)
	req.SetPathValue("id", "s1")
	rec := httptest.NewRecorder()
	s.handleSessionPending(rec, req)
	var body struct {
		Permissions []map[string]any `json:"permissions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Permissions) != 1 {
		t.Fatalf("permissions = %v, want one", body.Permissions)
	}
	p := body.Permissions[0]
	if p["require_explicit_approval"] != true || p["never_auto_approve"] != false ||
		p["justification"] != "why" || p["grant_key"] != "key" {
		t.Fatalf("pending permission lacks the flags: %v", p)
	}

	respond := httptest.NewRecorder()
	s.handlePermissionRespond(respond, httptest.NewRequest(http.MethodPost, "/api/v1/permissions/respond",
		strings.NewReader(`{"id":"`+p["id"].(string)+`","sessionId":"s1","action":"deny"}`)))
	select {
	case approved := <-done:
		if approved {
			t.Fatal("denied request reported approved")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("request still blocked after the answer")
	}
}
