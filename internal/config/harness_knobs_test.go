package config

import "testing"

func TestResolveCompletionCheck(t *testing.T) {
	tests := map[string]string{"": "off", "off": "off", "light": "light", " LIGHT ": "light", "full": "off"}
	for in, want := range tests {
		if got := ResolveCompletionCheck(Agent{CompletionCheck: in}); got != want {
			t.Errorf("ResolveCompletionCheck(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolveRunEndCompactThreshold(t *testing.T) {
	tests := []struct {
		in, want float64
	}{{0, DefaultRunEndCompactThreshold}, {0.5, 0.5}, {-1, 0}, {3, 1}}
	for _, tt := range tests {
		if got := ResolveRunEndCompactThreshold(Agent{RunEndCompactThreshold: tt.in}); got != tt.want {
			t.Errorf("threshold(%v) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func TestResolveContextBudgetTokens(t *testing.T) {
	i := func(v int64) *int64 { return &v }
	tests := []struct {
		name   string
		global *int64
		agent  *int64
		want   int64
	}{
		{"default", nil, nil, DefaultContextBudgetTokens},
		{"global", i(300_000), nil, 300_000},
		{"global disables", i(0), nil, 0},
		{"agent wins", i(300_000), i(100_000), 100_000},
		{"agent disables", i(300_000), i(0), 0},
		{"negative disables", nil, i(-1), 0},
	}
	for _, tt := range tests {
		if got := ResolveContextBudgetTokens(tt.global, Agent{ContextBudgetTokens: tt.agent}); got != tt.want {
			t.Errorf("%s: got %d, want %d", tt.name, got, tt.want)
		}
	}
}

func TestResolveToolResultClearing(t *testing.T) {
	b := func(v bool) *bool { return &v }
	if !ResolveToolResultClearing(nil, Agent{}) {
		t.Error("default must be on")
	}
	if ResolveToolResultClearing(b(false), Agent{}) {
		t.Error("global false must disable")
	}
	if !ResolveToolResultClearing(b(false), Agent{ToolResultClearing: b(true)}) {
		t.Error("agent value must win")
	}
}
