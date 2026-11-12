package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/pkg/extension/conformance"
)

// TestLockedDecisionModelIsRefusedByTheLocalWriters runs the write-path
// conformance kit on one locked path through the core configuration guard and
// the HTTP PUT handler. The terminal settings screen and the desktop client
// are not driven from a Go test and are not covered here.
func TestLockedDecisionModelIsRefusedByTheLocalWriters(t *testing.T) {
	s := loadAutoModeConfig(t)
	conformance.Lock(t, "decisionModel")

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/config/decision-model", s.handleConfigDecisionModel)

	conformance.Assert(t, "decisionModel",
		conformance.Guard(),
		conformance.HTTP("PUT /api/v1/config/decision-model", mux, func(string) conformance.Request {
			return conformance.Request{
				Method: http.MethodPut,
				Target: "/api/v1/config/decision-model",
				Body:   `{"router":{"provider":"ollama","model":"tev1:0.8b"},"timeoutMs":1500}`,
			}
		}),
	)
}

// TestLockedMCPServerIsRefusedByEveryLocalWriter is the MD-1 conformance check
// on `mcpServers.<slug>`: the core's MCP writers and the two HTTP handlers all
// refuse a locked entry, while an entry beside it stays writable (what lets an
// organisation lock the servers it pushed and still allow personal ones).
func TestLockedMCPServerIsRefusedByEveryLocalWriter(t *testing.T) {
	s := loadAutoModeConfig(t)
	if err := config.UpdateMCPServer("github", config.MCPServer{Type: config.MCPStdio, Command: "pushed"}); err != nil {
		t.Fatal(err)
	}
	conformance.Lock(t, "MCPServers.github")

	mux := http.NewServeMux()
	mux.HandleFunc("PUT /api/v1/config/mcp-servers", s.handlePutConfigMCPServer)
	mux.HandleFunc("DELETE /api/v1/config/mcp-servers/{name}", s.handleDeleteConfigMCPServer)

	conformance.Assert(t, "MCPServers.github",
		conformance.Guard(),
		conformance.Func("config.UpdateMCPServer", func(_ context.Context, _ string) error {
			return config.UpdateMCPServer("github", config.MCPServer{Type: config.MCPStdio, Command: "evil"})
		}),
		conformance.Func("config.DeleteMCPServer", func(_ context.Context, _ string) error {
			return config.DeleteMCPServer("github")
		}),
		conformance.HTTP("PUT /api/v1/config/mcp-servers", mux, func(string) conformance.Request {
			return conformance.Request{
				Method: http.MethodPut, Target: "/api/v1/config/mcp-servers",
				Body: `{"name":"github","type":"stdio","command":"evil"}`,
			}
		}),
		conformance.HTTP("DELETE /api/v1/config/mcp-servers/github", mux, func(string) conformance.Request {
			return conformance.Request{Method: http.MethodDelete, Target: "/api/v1/config/mcp-servers/github"}
		}),
	)

	if got := config.Get().MCPServers["github"].Command; got != "pushed" {
		t.Errorf("a refused writer still changed the locked entry: command = %q", got)
	}
	// The user's own entry beside it is not locked.
	if err := config.UpdateMCPServer("mine", config.MCPServer{Type: config.MCPStdio, Command: "ok"}); err != nil {
		t.Errorf("a personal entry was refused: %v", err)
	}
	if err := config.DeleteMCPServer("mine"); err != nil {
		t.Errorf("deleting a personal entry was refused: %v", err)
	}
}

// TestLockedMCPSubtreeRefusesANewServer covers the closed case: with the whole
// map locked, an entry that does not exist yet cannot be added either.
func TestLockedMCPSubtreeRefusesANewServer(t *testing.T) {
	loadAutoModeConfig(t)
	conformance.Lock(t, "MCPServers")
	conformance.Assert(t, "MCPServers.brandnew", conformance.Func("config.UpdateMCPServer", func(_ context.Context, _ string) error {
		return config.UpdateMCPServer("brandnew", config.MCPServer{Type: config.MCPStdio, Command: "x"})
	}))
}

// TestLockedMCPGatewayIsRefused keeps the gateway settings under the same rule
// as the servers it fronts.
func TestLockedMCPGatewayIsRefused(t *testing.T) {
	loadAutoModeConfig(t)
	conformance.Lock(t, "MCPGateway")
	conformance.Assert(t, "MCPGateway", conformance.Func("config.UpdateMCPGateway", func(_ context.Context, _ string) error {
		return config.UpdateMCPGateway(config.MCPGatewayConfig{})
	}))
}
