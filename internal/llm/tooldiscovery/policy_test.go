package tooldiscovery_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/llm/tooldiscovery"
	"github.com/digiogithub/pando/internal/llm/tools"
)

func buildLargeRegistry(n int) (*tooldiscovery.Registry, []tools.BaseTool) {
	reg := tooldiscovery.NewRegistry()
	var all []tools.BaseTool
	// Core tools (non-deferred)
	core := []string{"bash", "edit", "view", "glob", "grep", "write", "patch", "ls", "cache_read", "cache_stats", "todo_write"}
	for _, name := range core {
		t := &stubTool{name: name, desc: "core tool"}
		all = append(all, t)
		_ = reg.Register(t, tooldiscovery.SourceCore, true)
	}
	// MCP tools (deferred by default)
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("mcp_server_tool_%03d", i)
		t := &stubTool{name: name, desc: "mcp tool"}
		all = append(all, t)
		_ = reg.Register(t, tooldiscovery.SourceMCP, false)
	}
	return reg, all
}

func TestPolicy_ModeOff_AllToolsVisible(t *testing.T) {
	reg, _ := buildLargeRegistry(80)
	cfg := tooldiscovery.PolicyConfig{
		Mode:           tooldiscovery.ModeOff,
		MaxDirectTools: 10,
		NonDeferredTools: []string{"bash", "edit", "view", "glob", "grep", "write", "patch", "ls",
			"cache_read", "cache_stats", "todo_write"},
		DeferredSources: []string{"mcp"},
	}
	policy := tooldiscovery.NewSelectionPolicy(cfg)
	visible := policy.Apply(reg, nil)
	// All 91 tools should be visible (11 core + 80 mcp).
	if len(visible) != 91 {
		t.Errorf("expected 91 tools, got %d", len(visible))
	}
}

func TestPolicy_ModeAuto_BelowThreshold(t *testing.T) {
	reg, _ := buildLargeRegistry(5) // 11 core + 5 mcp = 16 total, below MaxDirectTools=64
	cfg := tooldiscovery.DefaultPolicyConfig()
	policy := tooldiscovery.NewSelectionPolicy(cfg)
	visible := policy.Apply(reg, nil)
	// All 16 tools should be visible.
	if len(visible) != 16 {
		t.Errorf("expected 16 tools, got %d", len(visible))
	}
}

func TestPolicy_ModeAuto_AboveThreshold(t *testing.T) {
	reg, _ := buildLargeRegistry(60) // 11 core + 60 mcp = 71 total, above MaxDirectTools=64
	cfg := tooldiscovery.DefaultPolicyConfig()
	policy := tooldiscovery.NewSelectionPolicy(cfg)

	searchTool := &stubTool{name: "tool_search", desc: "search tools"}
	visible := policy.Apply(reg, searchTool)

	// Only core (11) + tool_search (1) should be visible; MCP tools are deferred.
	names := make(map[string]bool)
	for _, v := range visible {
		names[v.Info().Name] = true
	}
	if !names["tool_search"] {
		t.Error("tool_search must be in visible set")
	}
	if !names["bash"] {
		t.Error("bash must be in visible set")
	}
	// No MCP tool should be visible before discovery.
	for _, v := range visible {
		name := v.Info().Name
		if len(name) > 4 && name[:4] == "mcp_" {
			t.Errorf("MCP tool %q should be deferred", name)
		}
	}
}

func TestPolicy_ModeAlways_ForcesDeferred(t *testing.T) {
	reg, _ := buildLargeRegistry(2) // only 13 tools, below default threshold
	cfg := tooldiscovery.PolicyConfig{
		Mode:             tooldiscovery.ModeAlways,
		MaxDirectTools:   64,
		NonDeferredTools: []string{"bash", "edit"},
		DeferredSources:  []string{"mcp"},
	}
	policy := tooldiscovery.NewSelectionPolicy(cfg)
	searchTool := &stubTool{name: "tool_search", desc: "search tools"}
	visible := policy.Apply(reg, searchTool)

	names := make(map[string]bool)
	for _, v := range visible {
		names[v.Info().Name] = true
	}
	if !names["tool_search"] || !names["bash"] || !names["edit"] {
		t.Error("expected tool_search, bash, edit in visible set")
	}
	for _, v := range visible {
		name := v.Info().Name
		if len(name) > 4 && name[:4] == "mcp_" {
			t.Errorf("MCP tool %q should be deferred in ModeAlways", name)
		}
	}
}

func TestPolicy_DiscoveredToolsBecomVisible(t *testing.T) {
	reg, _ := buildLargeRegistry(60)
	cfg := tooldiscovery.DefaultPolicyConfig()
	policy := tooldiscovery.NewSelectionPolicy(cfg)

	// Simulate a tool_search result marking a deferred tool as discovered.
	reg.MarkDiscovered("mcp_server_tool_000")

	searchTool := &stubTool{name: "tool_search"}
	visible := policy.Apply(reg, searchTool)

	names := make(map[string]bool)
	for _, v := range visible {
		names[v.Info().Name] = true
	}
	if !names["mcp_server_tool_000"] {
		t.Error("discovered tool mcp_server_tool_000 should be visible")
	}
}

func visibleNames(list []tools.BaseTool) []string {
	out := make([]string, len(list))
	for i, v := range list {
		out[i] = v.Info().Name
	}
	return out
}

func TestPolicy_DiscoveryIsPerSessionAndAppendsAtEnd(t *testing.T) {
	reg, _ := buildLargeRegistry(60)
	policy := tooldiscovery.NewSelectionPolicy(tooldiscovery.DefaultPolicyConfig())
	search := &stubTool{name: "tool_search"}

	base := visibleNames(policy.ApplyForSession(reg, search, "s1"))

	reg.MarkDiscoveredFor("s1", "mcp_server_tool_007")
	reg.MarkDiscoveredFor("s1", "mcp_server_tool_003")

	s1 := visibleNames(policy.ApplyForSession(reg, search, "s1"))
	s2 := visibleNames(policy.ApplyForSession(reg, search, "s2"))

	if fmt.Sprint(s2) != fmt.Sprint(base) {
		t.Fatalf("session s2 list changed by s1 discoveries:\n%v\n%v", s2, base)
	}
	if len(s1) != len(base)+2 {
		t.Fatalf("s1 len = %d, want %d", len(s1), len(base)+2)
	}
	if fmt.Sprint(s1[:len(base)]) != fmt.Sprint(base) {
		t.Fatalf("earlier order must stay stable: %v vs %v", s1[:len(base)], base)
	}
	if s1[len(base)] != "mcp_server_tool_007" || s1[len(base)+1] != "mcp_server_tool_003" {
		t.Fatalf("discovered tools must trail in discovery order: %v", s1[len(base):])
	}
	if s1[0] != "tool_search" {
		t.Fatalf("tool_search must stay first: %v", s1[:3])
	}
	if reg.IsDiscoveredFor("s2", "mcp_server_tool_007") {
		t.Fatal("discovery leaked into another session")
	}
}

func TestPolicy_DefaultDefersHeavyBuiltins(t *testing.T) {
	reg := tooldiscovery.NewRegistry()
	for _, n := range []string{"bash", "view", "grep", "fetch", "mesnada_spawn_agent", "memory_search", "memory_write", "kb_get_document", "code_hybrid_search", "image_crop"} {
		_ = reg.Register(&stubTool{name: n}, tooldiscovery.ClassifySource(n), false)
	}
	deferredNames := []string{"design_create", "desktop_click", "browser_navigate", "cron_create", "code_index_project", "mesnada_swarm", "pando_setup", "pando_stats",
		// Superseded by memory_search / memory_write.
		"kb_search_documents", "kb_add_document", "hybrid_search_remembrances", "search_events", "recall", "remember"}
	for _, n := range deferredNames {
		_ = reg.Register(&stubTool{name: n}, tooldiscovery.ClassifySource(n), false)
	}
	cfg := tooldiscovery.DefaultPolicyConfig()
	cfg.Mode = tooldiscovery.ModeAlways
	vis := map[string]bool{}
	for _, v := range tooldiscovery.NewSelectionPolicy(cfg).Apply(reg, &stubTool{name: "tool_search"}) {
		vis[v.Info().Name] = true
	}
	for _, n := range []string{"bash", "view", "grep", "fetch", "mesnada_spawn_agent", "memory_search", "memory_write", "kb_get_document", "code_hybrid_search", "image_crop", "tool_search"} {
		if !vis[n] {
			t.Errorf("%s should be visible", n)
		}
	}
	for _, n := range deferredNames {
		if vis[n] {
			t.Errorf("%s should be deferred", n)
		}
	}
	// alwaysLoad override via NonDeferredTools.
	cfg.NonDeferredTools = append(cfg.NonDeferredTools, "design_create")
	reg2 := tooldiscovery.NewRegistry()
	_ = reg2.Register(&stubTool{name: "design_create"}, tooldiscovery.ClassifySource("design_create"), true)
	got := tooldiscovery.NewSelectionPolicy(cfg).Apply(reg2, nil)
	if len(got) != 1 {
		t.Errorf("forced design_create should be visible, got %d", len(got))
	}
}

// Tools superseded by memory_search / memory_write are hidden only when the
// unified tool is registered in the same set; below the auto threshold too.
func TestPolicy_SupersededRecallToolsDeferredOnlyNextToUnifiedTools(t *testing.T) {
	visible := func(names ...string) map[string]bool {
		reg := tooldiscovery.NewRegistry()
		for _, n := range names {
			_ = reg.Register(&stubTool{name: n}, tooldiscovery.ClassifySource(n), false)
		}
		vis := map[string]bool{}
		for _, v := range tooldiscovery.NewSelectionPolicy(tooldiscovery.DefaultPolicyConfig()).Apply(reg, &stubTool{name: "tool_search"}) {
			vis[v.Info().Name] = true
		}
		return vis
	}
	vis := visible("bash", "kb_search_documents", "recall", "kb_add_document")
	for _, n := range []string{"kb_search_documents", "recall", "kb_add_document"} {
		if !vis[n] {
			t.Errorf("%s must stay visible without the unified tools", n)
		}
	}
	vis = visible("bash", "memory_search", "kb_search_documents", "recall", "kb_add_document")
	if !vis["memory_search"] || vis["kb_search_documents"] || vis["recall"] {
		t.Errorf("memory_search must hide the search tools it supersedes: %v", vis)
	}
	if !vis["kb_add_document"] {
		t.Error("kb_add_document must stay visible while memory_write is absent")
	}
}

func TestToolSearch_SessionDiscoveryCallableWithSchema(t *testing.T) {
	reg := tooldiscovery.NewRegistry()
	_ = reg.Register(&schemaTool{}, tooldiscovery.SourceInternal, false)
	search := tools.NewToolSearchToolWithExecutor(tooldiscovery.NewRegistrySearchAdapter(reg), reg, 8)
	ctx := context.WithValue(context.Background(), tools.SessionIDContextKey, "s1")
	resp, err := search.Run(ctx, tools.ToolCall{Input: `{"query":"design create"}`})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Content, "parameters") || !strings.Contains(resp.Content, "the brief") || !strings.Contains(resp.Content, "required") {
		t.Errorf("schema missing from result: %s", resp.Content)
	}
	if got := reg.DiscoveredToolsFor("s1"); len(got) != 1 {
		t.Errorf("expected tool in session bucket, got %d", len(got))
	}
	if got := reg.DiscoveredToolsFor(""); len(got) != 0 {
		t.Errorf("session-less bucket must stay empty, got %d", len(got))
	}
}

type schemaTool struct{}

func (schemaTool) Info() tools.ToolInfo {
	return tools.ToolInfo{Name: "design_create", Description: "create a design",
		Parameters: map[string]any{"brief": map[string]any{"type": "string", "description": "the brief"}},
		Required:   []string{"brief"}}
}
func (schemaTool) Run(context.Context, tools.ToolCall) (tools.ToolResponse, error) {
	return tools.NewTextResponse("ok"), nil
}

func TestPolicy_AutoBelowThresholdStillDefersHeavyBuiltins(t *testing.T) {
	reg, _ := buildLargeRegistry(5)
	for _, n := range []string{"design_create", "desktop_click", "browser_navigate"} {
		_ = reg.Register(&stubTool{name: n}, tooldiscovery.ClassifySource(n), false)
	}
	policy := tooldiscovery.NewSelectionPolicy(tooldiscovery.DefaultPolicyConfig())
	vis := map[string]bool{}
	for _, v := range policy.Apply(reg, &stubTool{name: "tool_search"}) {
		vis[v.Info().Name] = true
	}
	if !vis["tool_search"] || !vis["bash"] || !vis["mcp_server_tool_000"] {
		t.Errorf("core, tool_search and below-threshold MCP tools must stay visible: %v", vis)
	}
	for _, n := range []string{"design_create", "desktop_click", "browser_navigate"} {
		if vis[n] {
			t.Errorf("%s should be deferred below threshold", n)
		}
	}
	// Without tool_search nothing is deferred.
	if got := policy.Apply(reg, nil); len(got) != 19 {
		t.Errorf("no tool_search => all visible, got %d", len(got))
	}
	// Off mode keeps everything.
	cfg := tooldiscovery.DefaultPolicyConfig()
	cfg.Mode = tooldiscovery.ModeOff
	if got := tooldiscovery.NewSelectionPolicy(cfg).Apply(reg, &stubTool{name: "tool_search"}); len(got) != 19 {
		t.Errorf("off mode must not defer, got %d", len(got))
	}
}
