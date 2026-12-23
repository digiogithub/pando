package config

// NativeServerTools configures provider-executed ("server") tools: the model
// provider runs them on its own infrastructure and returns the results in the
// same response, so Pando never executes them. Everything is off by default.
//
// Supported today:
//   - Anthropic: web_search and web_fetch server tools (Claude 4.x / 5.x).
//   - OpenAI Responses API: the web_search tool (web fetch has no equivalent).
//
// Set it globally (Config.NativeServerTools) or per agent
// (agents.<name>.nativeServerTools); a per-agent block replaces the global one
// as a whole.
type NativeServerTools struct {
	// WebSearch enables the provider's native web search tool.
	WebSearch bool `json:"webSearch,omitempty" toml:"WebSearch,omitempty"`
	// WebFetch enables the provider's native web fetch tool (Anthropic only).
	// It only fetches URLs already present in the conversation.
	WebFetch bool `json:"webFetch,omitempty" toml:"WebFetch,omitempty"`
	// MaxUses caps the calls of each native tool per request (0 = provider
	// default, unlimited).
	MaxUses int `json:"maxUses,omitempty" toml:"MaxUses,omitempty"`
	// AllowedDomains restricts the native tools to these hosts. Mutually
	// exclusive with BlockedDomains (AllowedDomains wins when both are set).
	AllowedDomains []string `json:"allowedDomains,omitempty" toml:"AllowedDomains,omitempty"`
	// BlockedDomains excludes these hosts from the native tools.
	BlockedDomains []string `json:"blockedDomains,omitempty" toml:"BlockedDomains,omitempty"`
}

// Any reports whether at least one native tool is switched on.
func (n NativeServerTools) Any() bool {
	return n.WebSearch || n.WebFetch
}

// ResolveNativeServerTools returns the effective native server tool settings
// for an agent: the agent's block when set, otherwise the global one,
// otherwise everything off.
func ResolveNativeServerTools(global *NativeServerTools, a Agent) NativeServerTools {
	switch {
	case a.NativeServerTools != nil:
		return *a.NativeServerTools
	case global != nil:
		return *global
	}
	return NativeServerTools{}
}

// NativeServerToolsForAgent resolves the settings for agentName from the
// loaded configuration (everything off when no configuration is loaded).
func NativeServerToolsForAgent(agentName AgentName) NativeServerTools {
	c := Get()
	if c == nil {
		return NativeServerTools{}
	}
	return ResolveNativeServerTools(c.NativeServerTools, c.Agents[agentName])
}
