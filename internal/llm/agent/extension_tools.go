package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/digiogithub/pando/internal/extensions"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/mcpgateway"
	"github.com/digiogithub/pando/pkg/extension"
)

// The extension manager is injected rather than imported: internal/app owns it
// and would import this package, so the dependency has to run the other way.
// Same pattern as SetContextTrimmer and SetLuaManager.
var (
	extensionMu      sync.RWMutex
	extensionManager *extension.Manager
)

// SetExtensionManager wires the process-wide extension manager into the agent's
// tool-set builder. Called once from internal/app after extensions are loaded.
// Passing nil detaches it (tests, teardown).
func SetExtensionManager(mgr *extension.Manager) {
	extensionMu.Lock()
	defer extensionMu.Unlock()
	extensionManager = mgr
	if mgr == nil {
		mcpgateway.SetCallPolicy(nil)
		provider.SetNativeToolFilter(nil)
		return
	}
	mcpgateway.SetCallPolicy(gatewayCallPolicy)
	provider.SetNativeToolFilter(func(name string) bool {
		return len(ApplyExtensionPolicy([]tools.BaseTool{catalogTool{name: name}})) > 0
	})
}

// ExtensionManager returns the wired manager, or nil when the build has none.
func ExtensionManager() *extension.Manager {
	extensionMu.RLock()
	defer extensionMu.RUnlock()
	return extensionManager
}

// applyExtensionTools adds extension-contributed tools and runs the extension
// tool middleware over the whole set. It is a no-op when nothing is wired, so
// standard builds pay one atomic load per tool-set build.
//
// It runs before tool discovery, deliberately: discovery classifies and may
// defer tools behind tool_search, and extension tools have to be part of that
// decision rather than bypassing it.
func applyExtensionTools(allTools []tools.BaseTool) []tools.BaseTool {
	mgr := ExtensionManager()
	if mgr == nil {
		return allTools
	}
	return extensions.ApplyTools(mgr, allTools)
}

// ApplyExtensionTools is applyExtensionTools for the tool sets Pando serves to
// other programs, which are built outside the agent.
func ApplyExtensionTools(allTools []tools.BaseTool) []tools.BaseTool {
	return applyExtensionTools(allTools)
}

// ApplyExtensionPolicy runs the extension filters and interceptors over tools
// that reach the model outside the tool set applyExtensionTools builds: a
// session's own MCP tools, the gateway's catalogue and the agent's skill tools.
func ApplyExtensionPolicy(extra []tools.BaseTool) []tools.BaseTool {
	return extensions.ApplyToolPolicy(ExtensionManager(), extra)
}

// catalogTool presents one MCP tool of the gateway's catalogue as a tool, so
// that extension policy sees it under the name a direct MCP tool would have.
type catalogTool struct {
	name, description string
	run               func(ctx context.Context, params map[string]any) (string, error)
}

func gatewayToolName(server, tool string) string { return fmt.Sprintf("%s_%s", server, tool) }

func (t catalogTool) Info() tools.ToolInfo {
	return tools.ToolInfo{Name: t.name, Description: t.description}
}

func (t catalogTool) Run(ctx context.Context, call tools.ToolCall) (tools.ToolResponse, error) {
	if t.run == nil {
		return tools.ToolResponse{}, errors.New("tool cannot be run from the catalogue")
	}
	var params map[string]any
	if call.Input != "" {
		if err := json.Unmarshal([]byte(call.Input), &params); err != nil {
			return tools.NewTextErrorResponse("invalid parameters: " + err.Error()), nil
		}
	}
	out, err := t.run(ctx, params)
	if err != nil {
		return tools.ToolResponse{}, err
	}
	return tools.NewTextResponse(out), nil
}

// gatewayCallPolicy puts a call through the gateway (mcp_call_tool, or a
// catalogue tool run by tool_search) behind the same policy as a direct one.
func gatewayCallPolicy(ctx context.Context, server, tool string, params map[string]any, next func(context.Context, map[string]any) (string, error)) (string, error) {
	name := gatewayToolName(server, tool)
	allowed := ApplyExtensionPolicy([]tools.BaseTool{catalogTool{name: name, run: next}})
	if len(allowed) == 0 {
		return "", fmt.Errorf("tool not available: %s", name)
	}
	input, err := json.Marshal(params)
	if err != nil {
		return "", err
	}
	resp, err := allowed[0].Run(ctx, tools.ToolCall{Name: name, Input: string(input)})
	if err != nil {
		return "", err
	}
	if resp.IsError {
		return "", errors.New(resp.Content)
	}
	return resp.Content, nil
}

func toolNameSet(set []tools.BaseTool) map[string]bool {
	names := make(map[string]bool, len(set))
	for _, t := range set {
		names[t.Info().Name] = true
	}
	return names
}
