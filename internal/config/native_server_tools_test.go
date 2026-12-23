package config

import "testing"

func TestResolveNativeServerTools(t *testing.T) {
	if got := ResolveNativeServerTools(nil, Agent{}); got.Any() {
		t.Fatalf("default must be off, got %+v", got)
	}
	global := &NativeServerTools{WebSearch: true, MaxUses: 2}
	if got := ResolveNativeServerTools(global, Agent{}); !got.WebSearch || got.MaxUses != 2 {
		t.Fatalf("global not inherited: %+v", got)
	}
	agent := Agent{NativeServerTools: &NativeServerTools{WebFetch: true}}
	if got := ResolveNativeServerTools(global, agent); got.WebSearch || !got.WebFetch {
		t.Fatalf("agent block must replace the global one: %+v", got)
	}
}
