package agent

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/llm/prompt"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/mesnada/acp"
	"github.com/digiogithub/pando/internal/message"
)

func cleanModeContext(sessionID string) context.Context {
	ctx := context.WithValue(context.Background(), prompt.SessionIDKey, sessionID)
	return acp.WithCleanMode(ctx, sessionID)
}

func TestCleanModeDoesNotReachSubAgents(t *testing.T) {
	parent := cleanModeContext("clean-parent")
	if !isCleanModeContext(parent) {
		t.Fatal("expected a clean-mode context")
	}
	child := context.WithValue(parent, prompt.SessionIDKey, "clean-child")
	if isCleanModeContext(child) {
		t.Fatal("a sub-agent must keep its own instructions")
	}
}

func TestCleanModeRunKeepsToolsAndAddsCatalog(t *testing.T) {
	env := newAutoEnv(t)
	sid := env.session("clean-run", autoCoder)
	prov := env.provs[autoCoder]
	prov.respond = func(call int, _ []message.Message) []provider.ProviderEvent {
		switch call {
		case 0:
			return toolReply("call-a", "echo")
		case 1:
			return toolReply("call-b", "list_mcp_catalog")
		}
		return textReply("done")
	}

	ch, err := env.a.Run(acp.WithCleanMode(context.Background(), sid), sid, "hello")
	if err != nil {
		t.Fatal(err)
	}
	if final := finalEvent(drainAutoEvents(t, ch)); final.Type != AgentEventTypeResponse {
		t.Fatalf("final event = %+v", final)
	}
	if got := env.routerCalls(); got != 0 {
		t.Fatalf("router requests = %d, want 0", got)
	}
	if got := env.tool.runs(); got != 1 {
		t.Fatalf("session tool runs = %d, want 1", got)
	}
	for _, m := range prov.history(2) {
		for _, r := range m.ToolResults() {
			if strings.Contains(r.Content, "Tool not found") {
				t.Fatalf("catalog tool did not run: %+v", r)
			}
		}
	}

	names := func(ctx context.Context) (out []string) {
		for _, tool := range env.a.toolsForRun(ctx, sid) {
			out = append(out, tool.Info().Name)
		}
		return out
	}
	if got := names(cleanModeContext(sid)); !slices.Equal(got, []string{"echo", "list_mcp_catalog"}) {
		t.Fatalf("clean tools = %v", got)
	}
	if got := names(context.Background()); !slices.Equal(got, []string{"echo"}) {
		t.Fatalf("normal tools = %v", got)
	}
}
