package tools

import (
	"slices"
	"strings"
)

// builtinToolNames is the canonical set of tools implemented natively by the
// agent. These are always invoked directly and never live in the MCP gateway
// registry. It is the single source of truth used by the MCP gateway to detect
// when a model mistakenly routes a built-in tool through mcp_call_tool and to
// return an actionable redirect instead of a bare "tool not found".
//
// The gateway meta-tools (mcp_query_catalog, mcp_call_tool) are intentionally
// excluded: the gateway handles them explicitly.
var builtinToolNames = map[string]struct{}{
	// Core file / edit / search / shell / todo / cache / diagnostics.
	BashToolName:            {},
	EditToolName:            {},
	GlobToolName:            {},
	GrepToolName:            {},
	LSToolName:              {},
	ViewToolName:            {},
	WriteToolName:           {},
	PatchToolName:           {},
	TodoWriteToolName:       {},
	SessionHistoryToolName:  {},
	CronCreateToolName:      {},
	CronDeleteToolName:      {},
	CronListToolName:        {},
	ScheduleWakeupToolName:  {},
	CacheReadToolName:       {},
	CacheStatsToolName:      {},
	SavingsStatsToolName:    {},
	PandoSetupToolName:      {},
	DiagnosticsToolName:     {},
	"tool_search":           {},
	SkillToolName:           {},
	SkillProposeToolName:    {},
	AskUserQuestionToolName: {},
	ApplyPatchToolName:      {},
	ImageCropToolName:       {},
	mesnadaAwaitToolName:    {},
	kbMarkOutdatedToolName:  {},

	// Native agentd messaging tools (only registered inside agentd sessions).
	SendMessageToolName:      {},
	ListAgentsToolName:       {},
	ReadInboxToolName:        {},
	ReplyMessageToolName:     {},
	AgentdAskToolName:        {},
	AgentdTasksSetToolName:   {},
	AgentdTaskUpdateToolName: {},

	// Design Studio tools are always builtin: they are never routed through the
	// MCP gateway.
	DesignCreateToolName:     {},
	DesignPatchToolName:      {},
	DesignRenderToolName:     {},
	DesignScreenshotToolName: {},
	DesignInspectToolName:    {},
	DesignVersionsToolName:   {},
	DesignExportToolName:     {},
	DesignCanvasToolName:     {},
	DesignSystemToolName:     {},
	DesignCritiqueToolName:   {},
	DesignSkillsToolName:     {},
	DesignPresentToolName:    {},

	// Memory tools.
	MemorySearchToolName: {},
	MemoryWriteToolName:  {},
	rememberToolName:     {},
	recallToolName:       {},
	forgetToolName:       {},

	// Desktop Controller (accessibility-tree based UI automation) tools.
	DesktopAppsToolName:       {},
	DesktopObserveToolName:    {},
	DesktopFindToolName:       {},
	DesktopReadToolName:       {},
	DesktopClickToolName:      {},
	DesktopTypeToolName:       {},
	DesktopKeyToolName:        {},
	DesktopScrollToolName:     {},
	DesktopFocusToolName:      {},
	DesktopWaitToolName:       {},
	DesktopScreenshotToolName: {},
	DesktopClickAtToolName:    {},

	// Internal web / search / docs tools.
	FetchToolName:            {},
	WebSearchToolName:        {},
	BraveSearchToolName:      {}, // legacy alias of web_search
	PerplexitySearchToolName: {}, // legacy alias of web_search
	ExaSearchToolName:        {}, // legacy alias of web_search
	SourcegraphToolName:      {},
	Context7ResolveToolName:  {},
	Context7DocsToolName:     {},

	// Mesnada delegated-agent tools.
	mesnadaSpawnToolName:     {},
	mesnadaGetTaskToolName:   {},
	mesnadaListTasksToolName: {},
	mesnadaWaitTaskToolName:  {},
	mesnadaCancelToolName:    {},
	mesnadaOutputToolName:    {},
	mesnadaNoteToolName:      {},
	mesnadaSwarmToolName:     {},

	// Remembrances / KB / code-intelligence (RAG) tools.
	kbAddDocumentToolName:            {},
	kbSearchDocumentsToolName:        {},
	kbGetDocumentToolName:            {},
	kbDeleteDocumentToolName:         {},
	kbRelatedDocumentsToolName:       {},
	saveEventToolName:                {},
	searchEventsToolName:             {},
	hybridSearchRemembrancesToolName: {},
	codeIndexProjectToolName:         {},
	codeIndexStatusToolName:          {},
	codeHybridSearchToolName:         {},
	codeFindSymbolToolName:           {},
	codeFindReferencesToolName:       {},
	codeGetSymbolsOverviewName:       {},
	codeGetProjectStatsToolName:      {},
	codeDeleteProjectToolName:        {},
	codeReindexFileToolName:          {},
	codeListProjectsToolName:         {},
	codeSearchPatternToolName:        {},
	codeImpactAnalysisToolName:       {},
	codeRelatedFilesToolName:         {},
}

// IsBuiltinTool reports whether name is an agent-native tool that is always
// callable directly and is never registered in the MCP gateway catalog. Browser
// tools share the "browser_" prefix and are matched as a group.
func IsBuiltinTool(name string) bool {
	if _, ok := builtinToolNames[name]; ok {
		return true
	}
	return strings.HasPrefix(name, "browser_")
}

// IsDeferredBuiltin reports whether name is a heavy, optional built-in tool
// that is hidden from the per-request tool list by default when tool discovery
// is active. Such tools stay reachable through tool_search (search surfaces the
// schema, a later turn or tool_search tool_name executes it). Users can force
// any of them back to always-loaded via toolDiscovery.nonDeferredTools.
func IsDeferredBuiltin(name string) bool {
	switch {
	case strings.HasPrefix(name, "design_"),
		strings.HasPrefix(name, "desktop_"),
		strings.HasPrefix(name, "browser_"):
		return true
	}
	switch name {
	case CronCreateToolName, CronDeleteToolName, CronListToolName, ScheduleWakeupToolName,
		codeIndexProjectToolName, codeIndexStatusToolName, codeDeleteProjectToolName,
		codeReindexFileToolName, codeGetProjectStatsToolName,
		kbDeleteDocumentToolName, kbMarkOutdatedToolName,
		mesnadaListTasksToolName, mesnadaCancelToolName, mesnadaOutputToolName,
		mesnadaNoteToolName, mesnadaSwarmToolName,
		PandoSetupToolName, SavingsStatsToolName, SourcegraphToolName:
		return true
	}
	return false
}

// SupersedingTool returns the unified tool that supersedes name
// (memory_search for kb_search_documents, hybrid_search_remembrances,
// search_events and recall; memory_write for remember and kb_add_document), or
// "" when nothing does. The discovery policy defers a superseded tool only
// when its superseding tool is registered alongside it, so a tool set built
// without the unified tools (an MCP bridge, a narrow test or profile set)
// keeps the old tools visible.
func SupersedingTool(name string) string {
	return supersededToolAliases[strings.ToLower(name)]
}

// SupersededTools returns the legacy tools the unified tool name supersedes
// (the inverse of SupersedingTool), sorted, or nil when name supersedes none.
// Allow/deny lists written against the old names use it to keep meaning the
// same thing once the unified tool is the one actually offered.
func SupersededTools(name string) []string {
	var out []string
	for old, unified := range supersededToolAliases {
		if unified == name {
			out = append(out, old)
		}
	}
	slices.Sort(out)
	return out
}

// DeferredBuiltinSummary is the one-line hint advertised in tool_search's
// description so the model knows deferred groups exist.
const DeferredBuiltinSummary = "design_*, desktop_*, browser_*, cron_*/schedule_wakeup, code index admin (code_index_*, code_delete_project, code_reindex_file, code_get_project_stats), mesnada list/cancel/output/note/swarm, kb_delete_document, kb_mark_outdated, the old recall tools memory_search/memory_write replace, pando_setup, pando_stats, sourcegraph, plus MCP and Lua tools"
