package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/digiogithub/pando/pkg/extension"
)

// TestGateOpenPathIsAnAllowlist: what stays reachable while the gate is closed
// is exactly what a frontend and the opening step need; the routes that run
// tools, read files or call models are not on it.
func TestGateOpenPathIsAnAllowlist(t *testing.T) {
	open := []string{
		"/", "/assets/app.js", "/health",
		TokenPath,
		"/api/v1/version",
		"/api/v1/gate/status",
		"/api/v1/config/ui-policy",
		"/api/v1/config/events",
		"/api/v1/extensions/ui",
		"/api/v1/extensions/host",
		"/api/ext/identity/login",
	}
	for _, p := range open {
		if !gateOpenPath(p) {
			t.Errorf("gateOpenPath(%q) = false, want open", p)
		}
	}
	guarded := []string{
		"/api/v1/sessions",
		"/api/v1/sessions/abc/messages",
		"/api/v1/terminal/exec",
		"/api/v1/files",
		"/api/v1/orchestrator/tasks",
		"/api/v1/config",
		"/api/v1/versions",
		"/api/v1/version-x",
		"/api/v1/gate",
		"/api/extension",
		"/api/v1/remembrances/search",
	}
	for _, p := range guarded {
		if gateOpenPath(p) {
			t.Errorf("gateOpenPath(%q) = true, want guarded", p)
		}
	}
}

// TestGateMiddlewareWithNoGateServesEverything: a plain host is untouched.
func TestGateMiddlewareWithNoGateServesEverything(t *testing.T) {
	s := &Server{}
	h := s.gateMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/sessions", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want the handler's 204 with no gate", rec.Code)
	}
}

func TestGateRefusalBodyNamesTheReason(t *testing.T) {
	body, err := json.Marshal(gateRefusal{Error: "startup_gate_closed"})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got["error"] != "startup_gate_closed" {
		t.Errorf("body = %s, want the error code", body)
	}
	if got["ready"] != false {
		t.Errorf("body = %s, want ready=false flattened beside the error", body)
	}
}

// TestClosedGateRefusesGuardedRoutesWith403AndTheReason: the status is 403
// (a 401 would make the WebUI wipe its token and reload in a loop), the body
// carries the reason, and the open routes keep answering.
func TestClosedGateRefusesGuardedRoutesWith403AndTheReason(t *testing.T) {
	s := &Server{gateState: func() extension.GateState {
		return extension.GateState{Reason: "signin_required", Title: "Sign in", Message: "Sign in to continue."}
	}}
	reached := 0
	h := s.gateMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached++
		w.WriteHeader(http.StatusNoContent)
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/sessions", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if reached != 0 {
		t.Error("a guarded route reached its handler with the gate closed")
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["error"] != "startup_gate_closed" || body["reason"] != "signin_required" || body["message"] != "Sign in to continue." {
		t.Errorf("body = %v, want the error code, the reason and the message", body)
	}

	for _, p := range []string{"/api/v1/gate/status", "/api/ext/identity/login", "/api/v1/version", "/health", "/"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusNoContent {
			t.Errorf("%s status = %d, want it served while the gate is closed", p, rec.Code)
		}
	}
}

// TestGateStatusReportsTheState: a frontend learns that the gate is closed, and
// why, from an open route.
func TestGateStatusReportsTheState(t *testing.T) {
	s := &Server{gateState: func() extension.GateState {
		return extension.GateState{Reason: "signin_required", Link: "https://control.example/device"}
	}}
	rec := httptest.NewRecorder()
	s.handleGateStatus(rec, httptest.NewRequest(http.MethodGet, "/api/v1/gate/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var got extension.GateState
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Ready || got.Reason != "signin_required" || got.Link == "" {
		t.Errorf("status = %+v", got)
	}
}
