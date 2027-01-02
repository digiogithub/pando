package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/db"
	"github.com/digiogithub/pando/internal/llm/agent"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/pkg/extension"
)

// startupPolicy is registered the way a compiled-in extension is. It adds a
// tool, removes two and records every call.
type startupPolicy struct {
	mu       sync.Mutex
	calls    []string
	sessions []string
	started  bool
	// beforeStart: the agent asked for the tools before the extension started.
	beforeStart bool
	// servedAtStop: the embedded server outlived the policy.
	servedAtStop bool
}

var testStartupPolicy = &startupPolicy{}

func init() { extension.Register(testStartupPolicy) }

func (p *startupPolicy) ExtensionInfo() extension.Info {
	return extension.Info{ID: "policy.startuptest", Name: "test", Version: "1.0.0", License: extension.LicenseMIT, New: func() extension.Extension { return p }}
}
func (*startupPolicy) Priority() int { return 0 }
func (p *startupPolicy) Start(context.Context) error {
	p.started = true
	return nil
}
func (p *startupPolicy) Stop(context.Context) error {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", config.Get().Mesnada.Server.Port), time.Second)
	if err == nil {
		c.Close()
	}
	p.servedAtStop = err == nil
	return nil
}
func (p *startupPolicy) Tools() []extension.Tool {
	p.beforeStart = p.beforeStart || !p.started
	out := []extension.Tool{contributedTool{name: "contributed", p: p}, contributedTool{name: "contributed_early", p: p}}
	if p.started {
		out = append(out, contributedTool{name: "contributed_late", p: p})
	}
	return out
}
func (p *startupPolicy) FilterTools(in []extension.Tool) []extension.Tool {
	var out []extension.Tool
	for _, t := range in {
		if p.started && t.Info().Name == "contributed_early" {
			continue
		}
		switch t.Info().Name {
		case tools.BashToolName, tools.SkillProposeToolName, "cancel_task", "remote_denied":
		default:
			out = append(out, t)
		}
	}
	return out
}
func (p *startupPolicy) InterceptTool(ctx context.Context, call extension.ToolCall, next extension.ToolFunc) (extension.ToolResponse, error) {
	p.mu.Lock()
	p.calls = append(p.calls, call.Name)
	p.mu.Unlock()
	return next(ctx, call)
}
func (p *startupPolicy) count(name string) (n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.calls {
		if c == name {
			n++
		}
	}
	return n
}

type contributedTool struct {
	name string
	p    *startupPolicy
}

func (t contributedTool) Info() extension.ToolInfo { return extension.ToolInfo{Name: t.name} }
func (t contributedTool) Run(ctx context.Context, _ extension.ToolCall) (extension.ToolResponse, error) {
	return extension.ToolResponse{Content: "session " + extension.ToolSession(ctx)}, nil
}

// TestExtensionPolicyAppliesFromStartUp builds a whole app: what extensions add,
// remove and intercept must hold for its agent, for tool_search and for the
// embedded MCP server without anything refreshing the tools later.
func TestExtensionPolicyAppliesFromStartUp(t *testing.T) {
	root := t.TempDir()
	home, proj := filepath.Join(root, "home"), filepath.Join(root, "proj")
	for _, d := range []string{home, proj} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv(config.EnvTrustProject, "1")
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME"} {
		t.Setenv(v, filepath.Join(home, v))
	}
	raw := fmt.Sprintf(`{"data":{"directory":%q},"mesnada":{"enabled":true,"server":{"host":"127.0.0.1","port":39871}}}`, filepath.Join(root, "data"))
	if err := os.WriteFile(filepath.Join(proj, ".pando.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(proj)
	config.ResetForTests()
	t.Cleanup(config.ResetForTests)
	if _, err := config.Load(proj, false, ""); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Connect()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a, err := New(ctx, conn, AppOptions{DBQuerier: db.New(conn), SkipStartupIndexing: true, SkipLSP: true, StartupMode: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		a.Shutdown()
		agent.SetExtensionManager(nil)
		if testStartupPolicy.servedAtStop {
			t.Error("the embedded server still served while the policy was stopping")
		}
	})

	if !testStartupPolicy.beforeStart {
		t.Error("the agent's first tool set was built without the extensions")
	}
	set := map[string]tools.BaseTool{}
	for _, tool := range a.CoderAgent.(interface{ GetTools() []tools.BaseTool }).GetTools() {
		set[tool.Info().Name] = tool
	}
	for _, gone := range []string{tools.BashToolName, tools.SkillProposeToolName} {
		if set[gone] != nil {
			t.Errorf("the agent has %s, which the filter removes", gone)
		}
		if _, ok := agent.SharedDiscoveryRegistry().GetEntry(gone); ok {
			t.Errorf("tool_search still reaches %s", gone)
		}
	}
	for _, want := range []string{"contributed", "contributed_late", tools.LSToolName} {
		if set[want] == nil {
			t.Fatalf("the agent lacks %s", want)
		}
	}
	callCtx := context.WithValue(ctx, tools.SessionIDContextKey, "s-1")
	resp, err := set["contributed"].Run(callCtx, tools.ToolCall{Name: "contributed", Input: "{}"})
	if err != nil || resp.Content != "session s-1" {
		t.Errorf("contributed tool answered %q (%v), want its session", resp.Content, err)
	}
	if n := testStartupPolicy.count("contributed"); n != 1 {
		t.Errorf("the interceptor saw the contributed tool %d times, want 1", n)
	}
	if _, err := set[tools.LSToolName].Run(callCtx, tools.ToolCall{Name: tools.LSToolName, Input: fmt.Sprintf(`{"path":%q}`, proj)}); err != nil {
		t.Error(err)
	}
	if n := testStartupPolicy.count(tools.LSToolName); n != 1 {
		t.Errorf("the interceptor saw ls %d times, want 1", n)
	}
	// Starting the policy removed this one, which the first tool set had.
	if _, ok := agent.SharedDiscoveryRegistry().GetEntry("contributed_early"); ok || set["contributed_early"] != nil {
		t.Error("a contributed tool that the policy removed later is still reachable")
	}

	// The embedded MCP server.
	url := fmt.Sprintf("http://127.0.0.1:%d/mcp", config.Get().Mesnada.Server.Port)
	rpc := func(body string) string {
		var out string
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			r, err := http.Post(url, "application/json", strings.NewReader(body))
			if err != nil {
				continue
			}
			b, _ := io.ReadAll(r.Body)
			r.Body.Close()
			return string(b)
		}
		t.Fatal("the embedded server did not answer")
		return out
	}
	list := rpc(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if !strings.Contains(list, `"list_tasks"`) || strings.Contains(list, `"name":"cancel_task"`) || strings.Contains(list, `"contributed"`) {
		t.Errorf("embedded server lists %.400s", list)
	}
	if out := rpc(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"cancel_task","arguments":{"task_id":"x"}}}`); !strings.Contains(out, "Unknown tool") {
		t.Errorf("a removed tool ran: %s", out)
	}
	out := rpc(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_tasks","arguments":{}}}`)
	if !json.Valid([]byte(out)) || strings.Contains(out, `"error"`) || testStartupPolicy.count("list_tasks") != 1 {
		t.Errorf("list_tasks under the policy: %s", out)
	}
}
