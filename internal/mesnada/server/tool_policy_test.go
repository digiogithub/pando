package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	llmtools "github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/mesnada/orchestrator"
)

// wrappedTool stands for a tool with an interceptor around it.
type wrappedTool struct{ llmtools.BaseTool }

// TestPolicyKeepsLargeResults: this server has no tool to read a cached result
// with, so its own tools must answer in full, with or without a policy.
func TestPolicyKeepsLargeResults(t *testing.T) {
	big := strings.Repeat("line of output\n", 8000)
	same := func(in []llmtools.BaseTool) []llmtools.BaseTool { return in }
	wrap := func(in []llmtools.BaseTool) []llmtools.BaseTool {
		out := make([]llmtools.BaseTool, len(in))
		for i, tool := range in {
			out[i] = wrappedTool{tool}
		}
		return out
	}
	for name, policy := range map[string]func([]llmtools.BaseTool) []llmtools.BaseTool{"unchanged": same, "intercepted": wrap} {
		s := New(Config{HandlerOnly: true, Orchestrator: &orchestrator.Orchestrator{}, ToolPolicy: policy})
		s.tools["get_stats"] = func(context.Context, json.RawMessage) (interface{}, error) {
			return map[string]string{"output": big}, nil
		}
		h, ok := s.toolHandler("get_stats")
		if !ok {
			t.Fatal("get_stats is gone")
		}
		ctx := context.WithValue(context.Background(), llmtools.SessionCacheContextKey, llmtools.NewSessionCache("s"))
		res, err := h(ctx, json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := json.Marshal(res); len(b) < len(big) {
			t.Errorf("%s: %d bytes of %d", name, len(b), len(big))
		}
		if _, isMap := res.(map[string]string); name == "unchanged" && !isMap {
			t.Errorf("an untouched tool answers %T", res)
		}
	}
}
