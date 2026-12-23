package agent

import (
	"context"
	"fmt"
	"runtime/debug"

	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
)

// runToolRecovered runs one tool call and turns a panic inside the tool into
// an error tool result carrying the panic message, so a bug in a single tool
// fails that call instead of crashing the process (and every session in it).
func runToolRecovered(ctx context.Context, tool tools.BaseTool, call tools.ToolCall) (resp tools.ToolResponse, err error) {
	defer func() {
		if r := recover(); r != nil {
			logging.Error("tool panicked", "tool", call.Name, "call_id", call.ID, "panic", r, "stack", string(debug.Stack()))
			resp = tools.NewTextErrorResponse(fmt.Sprintf("tool %s failed with an internal error (panic): %v", call.Name, r))
			err = nil
		}
	}()
	return tools.RunWithRepair(ctx, tool, call)
}
