package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMCPEndpointBuildsOnceLazily(t *testing.T) {
	builds := 0
	e := &mcpEndpoint{build: func() http.Handler {
		builds++
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	}}
	if builds != 0 {
		t.Fatal("built before the first request")
	}
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, MCPPath, nil))
		if rec.Code != http.StatusTeapot {
			t.Fatalf("status %d", rec.Code)
		}
	}
	if builds != 1 {
		t.Fatalf("built %d times", builds)
	}

	nilEndpoint := &mcpEndpoint{build: func() http.Handler { return nil }}
	rec := httptest.NewRecorder()
	nilEndpoint.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, MCPPath, nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil handler: status %d", rec.Code)
	}
}

func TestBearerTokenOnlyOnMCPPath(t *testing.T) {
	s := &Server{token: "secret"}
	mcp := httptest.NewRequest(http.MethodPost, MCPPath, nil)
	mcp.Header.Set("Authorization", "Bearer secret")
	if !s.hasValidToken(mcp) {
		t.Fatal("bearer refused on the MCP path")
	}
	other := httptest.NewRequest(http.MethodGet, "/api/v1/sessions", nil)
	other.Header.Set("Authorization", "Bearer secret")
	if s.hasValidToken(other) {
		t.Fatal("bearer accepted outside the MCP path")
	}
	wrong := httptest.NewRequest(http.MethodPost, MCPPath, nil)
	wrong.Header.Set("Authorization", "Bearer nope")
	if s.hasValidToken(wrong) {
		t.Fatal("wrong bearer accepted")
	}
}
