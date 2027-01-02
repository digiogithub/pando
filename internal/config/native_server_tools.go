package config

import (
	"fmt"
	"strings"
)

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

// NormalizeNativeServerTools cleans user input: domains are trimmed, lower
// cased, stripped of a scheme and trailing slash, and de-duplicated; MaxUses
// is never negative. It fails when both domain lists are set (the providers
// reject a request with both).
func NormalizeNativeServerTools(n NativeServerTools) (NativeServerTools, error) {
	if n.MaxUses < 0 {
		n.MaxUses = 0
	}
	n.AllowedDomains = normalizeDomains(n.AllowedDomains)
	n.BlockedDomains = normalizeDomains(n.BlockedDomains)
	if len(n.AllowedDomains) > 0 && len(n.BlockedDomains) > 0 {
		return n, fmt.Errorf("nativeServerTools: set allowedDomains or blockedDomains, not both")
	}
	return n, nil
}

func normalizeDomains(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, d := range in {
		d = strings.ToLower(strings.TrimSpace(d))
		d = strings.TrimPrefix(d, "https://")
		d = strings.TrimPrefix(d, "http://")
		d = strings.TrimSuffix(d, "/")
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	return out
}

// isZero reports whether n holds nothing worth saving.
func (n NativeServerTools) isZero() bool {
	return !n.WebSearch && !n.WebFetch && n.MaxUses == 0 &&
		len(n.AllowedDomains) == 0 && len(n.BlockedDomains) == 0
}

// UpdateNativeServerTools saves the global native server tool settings
// (Config.NativeServerTools). An all-default value removes the block. Per-agent
// blocks are left alone.
func UpdateNativeServerTools(n NativeServerTools) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	n, err := NormalizeNativeServerTools(n)
	if err != nil {
		return err
	}
	var next *NativeServerTools
	if !n.isZero() {
		next = &n
	}
	old := cfg.NativeServerTools
	cfg.NativeServerTools = next
	if err := updateCfgFile(cfg, func(c *Config) {
		c.NativeServerTools = next
	}); err != nil {
		cfg.NativeServerTools = old
		return err
	}
	return nil
}

// GlobalNativeServerTools returns the saved global settings (all off when
// unset or no configuration is loaded).
func GlobalNativeServerTools() NativeServerTools {
	c := Get()
	if c == nil || c.NativeServerTools == nil {
		return NativeServerTools{}
	}
	return *c.NativeServerTools
}
