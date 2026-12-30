package cmd

import (
	"fmt"
	"strings"

	llmtools "github.com/digiogithub/pando/internal/llm/tools"
)

// MCP tool profiles narrow what `pando mcp-server` exposes after the group
// flags (file tools, system execution, design, gateway...) have been applied.
// A profile can only remove tools, never add a group that is switched off.
//
// The restricted profiles are allow-lists on purpose: a tool added to Pando
// later stays out of them until someone decides it belongs there, and proxied
// MCP or Lua tools, whose effects Pando cannot know, never get in.
const (
	mcpProfileCoder    = "coder"
	mcpProfileReadOnly = "readonly"
	mcpProfileResearch = "research"
)

// researchMCPTools is the research profile: web and documentation lookup,
// knowledge base and code search. Nothing in it changes local state.
var researchMCPTools = map[string]bool{
	"cache_read":                 true,
	"cache_stats":                true,
	"fetch":                      true,
	"web_search":                 true,
	"browser_navigate":           true,
	"browser_get_content":        true,
	"browser_screenshot":         true,
	"browser_scroll":             true,
	"browser_pdf":                true,
	"c7_resolve_library_id":      true,
	"c7_get_library_docs":        true,
	"sourcegraph":                true,
	"memory_search":              true,
	"recall":                     true,
	"kb_search_documents":        true,
	"kb_get_document":            true,
	"kb_related_documents":       true,
	"search_events":              true,
	"hybrid_search_remembrances": true,
	"code_index_status":          true,
	"code_hybrid_search":         true,
	"code_find_symbol":           true,
	"code_find_references":       true,
	"code_get_symbols_overview":  true,
	"code_get_project_stats":     true,
	"code_list_projects":         true,
	"code_search_pattern":        true,
	"code_impact_analysis":       true,
	"code_related_files":         true,
	"image_crop":                 true,
}

// readOnlyMCPTools is the readonly profile: research plus every other tool
// that only observes (files, desktop, browser diagnostics, task status).
// Network lookups (fetch, web_search, browser_navigate) are included: they
// leave the machine but change nothing on it.
var readOnlyMCPTools = func() map[string]bool {
	m := map[string]bool{
		"pando_stats":             true,
		"view":                    true,
		"glob":                    true,
		"grep":                    true,
		"ls":                      true,
		"browser_console_logs":    true,
		"browser_network":         true,
		"desktop_apps":            true,
		"desktop_observe":         true,
		"desktop_find":            true,
		"desktop_read":            true,
		"desktop_wait":            true,
		"desktop_screenshot":      true,
		"mesnada_get_task":        true,
		"mesnada_list_tasks":      true,
		"mesnada_wait_task":       true,
		"mesnada_get_task_output": true,
		"session_history":         true,
	}
	for name := range researchMCPTools {
		m[name] = true
	}
	return m
}()

// validateMCPToolProfile rejects an unknown profile name, so a typo never
// silently exposes the full coder set.
func validateMCPToolProfile(profile string) error {
	switch strings.ToLower(strings.TrimSpace(profile)) {
	case "", mcpProfileCoder, mcpProfileReadOnly, mcpProfileResearch:
		return nil
	}
	return fmt.Errorf("unknown MCP tool profile %q (want %s, %s or %s)",
		profile, mcpProfileCoder, mcpProfileReadOnly, mcpProfileResearch)
}

// filterMCPToolsByProfile keeps the tools the profile allows. The coder
// profile (and an empty one) keeps everything. An unknown profile keeps
// nothing: validateMCPToolProfile refuses it at start-up, and failing closed
// here covers any caller that skipped the check.
func filterMCPToolsByProfile(tools []llmtools.BaseTool, profile string) []llmtools.BaseTool {
	var allow map[string]bool
	switch strings.ToLower(strings.TrimSpace(profile)) {
	case "", mcpProfileCoder:
		return tools
	case mcpProfileReadOnly:
		allow = readOnlyMCPTools
	case mcpProfileResearch:
		allow = researchMCPTools
	default:
		return nil
	}
	out := make([]llmtools.BaseTool, 0, len(tools))
	for _, t := range tools {
		if allow[t.Info().Name] {
			out = append(out, t)
		}
	}
	return out
}
