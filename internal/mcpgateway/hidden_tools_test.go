package mcpgateway

import (
	"context"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	llmtools "github.com/digiogithub/pando/internal/llm/tools"
	"github.com/stretchr/testify/require"
)

func TestHiddenToolsAreNeitherListedNorCallable(t *testing.T) {
	db := createProxyToolsTestDB(t)
	insertProxyTool(t, db, "agentd/agentd_send", "agentd", "agentd_send")
	insertProxyTool(t, db, "agentd/agentd_claim", "agentd", "agentd_claim")
	insertProxyTool(t, db, "other/agentd_send", "other", "agentd_send")

	prevCfg := config.Get()
	config.SetForTests(&config.Config{MCPServers: map[string]config.MCPServer{
		"agentd": {Type: config.MCPStdio, Command: "agentd", Args: []string{"mcp"}},
		"other":  {Type: config.MCPStdio, Command: "other-server"},
	}})
	t.Cleanup(func() { config.SetForTests(prevCfg) })

	hide := true
	SetHiddenToolsHook(func() []HiddenTool {
		if !hide {
			return nil
		}
		return []HiddenTool{{ServerName: "agentd", ToolName: "agentd_send", Reason: `call "send_message" directly instead`}}
	})
	t.Cleanup(func() { SetHiddenToolsHook(nil) })

	gw := &Gateway{registry: NewRegistry(db), pool: NewClientPool()}
	catalog := &CatalogTool{gateway: gw}
	proxy := &CallToolProxy{gateway: gw}
	ctx := context.Background()

	resp, err := catalog.Run(ctx, llmtools.ToolCall{Input: `{}`})
	require.NoError(t, err)
	payload := decodeCatalog(t, resp.Content)
	require.Equal(t, []string{"agentd/agentd_claim", "other/agentd_send"}, toolIDs(t, payload))
	require.EqualValues(t, 2, payload["total"])

	resp, err = catalog.Run(ctx, llmtools.ToolCall{Input: `{"query":"agentd_send"}`})
	require.NoError(t, err)
	require.Equal(t, []string{"other/agentd_send"}, toolIDs(t, decodeCatalog(t, resp.Content)))

	resp, err = proxy.Run(ctx, llmtools.ToolCall{Input: `{"tool_name":"agentd_send","server_name":"agentd"}`})
	require.NoError(t, err)
	require.True(t, resp.IsError)
	require.Contains(t, resp.Content, "agentd/agentd_send is hidden")
	require.Contains(t, resp.Content, "send_message")

	_, err = gw.CallTool(ctx, "agentd/agentd_send", map[string]interface{}{}, "")
	require.ErrorContains(t, err, "is hidden")

	// Without hidden tools the catalog lists everything again.
	hide = false
	resp, err = catalog.Run(ctx, llmtools.ToolCall{Input: `{}`})
	require.NoError(t, err)
	require.Equal(t, []string{"agentd/agentd_claim", "agentd/agentd_send", "other/agentd_send"},
		toolIDs(t, decodeCatalog(t, resp.Content)))
}
