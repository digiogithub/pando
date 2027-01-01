package mcpgateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/mcpclient"

	"github.com/mark3labs/mcp-go/mcp"
)

// Gateway is the main MCP gateway orchestrator, combining the tool registry
// and usage statistics subsystems.
type Gateway struct {
	registry *Registry
	stats    *Stats
	pool     *MCPClientPool
	config   FavoriteConfig
	db       *sql.DB
}

// NewGateway creates a Gateway with the given database connection and favorites config.
func NewGateway(db *sql.DB, cfg FavoriteConfig) *Gateway {
	return &Gateway{
		registry: NewRegistry(db),
		stats:    NewStats(db, cfg),
		pool:     NewClientPool(),
		config:   cfg,
		db:       db,
	}
}

// Close releases all pooled MCP client connections.
func (g *Gateway) Close() {
	g.pool.StopAll()
}

// HasClient reports whether the gateway currently has an active pooled client for a server.
func (g *Gateway) HasClient(serverName string) bool {
	if g == nil || g.pool == nil {
		return false
	}
	return g.pool.HasClient(serverName)
}

// Initialize discovers all MCP server tools and populates the registry.
func (g *Gateway) Initialize(ctx context.Context, mcpServers map[string]config.MCPServer) error {
	if len(mcpServers) == 0 {
		logging.Info("MCP Gateway: no servers configured, skipping discovery")
		return nil
	}
	resolved := make(map[string]config.MCPServer, len(mcpServers))
	fingerprints := make(map[string]string, len(mcpServers))
	for name, srv := range mcpServers {
		// Hash the raw configuration, never the secret-resolved one.
		fingerprints[name] = ConfigFingerprint(srv)
		resolvedSrv, err := config.ResolveMCPServerSecrets(srv)
		if err != nil {
			return fmt.Errorf("resolve MCP server %s secrets: %w", name, err)
		}
		resolved[name] = resolvedSrv
	}
	return g.registry.DiscoverAll(ctx, resolved, fingerprints)
}

// RefreshServer re-runs tool discovery for a single server and replaces its
// catalog entries, returning the number of tools discovered. Any pooled client
// is evicted first so a configuration change (new headers, new credentials,
// new URL) takes effect immediately instead of reusing the stale connection.
//
// srv is the raw configuration; secrets are resolved here. An explicit refresh
// always reconnects (it ignores the cached catalog) and records the new config
// fingerprint.
func (g *Gateway) RefreshServer(ctx context.Context, name string, srv config.MCPServer) (int, error) {
	if g == nil {
		return 0, fmt.Errorf("MCP gateway not initialized")
	}
	resolved, err := config.ResolveMCPServerSecrets(srv)
	if err != nil {
		return 0, fmt.Errorf("resolve MCP server %s secrets: %w", name, err)
	}
	if g.pool != nil {
		g.pool.Evict(name)
	}
	return g.registry.DiscoverServer(ctx, name, resolved, ConfigFingerprint(srv))
}

// GetFavorites returns the current favorite tools based on usage statistics.
func (g *Gateway) GetFavorites(ctx context.Context) ([]RegisteredTool, error) {
	return g.stats.GetFavorites(ctx)
}

// SearchTools performs a keyword search over the registry.
func (g *Gateway) SearchTools(ctx context.Context, query string, maxResults int) ([]RegisteredTool, error) {
	return g.registry.SearchTools(ctx, query, maxResults)
}

// GetAllTools returns all tools in the registry.
func (g *Gateway) GetAllTools(ctx context.Context) ([]RegisteredTool, error) {
	return g.registry.GetAllTools(ctx)
}

// ListCatalog returns a paginated page of registry tools optionally filtered by
// query, along with the total count of tools matching the filter.
func (g *Gateway) ListCatalog(ctx context.Context, query string, offset, limit int) ([]RegisteredTool, int, error) {
	return g.registry.ListCatalog(ctx, query, offset, limit)
}

// CallTool executes a registered MCP tool by its ID ("server/tool" or tool_name).
// It records usage statistics after the call.
func (g *Gateway) CallTool(ctx context.Context, toolID string, params map[string]interface{}, sessionID string) (interface{}, error) {
	tool, err := g.registry.GetTool(ctx, toolID)
	if err != nil {
		return nil, fmt.Errorf("get tool: %w", err)
	}
	if tool == nil {
		return nil, fmt.Errorf("tool not found: %s", toolID)
	}
	if isExcluded(excludedServers(ctx), tool.ServerName) {
		return nil, supersededServerError(tool.ServerName)
	}
	if err := hiddenToolError(hiddenTools(), tool.ServerName, tool.ToolName); err != nil {
		return nil, err
	}

	cfg := config.Get()
	if cfg == nil {
		return nil, fmt.Errorf("configuration unavailable")
	}
	srv, ok := cfg.MCPServers[tool.ServerName]
	if !ok {
		return nil, fmt.Errorf("server not found in config: %s", tool.ServerName)
	}

	start := time.Now()
	call := func(ctx context.Context, params map[string]any) (string, error) {
		return g.callMCPTool(ctx, tool.ServerName, srv, tool.ToolName, params)
	}
	var result string
	var callErr error
	if policy := callPolicy.Load(); policy != nil {
		result, callErr = (*policy)(ctx, tool.ServerName, tool.ToolName, params, call)
	} else {
		result, callErr = call(ctx, params)
	}
	durationMs := time.Since(start).Milliseconds()

	success := callErr == nil
	g.RecordUsage(ctx, tool.ID, sessionID, durationMs, success)

	if callErr != nil {
		return nil, callErr
	}
	return result, nil
}

// RecordUsage records a tool usage event asynchronously (errors are logged, not returned).
func (g *Gateway) RecordUsage(ctx context.Context, toolID, sessionID string, durationMs int64, success bool) {
	if err := g.stats.RecordUsage(ctx, toolID, sessionID, durationMs, success); err != nil {
		logging.Error("MCP gateway: failed to record usage", "toolID", toolID, "error", err)
	}
}

// DeleteServerData removes registry and usage data associated with one MCP server.
func (g *Gateway) DeleteServerData(ctx context.Context, serverName string) error {
	return g.registry.DeleteServer(ctx, serverName)
}

// callMCPTool uses the client pool to obtain an initialized MCP client for the
// given server and invokes the named tool. On error the pool entry is evicted
// so the next call will reconnect transparently.
func (g *Gateway) callMCPTool(ctx context.Context, serverName string, srv config.MCPServer, toolName string, params map[string]interface{}) (string, error) {
	c, err := g.pool.GetOrCreate(ctx, serverName, srv)
	if err != nil {
		return "", fmt.Errorf("get client: %w", err)
	}

	paramsJSON, err := json.Marshal(params)
	if err != nil {
		return "", fmt.Errorf("marshal params: %w", err)
	}

	var args map[string]any
	if err := json.Unmarshal(paramsJSON, &args); err != nil {
		return "", fmt.Errorf("unmarshal params: %w", err)
	}

	callReq := mcp.CallToolRequest{}
	callReq.Params.Name = toolName
	callReq.Params.Arguments = args

	timeout := mcpclient.ResolveTimeout(srv.Timeout, mcpclient.DefaultOperationTimeout)
	callCtx, callCancel := mcpclient.WithTimeout(ctx, timeout)
	result, err := c.CallTool(callCtx, callReq)
	callCancel()
	if err != nil {
		// Evict on error so the next caller gets a fresh connection.
		g.pool.Evict(serverName)
		if errors.Is(err, context.DeadlineExceeded) {
			return "", mcpclient.BuildTimeoutError(serverName, fmt.Sprintf("tool call %q", toolName), timeout)
		}
		return "", fmt.Errorf("call tool: %w", err)
	}

	output := ""
	for _, v := range result.Content {
		if tc, ok := v.(mcp.TextContent); ok {
			output = tc.Text
		} else {
			output = fmt.Sprintf("%v", v)
		}
	}
	return output, nil
}
