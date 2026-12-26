package agent

import (
	"context"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
)

func nativeTSNames(list []tools.BaseTool) []string {
	out := make([]string, 0, len(list))
	for _, t := range list {
		out = append(out, t.Info().Name)
	}
	return out
}

// With native tool search the session lists every deferred tool up front in a
// fixed order, and a discovery does not change the list (stable cache prefix).
func TestToolsForSessionNativeToolSearchListsDeferredStably(t *testing.T) {
	prev := config.Get()
	config.SetForTests(&config.Config{
		ToolDiscovery: config.ToolDiscoveryConfig{
			Enabled: true, Mode: "always", SearchLimit: 8, MaxDirectTools: 64,
			DeferredSources: []string{"mcp"},
		},
	})
	t.Cleanup(func() { config.SetForTests(prev) })
	ResetSharedDiscoveryRegistry()
	t.Cleanup(ResetSharedDiscoveryRegistry)

	live := []tools.BaseTool{
		&discoveryStubTool{name: "bash"},
		&discoveryStubTool{name: "zeta_mcp_tool"},
		&discoveryStubTool{name: "github_create_issue"},
		&discoveryStubTool{name: "edit"},
	}
	var base []tools.BaseTool
	for _, tl := range ApplyToolDiscoveryForSession(live, nil, "") {
		// A restricted agent without the core edit tool.
		if tl.Info().Name != "edit" {
			base = append(base, tl)
		}
	}
	a := &agent{tools: base}

	const sid = "native-ts-session"
	nativeToolSearchSessions.Store(sid, struct{}{})
	t.Cleanup(func() { nativeToolSearchSessions.Delete(sid) })

	before := nativeTSNames(a.toolsForSession(sid))
	for _, n := range before {
		if n == "edit" {
			t.Fatalf("a core tool left out of the agent must not come back deferred: %v", before)
		}
	}
	n := len(before)
	if n < 2 || before[n-2] != "github_create_issue" || before[n-1] != "zeta_mcp_tool" {
		t.Fatalf("deferred tools must be appended sorted by name: %v", before)
	}
	SharedDiscoveryRegistry().MarkDiscoveredFor(sid, "zeta_mcp_tool")
	after := nativeTSNames(a.toolsForSession(sid))
	if len(after) != len(before) {
		t.Fatalf("discovery changed the tool list: %v -> %v", before, after)
	}
	for i := range before {
		if before[i] != after[i] {
			t.Fatalf("discovery changed the tool list: %v -> %v", before, after)
		}
	}
	names := a.nativeDeferredToolNames(sid, a.toolsForSession(sid))
	if len(names) != 2 || names[0] != "github_create_issue" || names[1] != "zeta_mcp_tool" {
		t.Fatalf("deferred names = %v", names)
	}

	// Without native search the old append-on-discovery path applies.
	nativeToolSearchSessions.Delete(sid)
	if got := nativeTSNames(a.toolsForSession(sid)); got[len(got)-1] != "zeta_mcp_tool" || len(got) != n-1 {
		t.Fatalf("non-native list = %v", got)
	}
	if names := a.nativeDeferredToolNames(sid, a.toolsForSession(sid)); names != nil {
		t.Fatalf("non-native session must not defer: %v", names)
	}
}

func TestServerToolClearingSpecMirrorsClientBatching(t *testing.T) {
	spec := serverToolClearingSpec(200000)
	if spec.TriggerTokens != 120000 || spec.ClearAtLeastTokens != 40000 || spec.KeepToolUses != toolClearKeepRecent {
		t.Fatalf("spec = %+v", spec)
	}
	if len(spec.ExcludeTools) != len(toolClearExcluded) {
		t.Fatalf("exclude = %v", spec.ExcludeTools)
	}
	for i := 1; i < len(spec.ExcludeTools); i++ {
		if spec.ExcludeTools[i-1] > spec.ExcludeTools[i] {
			t.Fatalf("exclude list must be deterministic (sorted): %v", spec.ExcludeTools)
		}
	}
	if z := serverToolClearingSpec(0); z.TriggerTokens != 0 || z.ClearAtLeastTokens != 0 {
		t.Fatalf("unknown window must leave API defaults: %+v", z)
	}
}

// Providers without server-side clearing keep the client-side path.
func TestPrepareProviderRequestWithoutCapabilityUsesClientClearing(t *testing.T) {
	prev := config.Get()
	config.SetForTests(&config.Config{})
	t.Cleanup(func() { config.SetForTests(prev) })
	a := &agent{}
	msgs := []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "hi"}}}}
	ctx, out := a.prepareProviderRequest(context.Background(), "plain-session", msgs, nil, nil, 0, 0)
	if ctx == nil || len(out) != 1 {
		t.Fatalf("unexpected result: %v %v", ctx, out)
	}
}
