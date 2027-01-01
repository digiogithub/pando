package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/pkg/extension"
)

type denyPolicy struct{ calls *[]string }

func (p denyPolicy) ExtensionInfo() extension.Info {
	return extension.Info{ID: "policy.deny", Version: "1.0.0", New: func() extension.Extension { return p }}
}
func (denyPolicy) Priority() int { return 0 }
func (denyPolicy) FilterTools(in []extension.Tool) []extension.Tool {
	var out []extension.Tool
	for _, t := range in {
		if n := t.Info().Name; n != tools.WebSearchToolName && !strings.HasSuffix(n, "_denied") {
			out = append(out, t)
		}
	}
	return out
}
func (p denyPolicy) InterceptTool(ctx context.Context, call extension.ToolCall, next extension.ToolFunc) (extension.ToolResponse, error) {
	*p.calls = append(*p.calls, call.Name+call.Input)
	return next(ctx, call)
}

func withDenyPolicy(t *testing.T) *[]string {
	t.Helper()
	calls := &[]string{}
	reg := extension.NewRegistry()
	reg.Register(denyPolicy{calls: calls})
	mgr := extension.NewManager(extension.Options{Registry: reg})
	if err := mgr.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	SetExtensionManager(mgr)
	t.Cleanup(func() { SetExtensionManager(nil); mgr.Cleanup() })
	return calls
}

// TestGatewayCallsFollowExtensionPolicy: a catalogue tool is judged by the name
// a direct MCP tool would have.
func TestGatewayCallsFollowExtensionPolicy(t *testing.T) {
	calls := withDenyPolicy(t)
	ran := 0
	next := func(_ context.Context, p map[string]any) (string, error) {
		ran++
		return p["q"].(string), nil
	}
	params := map[string]any{"q": "x"}
	if _, err := gatewayCallPolicy(context.Background(), "srv", "denied", params, next); err == nil || ran != 0 {
		t.Fatalf("a removed tool ran (%v)", err)
	}
	out, err := gatewayCallPolicy(context.Background(), "srv", "ok", params, next)
	if err != nil || out != "x" || len(*calls) != 1 || (*calls)[0] != `srv_ok{"q":"x"}` {
		t.Fatalf("%q %v, interceptor saw %v", out, err, *calls)
	}
}

// TestSessionToolsFollowExtensionPolicy: the MCP servers a client brings to its
// session are not a way around the filters.
func TestSessionToolsFollowExtensionPolicy(t *testing.T) {
	withDenyPolicy(t)
	sessionMCPRegistry.Store("s-policy", &sessionMCPSet{tools: []tools.BaseTool{catalogTool{name: "own_ok"}, catalogTool{name: "own_denied"}}})
	t.Cleanup(func() { sessionMCPRegistry.Delete("s-policy") })
	a := &agent{tools: []tools.BaseTool{catalogTool{name: "base"}}}
	names := toolNameSet(a.toolsForSession("s-policy"))
	if !names["base"] || !names["own_ok"] || names["own_denied"] {
		t.Fatalf("tools = %v", names)
	}
}

// typedTool is a core tool whose concrete type matters to the agent.
type typedTool struct {
	catalogTool
	resp tools.ToolResponse
}

func (t *typedTool) Run(context.Context, tools.ToolCall) (tools.ToolResponse, error) {
	return t.resp, nil
}
func (*typedTool) PermissionPreGranted(context.Context, tools.ToolCall) bool { return true }

// TestInterceptorsKeepWhatTheToolIs: an interceptor that changes nothing must not
// turn an image into text nor hide what the tool can do.
func TestInterceptorsKeepWhatTheToolIs(t *testing.T) {
	calls := withDenyPolicy(t)
	image := &typedTool{catalogTool: catalogTool{name: "shot"}, resp: tools.ToolResponse{Type: tools.ToolResponseTypeImage, Content: "aW1n"}}
	wrapped := ApplyExtensionPolicy([]tools.BaseTool{image})[0]
	resp, err := wrapped.Run(context.Background(), tools.ToolCall{Name: "shot"})
	if err != nil || resp.Type != tools.ToolResponseTypeImage || resp.Content != "aW1n" || len(*calls) != 1 {
		t.Fatalf("%+v %v, calls %v", resp, err, *calls)
	}
	if !isParallelSafeCall(context.Background(), wrapped, message.ToolCall{Name: "shot"}) {
		t.Error("the permission pre-check is hidden by the interceptor")
	}
}

// TestEnricherToolsFollowExtensionPolicy: what the enrichment loop reads ends in
// the main agent's prompt.
func TestEnricherToolsFollowExtensionPolicy(t *testing.T) {
	calls := withDenyPolicy(t)
	for _, tool := range ContextEnricherAgentTools(nil, nil) {
		if tool.Info().Name == tools.LSToolName {
			if _, err := tool.Run(context.Background(), tools.ToolCall{Name: tools.LSToolName, Input: `{"path":"."}`}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(*calls) != 1 {
		t.Fatalf("interceptor saw %v", *calls)
	}
}

// TestFilteredSearchTurnsTheNativeOneOff: the manager installs the filter the
// providers ask.
func TestFilteredSearchTurnsTheNativeOneOff(t *testing.T) {
	prev := config.Get()
	t.Cleanup(func() { config.SetForTests(prev) })
	config.SetForTests(&config.Config{NativeServerTools: &config.NativeServerTools{WebSearch: true}})
	model := models.Model{Provider: models.ProviderAnthropic, APIModel: "claude-sonnet-4-5"}
	if !provider.NativeWebSearchActive("coder", model) {
		t.Fatal("native search is off without a policy")
	}
	withDenyPolicy(t)
	if provider.NativeWebSearchActive("coder", model) {
		t.Error("native search survives a policy without web_search")
	}
}
