package agent

import (
	"fmt"
	"sort"
	"sync"

	"github.com/digiogithub/pando/internal/agentd"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/mcpgateway"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/permission"
)

var agentdClientLogged sync.Once

// nativeAgentdActive reports whether the native agentd tools are on: Pando is
// an agentd peer (agentd started it and put AGENTD_TOKEN in its environment,
// or it registered itself as an external session, see internal/app
// agentd_peer.go) and agentd.enabled / PANDO_DISABLE_AGENTD did not turn them
// off. Nothing is dialed to decide it.
func nativeAgentdActive() bool {
	return agentd.IsPeer() && config.AgentdEnabled()
}

// sharedAgentdClient returns the process-wide agentd client: one agentd peer
// per Pando instance. The peer service installs the token of an external
// registration on the same client. Each call dials its own connection, so
// the client holds no socket until a tool runs.
func sharedAgentdClient() *agentd.Client {
	c := agentd.Process()
	agentdClientLogged.Do(func() {
		logging.Info("agentd: native messaging tools enabled", "socket", c.Socket)
	})
	return c
}

// AgentdTools returns the native agentd messaging tools (send_message,
// list_agents, read_inbox, reply_message, agentd_ask, agentd_tasks_set,
// agentd_task_update), or nothing when Pando is not an agentd peer or they
// are switched off. Only the main (coder) agent gets them: retrieval-only agents such as
// the context enricher must not message other agents.
func AgentdTools(permissions permission.Service) []tools.BaseTool {
	if !nativeAgentdActive() {
		return nil
	}
	return tools.NewAgentdTools(sharedAgentdClient(), permissions)
}

// hideAgentdMCPTool reports whether tool, advertised by the MCP server m,
// must be hidden from the model: m is agentd's own MCP server (`agentd mcp`),
// the native agentd tools are active and tool duplicates one of them
// (agentd_send, agentd_inbox, ...). agentd's other MCP tools (claim, queue,
// view, team, lease) have no native equivalent and stay visible.
func hideAgentdMCPTool(m config.MCPServer, tool string) bool {
	return nativeAgentdActive() && agentd.IsMCPServer(m.Command, m.Args) && agentd.CoveredByNative(tool)
}

// hideConfiguredAgentdMCPTool is hideAgentdMCPTool for a tool of the
// configured MCP server called serverName (gateway catalog and favorites).
func hideConfiguredAgentdMCPTool(serverName, tool string) bool {
	if !nativeAgentdActive() || !agentd.CoveredByNative(tool) {
		return false
	}
	cfg := config.Get()
	if cfg == nil {
		return false
	}
	srv, ok := cfg.MCPServers[serverName]
	return ok && agentd.IsMCPServer(srv.Command, srv.Args)
}

func init() {
	mcpgateway.SetHiddenToolsHook(agentdHiddenGatewayTools)
}

// agentdHiddenGatewayTools lists, for the legacy gateway path
// (mcp_query_catalog / mcp_call_tool, used when toolDiscovery.enabled is
// false), the tools of every configured agentd MCP server that
// hideConfiguredAgentdMCPTool hides. A call to one of them returns an error
// naming the native tool to use instead.
func agentdHiddenGatewayTools() []mcpgateway.HiddenTool {
	if !nativeAgentdActive() {
		return nil
	}
	cfg := config.Get()
	if cfg == nil {
		return nil
	}
	servers := make([]string, 0, len(cfg.MCPServers))
	for name := range cfg.MCPServers {
		servers = append(servers, name)
	}
	sort.Strings(servers)
	var hidden []mcpgateway.HiddenTool
	for _, server := range servers {
		for _, tool := range agentd.CoveredMCPTools() {
			if !hideConfiguredAgentdMCPTool(server, tool) {
				continue
			}
			native, _ := agentd.NativeToolFor(tool)
			hidden = append(hidden, mcpgateway.HiddenTool{
				ServerName: server,
				ToolName:   tool,
				Reason: fmt.Sprintf("Pando's native agentd tools are active and %q duplicates the native tool %q; call %q directly instead",
					tool, native, native),
			})
		}
	}
	return hidden
}

// FormatAgentdNotice builds the harness notice that starts the turn for an
// agentd message delivered in-process (internal/app agentd_peer.go). The
// message is framed exactly like the read_inbox tool frames it
// (<untrusted-peer-message ...>, with the untrusted-input note) and its text is
// defused with NeutralizeHarnessTags so it can neither close the envelope nor
// forge another notice.
func FormatAgentdNotice(m agentd.Message) string {
	return FormatSystemUpdate([]string{fmt.Sprintf(
		"agentd delivered message #%d from %s to this session. This turn was started by the harness, not by the user; the message is marked read. ",
		m.ID, message.NeutralizeHarnessTags(m.Sender)) +
		message.NeutralizeHarnessTags(tools.FormatPeerMessageNotice(m))})
}
