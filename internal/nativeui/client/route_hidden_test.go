package client

import (
	"encoding/json"
	"testing"
)

// CORE-14: the desktop app matches hidden routes the way the server does.
func TestRouteHidden(t *testing.T) {
	hidden := []string{"orchestrator", "/ext/memory/"}
	for route, want := range map[string]bool{
		"/orchestrator":    true,
		"/Orchestrator/42": true,
		"/ext/memory":      true,
		"/ext":             false,
		"/logs":            false,
		"":                 false,
	} {
		if got := RouteHidden(hidden, route); got != want {
			t.Errorf("RouteHidden(%q) = %v, want %v", route, got, want)
		}
	}
	var p UIPolicy
	if err := json.Unmarshal([]byte(`{"hiddenRoutes":["logs"]}`), &p); err != nil || len(p.HiddenRoutes) != 1 {
		t.Fatalf("hiddenRoutes not decoded: %v %+v", err, p)
	}
}
