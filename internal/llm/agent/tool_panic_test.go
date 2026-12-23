package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/llm/tools"
)

type panickingTool struct{}

func (panickingTool) Info() tools.ToolInfo {
	return tools.ToolInfo{Name: "boom", Parameters: map[string]any{}}
}

func (panickingTool) Run(context.Context, tools.ToolCall) (tools.ToolResponse, error) {
	var s []string
	_ = s[0] // index out of range
	return tools.ToolResponse{}, nil
}

func TestRunToolRecoveredTurnsPanicIntoErrorResult(t *testing.T) {
	resp, err := runToolRecovered(context.Background(), panickingTool{}, tools.ToolCall{ID: "c1", Name: "boom", Input: "{}"})
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if !resp.IsError || !strings.Contains(resp.Content, "panic") || !strings.Contains(resp.Content, "index out of range") {
		t.Fatalf("resp = %+v, want an error result with the panic message", resp)
	}
}
