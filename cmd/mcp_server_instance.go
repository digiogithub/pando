package cmd

import (
	"context"
	"net/http"

	"github.com/digiogithub/pando/internal/app"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/logging"
	mesnadaServer "github.com/digiogithub/pando/internal/mesnada/server"
	"github.com/digiogithub/pando/internal/version"
)

// instanceMCPHandler builds the MCP tool host a running Pando (serve, app,
// desktop) serves at api.MCPPath. Compared with `pando mcp-server` it shares
// the instance's sessions, language servers (diagnostics) and UI: permission
// prompts of a client without elicitation go to Pando's own UI.
//
// The same [MCPServer] settings choose the tool groups, profile and
// permissions mode. "auto" is honoured only on a loopback host, and then
// approves the bound MCP sessions only, never the rest of the app.
func instanceMCPHandler(ctx context.Context, host string) func(*app.App) http.Handler {
	return func(a *app.App) http.Handler {
		cfg := config.Get()
		mode := mcpPermAsk
		if cfg != nil {
			if err := validateMCPToolProfile(cfg.MCPServer.Profile); err != nil {
				logging.Error("In-instance MCP endpoint disabled", "error", err)
				return nil
			}
			m, err := normalizeMCPPermissionMode(cfg.MCPServer.Permissions)
			if err == nil {
				err = validateMCPPermissionMode(m, true, host)
			}
			if err != nil {
				logging.Warn("In-instance MCP endpoint: permissions mode not usable here, asking instead", "error", err)
			} else {
				mode = m
			}
		}

		tools := buildMCPTools(ctx, a, true)
		policy := newMCPPermissionPolicy(mode, a.Permissions)
		policy.instance = true
		policy.serveUserInput(ctx, a.UserInput)

		srv := mesnadaServer.New(mesnadaServer.Config{
			HandlerOnly:   true,
			Orchestrator:  a.MesnadaOrchestrator,
			Version:       version.Normalize(),
			Remembrances:  a.Remembrances,
			PandoTools:    tools,
			SessionBinder: newMCPSessionBinder(a.Sessions, a.Messages, policy),
			Compact:       cfg != nil && cfg.MCPServer.Compact,
		})
		logging.Info("In-instance MCP endpoint ready", "tools", len(tools), "permissions", mode)
		return srv.MCPHandler()
	}
}
