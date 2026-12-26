package config

import (
	"strings"

	"github.com/digiogithub/pando/internal/llm/models"
)

// Compact profile: small and local models (Ollama, llama.cpp, LM Studio) run
// with a short system prompt and only the core tools, so the prompt and the
// tool schemas leave room for the conversation in a 4K-32K window.

// CompactProfile values.
const (
	CompactProfileAuto = "auto"
	CompactProfileOn   = "on"
	CompactProfileOff  = "off"
)

// CompactProfileMaxContext is the largest context window (tokens) for which
// the "auto" mode enables the compact profile.
const CompactProfileMaxContext int64 = 32_768

// compactProfileCoreTools are the tools a compact-profile agent sees. The
// rest stay reachable through tool_search when tool discovery is enabled.
var compactProfileCoreTools = []string{
	"view", "edit", "write", "bash", "grep", "glob", "ls", "tool_search", "skill",
}

// CompactProfileCoreTools returns the tool names kept by the compact profile.
func CompactProfileCoreTools() []string {
	return append([]string(nil), compactProfileCoreTools...)
}

// ResolveCompactProfile normalises a CompactProfile value; unknown or empty
// values mean "auto".
func ResolveCompactProfile(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case CompactProfileOn, "true", "enabled":
		return CompactProfileOn
	case CompactProfileOff, "false", "disabled":
		return CompactProfileOff
	}
	return CompactProfileAuto
}

// CompactProfileActive reports whether agentName runs model with the compact
// profile under the current configuration (Config.CompactProfile). "auto"
// enables it when the effective context window (the agent's
// contextWindowOverride, else the model's) is known and at most
// CompactProfileMaxContext.
func CompactProfileActive(agentName AgentName, model models.Model) bool {
	var mode string
	var override int64
	if cfg := Get(); cfg != nil {
		mode = cfg.CompactProfile
		if agentName != "" {
			override = cfg.Agents[agentName].ContextWindowOverride
		}
	}
	return compactProfileActive(ResolveCompactProfile(mode), override, model)
}

func compactProfileActive(mode string, override int64, model models.Model) bool {
	switch mode {
	case CompactProfileOn:
		return true
	case CompactProfileOff:
		return false
	}
	window := model.ContextWindow
	if override > 0 {
		window = override
	}
	return window > 0 && window <= CompactProfileMaxContext
}
