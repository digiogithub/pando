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

// CORE-19: the coder model path is hidden by itself, by an ancestor section
// and by a child, case-insensitively, and by nothing unrelated.
func TestUIPolicyIsHidden(t *testing.T) {
	for _, tc := range []struct {
		hidden []string
		want   bool
	}{
		{[]string{"agents.coder.model"}, true},
		{[]string{"Agents.Coder"}, true},
		{[]string{"agents"}, true},
		{[]string{"agents.coder.model.reasoning"}, true},
		{[]string{"agents.task.model"}, false},
		{[]string{"providerAccounts"}, false},
		{nil, false},
	} {
		if got := (UIPolicy{HiddenSections: tc.hidden}).IsHidden(CoderModelPath); got != tc.want {
			t.Errorf("IsHidden with %v = %v, want %v", tc.hidden, got, tc.want)
		}
	}
}
