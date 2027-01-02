package config

import (
	"strings"

	"github.com/digiogithub/pando/internal/logging"
	"github.com/spf13/viper"
)

// mcpPermissionsKey is the config path of [MCPServer] Permissions.
const mcpPermissionsKey = "mcpServer.permissions"

// mcpPermissionRank orders the MCP server permission modes from the most
// permissive to the strictest. An empty value is the default, "ask". Unknown
// values return ok=false so they reach the command's own validation, which
// refuses them.
func mcpPermissionRank(mode string) (rank int, ok bool) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "auto":
		return 0, true
	case "", "ask":
		return 1, true
	case "deny":
		return 2, true
	}
	return 0, false
}

// globalMCPPermissions reads [MCPServer] Permissions from the profile-level
// config, before mergeLocalConfig layers the project file on top.
func globalMCPPermissions() string {
	return viper.GetString(mcpPermissionsKey)
}

// applyMCPPermissionsProjectRule keeps a project-local config from loosening
// the MCP server permission mode. A cloned repository could otherwise ship a
// .pando.toml with [MCPServer] Permissions = "auto" and switch off every
// approval of `pando mcp-server` started inside it. The project may only
// tighten the mode (auto -> ask -> deny). An overlay that changed the key is
// authoritative, as it is for the sandbox, and the --permissions flag is
// applied after Load, so both still can loosen it.
func applyMCPPermissionsProjectRule(cfg *Config, global, merged string) string {
	for _, key := range overlayFor(cfg).changed {
		if pathsOverlap(key, mcpPermissionsKey) {
			return merged
		}
	}
	globalRank, globalOK := mcpPermissionRank(global)
	mergedRank, mergedOK := mcpPermissionRank(merged)
	if !globalOK || !mergedOK || mergedRank >= globalRank {
		return merged
	}
	logging.Warn("Ignoring project-local MCP server permissions that loosen the global mode",
		"global", global, "project", merged)
	return global
}
