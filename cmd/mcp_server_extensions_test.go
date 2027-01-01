package cmd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/app"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/agent"
	llmtools "github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/pkg/extension"
)

// toolPolicy is an extension that filters the tool set and sees every call.
type toolPolicy struct {
	keep  string
	calls *[]string
}

func (p toolPolicy) ExtensionInfo() extension.Info {
	return extension.Info{ID: "policy.test", Version: "1.0.0", New: func() extension.Extension { return p }}
}
func (toolPolicy) Priority() int { return 0 }
func (p toolPolicy) FilterTools(tools []extension.Tool) []extension.Tool {
	var out []extension.Tool
	for _, t := range tools {
		if t.Info().Name == p.keep {
			out = append(out, t)
		}
	}
	return out
}
func (p toolPolicy) InterceptTool(_ context.Context, call extension.ToolCall, _ extension.ToolFunc) (extension.ToolResponse, error) {
	*p.calls = append(*p.calls, call.Name)
	return extension.NewErrorResponse("refused by policy"), nil
}

func withToolPolicy(t *testing.T, p toolPolicy) {
	t.Helper()
	prev := config.Get()
	config.SetForTests(&config.Config{})
	reg := extension.NewRegistry()
	reg.Register(p)
	mgr := extension.NewManager(extension.Options{Registry: reg})
	if err := mgr.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	agent.SetExtensionManager(mgr)
	t.Cleanup(func() {
		agent.SetExtensionManager(nil)
		mgr.Cleanup()
		config.SetForTests(prev)
	})
}

// TestMCPToolsFollowExtensionPolicy: filters and interceptors constrain what an
// MCP client reaches, as they do for Pando's own agents.
func TestMCPToolsFollowExtensionPolicy(t *testing.T) {
	var calls []string
	withToolPolicy(t, toolPolicy{keep: "cache_stats", calls: &calls})

	tools := buildMCPTools(context.Background(), &app.App{}, false)
	if len(tools) != 1 || tools[0].Info().Name != "cache_stats" {
		t.Fatalf("got %d tools, want only cache_stats", len(tools))
	}
	resp, err := tools[0].Run(context.Background(), llmtools.ToolCall{ID: "1", Name: "cache_stats", Input: "{}"})
	if err != nil || !resp.IsError || resp.Content != "refused by policy" || len(calls) != 1 {
		t.Fatalf("interceptor bypassed: %+v %v calls=%v", resp, err, calls)
	}
}

// TestMCPServerStaysEmptyWhenPolicyRemovesEveryTool: the server's built-in
// fallback tools must not come back in place of the filtered set.
func TestMCPServerStaysEmptyWhenPolicyRemovesEveryTool(t *testing.T) {
	withToolPolicy(t, toolPolicy{calls: &[]string{}})
	h := instanceMCPHandler(context.Background(), "127.0.0.1")(&app.App{})
	if h == nil {
		t.Fatal("no handler")
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"name"`) {
		t.Fatalf("%d %.200s", rec.Code, rec.Body)
	}
}
