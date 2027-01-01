package mcpgateway

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
)

// Process-wide hidden catalog tools.
//
// Some registered MCP tools must not reach the model through the legacy
// gateway path (mcp_query_catalog / mcp_call_tool) because Pando exposes the
// same operation natively: while Pando's native agentd tools are active, the
// tools of agentd's own MCP server that duplicate them (agentd_send,
// agentd_inbox, ...) are hidden. The agent package owns that decision and
// installs it here (mcpgateway cannot import agent), so the gateway applies
// the exact predicate the native tools use.

// HiddenTool is a registered catalog tool the gateway neither lists nor calls.
// Reason is the error a call to it returns; it should name the tool to use
// instead.
type HiddenTool struct {
	ServerName string
	ToolName   string
	Reason     string
}

var hiddenToolsHook atomic.Pointer[func() []HiddenTool]

// SetHiddenToolsHook installs the function that returns the catalog tools the
// gateway must hide right now. nil removes it.
func SetHiddenToolsHook(fn func() []HiddenTool) {
	if fn == nil {
		hiddenToolsHook.Store(nil)
		return
	}
	hiddenToolsHook.Store(&fn)
}

// CallPolicy decides about one call to a registered tool: it runs next, with
// the same parameters or others, or returns an error instead.
type CallPolicy func(ctx context.Context, serverName, toolName string, params map[string]any, next func(context.Context, map[string]any) (string, error)) (string, error)

var callPolicy atomic.Pointer[CallPolicy]

// SetCallPolicy installs the policy every gateway call goes through. nil
// removes it. The agent package owns it, as with the hidden tools.
func SetCallPolicy(p CallPolicy) {
	if p == nil {
		callPolicy.Store(nil)
		return
	}
	callPolicy.Store(&p)
}

// hiddenTools returns the tools currently hidden; nil without a hook.
func hiddenTools() []HiddenTool {
	hook := hiddenToolsHook.Load()
	if hook == nil {
		return nil
	}
	return (*hook)()
}

// hiddenToolError returns the error for a call to serverName/toolName when the
// tool is hidden, nil otherwise.
func hiddenToolError(hidden []HiddenTool, serverName, toolName string) error {
	for _, h := range hidden {
		if h.ServerName == serverName && h.ToolName == toolName {
			reason := strings.TrimSpace(h.Reason)
			if reason == "" {
				reason = "it is not available in this session"
			}
			return fmt.Errorf("MCP tool %s/%s is hidden: %s", serverName, toolName, reason)
		}
	}
	return nil
}
