package api

import (
	"net/http"
	"sync"
)

// MCPPath is the in-instance MCP endpoint: an MCP client (for example a
// lightweight agent with no tools of its own) uses this running Pando's tools,
// sessions, LSP and permission prompts. It authenticates with the API token,
// as X-Pando-Token or "Authorization: Bearer <token>".
const MCPPath = "/api/v1/mcp"

// mcpEndpoint builds the handler on first use: building the tool list
// connects to every configured MCP server, which a Pando that never sees an
// MCP client should not pay for at start-up.
type mcpEndpoint struct {
	once    sync.Once
	build   func() http.Handler
	handler http.Handler
}

func (e *mcpEndpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.once.Do(func() { e.handler = e.build() })
	if e.handler == nil {
		http.Error(w, `{"error":"mcp endpoint unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	e.handler.ServeHTTP(w, r)
}

func (s *Server) registerMCPEndpoint(mux *http.ServeMux) {
	if s.config.MCPHandler == nil || s.app == nil {
		return
	}
	build, application := s.config.MCPHandler, s.app
	mux.Handle(MCPPath, &mcpEndpoint{build: func() http.Handler { return build(application) }})
}
