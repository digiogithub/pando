package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestGateStatusReadsTheState: the desktop reads the same route the WebUI does.
func TestGateStatusReadsTheState(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != PathGateStatus {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ready":false,"reason":"signin_required","title":"Sign in","message":"Sign in to continue.",` +
			`"link":"https://control.example/device","action":{"label":"Sign in","route":"/api/ext/control/login"}}`))
	}))
	defer srv.Close()
	c, err := New(Options{BaseURL: srv.URL, Token: "t"})
	if err != nil {
		t.Fatal(err)
	}
	st, err := c.GateStatus(context.Background())
	if err != nil {
		t.Fatalf("GateStatus: %v", err)
	}
	if st.Ready || st.Reason != "signin_required" || st.Title != "Sign in" || st.Action == nil || st.Action.Route != "/api/ext/control/login" {
		t.Errorf("state = %+v", st)
	}
}

// TestRunGateActionPostsToTheExtensionRouteOnly: only the extension's own routes
// are open while the gate is closed, so only they are posted to.
func TestRunGateActionPostsToTheExtensionRouteOnly(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	c, err := New(Options{BaseURL: srv.URL, Token: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RunGateAction(context.Background(), GateAction{Label: "Sign in", Route: "/api/ext/control/login"}); err != nil {
		t.Fatalf("RunGateAction: %v", err)
	}
	if len(got) != 1 || got[0] != "POST /api/ext/control/login" {
		t.Errorf("requests = %v", got)
	}
	err = c.RunGateAction(context.Background(), GateAction{Route: "/api/v1/sessions"})
	if err == nil || !strings.Contains(err.Error(), "not an extension route") {
		t.Errorf("error = %v, want a refusal", err)
	}
	if len(got) != 1 {
		t.Errorf("a route outside /api/ext/ was posted to: %v", got)
	}
}

// TestSafeGateLinkKeepsOnlyHttpLinks: the link comes from an extension.
func TestSafeGateLinkKeepsOnlyHttpLinks(t *testing.T) {
	if got := SafeGateLink("https://control.example/device?user_code=AB"); got != "https://control.example/device?user_code=AB" {
		t.Errorf("https link = %q", got)
	}
	for _, bad := range []string{"javascript:alert(1)", "file:///etc/passwd", "data:text/html,x", "not a url", ""} {
		if got := SafeGateLink(bad); got != "" {
			t.Errorf("SafeGateLink(%q) = %q, want none", bad, got)
		}
	}
}
