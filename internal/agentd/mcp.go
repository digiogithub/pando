package agentd

import (
	"path/filepath"
	"sort"
	"strings"
)

// IsMCPServer reports whether a stdio MCP server definition runs agentd's own
// MCP server (`agentd mcp`): the command's base name is agentd and its first
// argument is mcp. agentd hands this server to every ACP session it starts
// (session/new mcpServers: the daemon binary with "mcp"), and docs/agentd.md
// shows how to add it to MCPServers by hand.
func IsMCPServer(command string, args []string) bool {
	if strings.TrimSpace(command) == "" || len(args) == 0 {
		return false
	}
	base := strings.TrimSuffix(filepath.Base(strings.TrimSpace(command)), ".exe")
	return base == "agentd" && strings.TrimSpace(args[0]) == "mcp"
}

// nativeCoveredMCPTools are the tools of agentd's MCP server
// (agentd internal/mcpserver/mcpserver.go) that Pando's native agentd tools
// replace. The rest of that server (agentd_claim, agentd_queue, agentd_view,
// team and lease tools) has no native equivalent and stays visible.
var nativeCoveredMCPTools = map[string]string{
	"agentd_peers":       "list_agents",
	"agentd_send":        "send_message",
	"agentd_inbox":       "read_inbox",
	"agentd_read":        "read_inbox",
	"agentd_reply":       "reply_message",
	"agentd_ask":         "agentd_ask",
	"agentd_tasks_set":   "agentd_tasks_set",
	"agentd_task_update": "agentd_task_update",
}

// CoveredByNative reports whether tool (the raw tool name advertised by
// agentd's MCP server, without Pando's server prefix) duplicates a native
// agentd tool. Pando hides those while the native tools are active so the
// model sees one tool per mailbox operation.
func CoveredByNative(tool string) bool {
	_, ok := nativeCoveredMCPTools[strings.TrimSpace(tool)]
	return ok
}

// NativeToolFor returns the native agentd tool that replaces tool (a raw tool
// name of agentd's MCP server), and whether tool is covered at all.
func NativeToolFor(tool string) (string, bool) {
	native, ok := nativeCoveredMCPTools[strings.TrimSpace(tool)]
	return native, ok
}

// CoveredMCPTools returns the tools of agentd's MCP server that the native
// agentd tools replace, sorted.
func CoveredMCPTools() []string {
	names := make([]string, 0, len(nativeCoveredMCPTools))
	for name := range nativeCoveredMCPTools {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
