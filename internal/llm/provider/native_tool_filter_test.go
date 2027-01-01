package provider

import (
	"testing"

	"github.com/digiogithub/pando/internal/config"
)

// TestNativeToolFilter: a tool policy without web_search must not leave the
// provider's own search on.
func TestNativeToolFilter(t *testing.T) {
	prev := config.Get()
	t.Cleanup(func() { config.SetForTests(prev); SetNativeToolFilter(nil) })
	config.SetForTests(&config.Config{NativeServerTools: &config.NativeServerTools{WebSearch: true, WebFetch: true}})
	if n := nativeServerTools(config.AgentCoder); !n.WebSearch || !n.WebFetch {
		t.Fatalf("without a filter: %+v", n)
	}
	SetNativeToolFilter(func(name string) bool { return name != "web_search" })
	if n := nativeServerTools(config.AgentCoder); n.WebSearch || !n.WebFetch {
		t.Fatalf("with web_search removed: %+v", n)
	}
}
