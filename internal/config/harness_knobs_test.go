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
