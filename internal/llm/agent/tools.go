package agent

import (
	"context"
	"sync"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/history"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/luaengine"
	"github.com/digiogithub/pando/internal/mcpgateway"
	"github.com/digiogithub/pando/internal/mesnada/orchestrator"
	"github.com/digiogithub/pando/internal/permission"
	"github.com/digiogithub/pando/internal/rag"
	"github.com/digiogithub/pando/internal/session"
	"github.com/digiogithub/pando/internal/userinput"
)

var globalLuaManagerForTools *luaengine.FilterManager

func appendLuaTools(base []tools.BaseTool) []tools.BaseTool {
	if globalLuaManagerForTools == nil {
		return base
	}
	return append(base, tools.NewLuaTools(globalLuaManagerForTools)...)
}

// LuaTools returns the tools declared by the loaded Lua filters, or nil when
// no Lua manager is set. External surfaces (the MCP server) use it to expose
// the same Lua tools the agent gets.
func LuaTools() []tools.BaseTool {
	if globalLuaManagerForTools == nil {
		return nil
	}
	return tools.NewLuaTools(globalLuaManagerForTools)
}

// ToolDescription carries the minimal information the ContextTrimmer needs about each tool.
type ToolDescription struct {
	Name        string
	Description string
}

// ContextTrimmer analyzes the user's first message and recommends a minimal tool set
// to reduce context window usage by filtering irrelevant tools from the initial API call.
// It is wired from app.go via SetContextTrimmer.
type ContextTrimmer interface {
	// ProfileTask returns the recommended tool names for the task.
	// Returns nil/empty to indicate "use all tools" (e.g., on error or low confidence).
	ProfileTask(ctx context.Context, firstMessage string, availableTools []ToolDescription) ([]string, error)
}

// alwaysIncludedTools is the core safe set that must remain in the tool list regardless
// of context trimming. These tools are needed for basic file operations that any task may require.
var alwaysIncludedTools = map[string]bool{
	"bash":  true,
	"edit":  true,
	"view":  true,
	"glob":  true,
	"grep":  true,
	"write": true,
	"patch": true,
	"ls":    true,
	// AskUserQuestion lets the agent ask the user for input; it must never be
	// trimmed away, otherwise the agent loses the ability to clarify mid-task.
	tools.AskUserQuestionToolName: true,
	// pando_setup is how the agent inspects its own configuration, models and
	// session. Trimming it on the first message would hide that for the whole
	// session, since the need for it usually appears mid-task.
	tools.PandoSetupToolName: true,
	// The skill tool is how description-only skills are loaded.
	tools.SkillToolName: true,
}

// askUserQuestionEnabled reports whether the AskUserQuestion tool should be
// registered. It is enabled by default and only removed when explicitly
// disabled via [InternalTools] AskUserQuestionDisabled.
func askUserQuestionEnabled() bool {
	cfg := config.Get()
	if cfg == nil {
		return true
	}
	return !cfg.InternalTools.AskUserQuestionDisabled
}

// maybeAskUserQuestionTool returns the AskUserQuestion tool wrapped in a slice
// (empty when disabled) so it can be spread into a base tool list.
func maybeAskUserQuestionTool(userInput userinput.Service) []tools.BaseTool {
	if !askUserQuestionEnabled() {
		return nil
	}
	return []tools.BaseTool{tools.NewAskUserQuestionTool(userInput)}
}

// AskUserQuestionTools is maybeAskUserQuestionTool for external surfaces
// (the MCP server answers it through elicitation).
func AskUserQuestionTools(userInput userinput.Service) []tools.BaseTool {
	if userInput == nil {
		return nil
	}
	return maybeAskUserQuestionTool(userInput)
}

// filterToolsByNames returns the subset of allTools whose names are in the allowed set
// or in alwaysIncludedTools. If names is empty, all tools are returned unchanged.
func filterToolsByNames(allTools []tools.BaseTool, names []string) []tools.BaseTool {
	if len(names) == 0 {
		return allTools
	}
	allowed := make(map[string]bool, len(names))
	for _, n := range names {
		allowed[n] = true
	}
	result := make([]tools.BaseTool, 0, len(names)+len(alwaysIncludedTools))
	for _, t := range allTools {
		name := t.Info().Name
		if allowed[name] || alwaysIncludedTools[name] {
			result = append(result, t)
		}
	}
	return result
}

// toolDescriptionsFrom builds a []ToolDescription slice from a []tools.BaseTool
// so the ContextTrimmer knows the name and purpose of each available tool.
func toolDescriptionsFrom(baseTools []tools.BaseTool) []ToolDescription {
	descs := make([]ToolDescription, len(baseTools))
	for i, t := range baseTools {
		info := t.Info()
		descs[i] = ToolDescription{Name: info.Name, Description: info.Description}
	}
	return descs
}

// AdvertisedToolsForModel applies the per-model edit tool profile to the tool
// list sent to the provider. Dispatch must keep using the unfiltered list.
func AdvertisedToolsForModel(list []tools.BaseTool, model models.Model) []tools.BaseTool {
	return tools.AdvertisedEditTools(list, string(model.Provider), model.APIModel)
}

// sessionCronTools returns the session-scoped scheduler tools, or nothing when
// the feature is switched off (sessionCron.enabled=false or
// PANDO_DISABLE_SESSION_CRON=1).
func sessionCronTools(permissions permission.Service) []tools.BaseTool {
	if !config.SessionCronEnabled() {
		return nil
	}
	return []tools.BaseTool{
		tools.NewCronCreateTool(permissions),
		tools.NewCronDeleteTool(),
		tools.NewCronListTool(),
		tools.NewScheduleWakeupTool(permissions),
	}
}

func CoderAgentTools(
	permissions permission.Service,
	history history.Service,
	lspProvider tools.LSPProvider,
	userInput userinput.Service,
	sessions session.Service,
) []tools.BaseTool {
	return ApplyToolDiscovery(appendLuaTools(coderAgentTools(permissions, history, lspProvider, userInput, sessions)), nil)
}

// coderAgentTools is the set CoderAgentTools builds, before extension policy and
// tool discovery: both must run once over the final set.
func coderAgentTools(
	permissions permission.Service,
	history history.Service,
	lspProvider tools.LSPProvider,
	userInput userinput.Service,
	sessions session.Service,
) []tools.BaseTool {
	ctx := context.Background()
	otherTools := GetMcpTools(ctx, permissions)
	if lspProvider != nil {
		otherTools = append(otherTools, tools.NewDiagnosticsTool(lspProvider))
	}
	cfg := config.Get()
	if cfg != nil {
		it := cfg.InternalTools
		if it.FetchEnabled {
			otherTools = append(otherTools, tools.NewFetchTool(permissions))
		}
		if len(it.WebSearchEngines()) > 0 {
			otherTools = append(otherTools, tools.NewWebSearchTool(permissions))
		}
		if it.SourcegraphEnabled {
			otherTools = append(otherTools, tools.NewSourcegraphTool())
		}
		if it.Context7Enabled {
			otherTools = append(otherTools, tools.NewContext7Tools()...)
		}
		if it.BrowserEnabled {
			otherTools = append(otherTools,
				tools.NewBrowserNavigateTool(permissions),
				tools.NewBrowserScreenshotTool(),
				tools.NewBrowserGetContentTool(),
				tools.NewBrowserEvaluateTool(permissions),
				tools.NewBrowserClickTool(),
				tools.NewBrowserFillTool(),
				tools.NewBrowserScrollTool(),
				tools.NewBrowserConsoleLogsTool(),
				tools.NewBrowserNetworkTool(),
				tools.NewBrowserPDFTool(),
			)
		}
		if it.DesktopEnabled {
			otherTools = append(otherTools,
				tools.NewDesktopAppsTool(),
				tools.NewDesktopObserveTool(),
				tools.NewDesktopFindTool(),
				tools.NewDesktopReadTool(),
				tools.NewDesktopClickTool(permissions),
				tools.NewDesktopTypeTool(permissions),
				tools.NewDesktopKeyTool(permissions),
				tools.NewDesktopScrollTool(permissions),
				tools.NewDesktopFocusTool(permissions),
				tools.NewDesktopWaitTool(),
				tools.NewDesktopScreenshotTool(permissions),
				tools.NewDesktopClickAtTool(permissions),
			)
		}
	}
	base := []tools.BaseTool{
		tools.NewBashTool(permissions),
		tools.NewEditTool(lspProvider, permissions, history),
		tools.NewGlobTool(),
		tools.NewGrepTool(),
		tools.NewLsTool(),
		tools.NewViewTool(lspProvider),
		tools.NewImageCropTool(),
		tools.NewCacheReadTool(),
		tools.NewCacheStatsTool(),
		tools.NewSavingsStatsTool(),
		tools.NewPandoSetupTool(NewSetupBridge(sessions), lspProvider),
		tools.NewPatchTool(lspProvider, permissions, history),
		tools.NewWriteTool(lspProvider, permissions, history),
		tools.NewTodoWriteTool(),
		tools.NewSessionHistoryTool(),
	}
	base = append(base, maybeAskUserQuestionTool(userInput)...)
	base = append(base, sessionCronTools(permissions)...)
	base = append(base, AgentdTools(permissions)...)
	base = append(base, DesignTools(permissions)...)
	base = append(base, otherTools...)
	return base
}

var coderToolsMu sync.Mutex

func CoderAgentToolsWithMesnada(
	mesnadaOrchestrator *orchestrator.Orchestrator,
	remembrances *rag.RemembrancesService,
	gateway *mcpgateway.Gateway,
	permissions permission.Service,
	history history.Service,
	lspProvider tools.LSPProvider,
	userInput userinput.Service,
	sessions session.Service,
) []tools.BaseTool {
	// Building the set and syncing it into the shared discovery registry is one
	// step: an older build finishing last would bring back what a newer one removed.
	coderToolsMu.Lock()
	defer coderToolsMu.Unlock()

	ctx := context.Background()

	var baseTools []tools.BaseTool
	if gateway != nil {
		// Unified discovery path (ToolDiscovery.Enabled): favorites are exposed
		// directly and the rest of the MCP catalog becomes searchable and
		// executable through the single tool_search tool wired in
		// ApplyToolDiscovery. Legacy path: catalog + call proxy tools.
		var gatewayTools []tools.BaseTool
		if cfg := config.Get(); cfg != nil && cfg.ToolDiscovery.Enabled {
			gatewayTools = GetMcpFavoriteTools(ctx, permissions, gateway)
		} else {
			gatewayTools = GetMcpToolsWithGateway(ctx, permissions, gateway)
		}
		baseTools = append(
			[]tools.BaseTool{
				tools.NewBashTool(permissions),
				tools.NewEditTool(lspProvider, permissions, history),
				tools.NewGlobTool(),
				tools.NewGrepTool(),
				tools.NewLsTool(),
				tools.NewViewTool(lspProvider),
				tools.NewImageCropTool(),
				tools.NewCacheReadTool(),
				tools.NewCacheStatsTool(),
				tools.NewSavingsStatsTool(),
				tools.NewPandoSetupTool(NewSetupBridge(sessions), lspProvider),
				tools.NewPatchTool(lspProvider, permissions, history),
				tools.NewWriteTool(lspProvider, permissions, history),
				tools.NewTodoWriteTool(),
				tools.NewSessionHistoryTool(),
			},
			maybeAskUserQuestionTool(userInput)...,
		)
		baseTools = append(baseTools, sessionCronTools(permissions)...)
		baseTools = append(baseTools, AgentdTools(permissions)...)
		baseTools = append(baseTools, DesignTools(permissions)...)
		baseTools = append(baseTools, gatewayTools...)
		if lspProvider != nil {
			baseTools = append(baseTools, tools.NewDiagnosticsTool(lspProvider))
		}
	} else {
		// CoderAgentTools already includes MCP server tools and internal tools
		// (web_search/Context7/Browser), so we skip adding them again below.
		baseTools = coderAgentTools(
			permissions,
			history,
			lspProvider,
			userInput,
			sessions,
		)
	}
	// Only add internal tools when using the gateway path; CoderAgentTools already
	// adds them when gateway is nil.
	if gateway != nil {
		cfg := config.Get()
		if cfg != nil {
			it := cfg.InternalTools
			if it.FetchEnabled {
				baseTools = append(baseTools, tools.NewFetchTool(permissions))
			}
			if len(it.WebSearchEngines()) > 0 {
				baseTools = append(baseTools, tools.NewWebSearchTool(permissions))
			}
			if it.SourcegraphEnabled {
				baseTools = append(baseTools, tools.NewSourcegraphTool())
			}
			if it.Context7Enabled {
				baseTools = append(baseTools, tools.NewContext7Tools()...)
			}
			if it.BrowserEnabled {
				baseTools = append(baseTools,
					tools.NewBrowserNavigateTool(permissions),
					tools.NewBrowserScreenshotTool(),
					tools.NewBrowserGetContentTool(),
					tools.NewBrowserEvaluateTool(permissions),
					tools.NewBrowserClickTool(),
					tools.NewBrowserFillTool(),
					tools.NewBrowserScrollTool(),
					tools.NewBrowserConsoleLogsTool(),
					tools.NewBrowserNetworkTool(),
					tools.NewBrowserPDFTool(),
				)
			}
			if it.DesktopEnabled {
				baseTools = append(baseTools,
					tools.NewDesktopAppsTool(),
					tools.NewDesktopObserveTool(),
					tools.NewDesktopFindTool(),
					tools.NewDesktopReadTool(),
					tools.NewDesktopClickTool(permissions),
					tools.NewDesktopTypeTool(permissions),
					tools.NewDesktopKeyTool(permissions),
					tools.NewDesktopScrollTool(permissions),
					tools.NewDesktopFocusTool(permissions),
					tools.NewDesktopWaitTool(),
					tools.NewDesktopScreenshotTool(permissions),
					tools.NewDesktopClickAtTool(permissions),
				)
			}
		}
	}
	if mesnadaOrchestrator != nil {
		baseTools = append(baseTools,
			tools.NewMesnadaSpawnTool(mesnadaOrchestrator, permissions),
			tools.NewMesnadaGetTaskTool(mesnadaOrchestrator),
			tools.NewMesnadaListTasksTool(mesnadaOrchestrator),
			tools.NewMesnadaWaitTaskTool(mesnadaOrchestrator),
			tools.NewMesnadaCancelTaskTool(mesnadaOrchestrator),
			tools.NewMesnadaGetOutputTool(mesnadaOrchestrator),
			tools.NewMesnadaNoteTool(mesnadaOrchestrator),
		)
		// The non-blocking mesnada_await tool relies on idle-loop resurrection to
		// wake the parent. Only register it when both delegation and the
		// resurrection mechanism are enabled; otherwise the model could end its
		// turn with no wake event (deadlock). When unregistered, the model falls
		// back to the blocking mesnada_wait_task tool.
		if cfg := config.Get(); cfg != nil {
			del := cfg.Mesnada.Delegation
			if del.Enabled && del.ResurrectIdleLoop {
				baseTools = append(baseTools, tools.NewMesnadaAwaitTool(mesnadaOrchestrator))
			}
			// The swarm helper builds a verify-gated fan-out/merge workgraph; the
			// gate + conclusion forwarding only work when delegation is enabled.
			if del.Enabled {
				baseTools = append(baseTools, tools.NewMesnadaSwarmTool(mesnadaOrchestrator, permissions))
			}
		}
	}
	if remembrances != nil {
		memoriesEnabled, memoryTTL := false, 0
		if cfg := config.Get(); cfg != nil {
			memoriesEnabled, memoryTTL = cfg.Remembrances.MemoryEnabled, cfg.Remembrances.MemoryDefaultTTLDays
		}
		// memory_search / memory_write are the model-facing recall surface.
		// The tools they supersede stay registered but deferred (see
		// tools.IsDeferredBuiltin): tool_search still loads them, and a call
		// under an old name is routed to the unified tool, which runs the old
		// implementation (tools.ResolveToolAlias).
		baseTools = append(baseTools,
			tools.NewMemorySearchTool(remembrances, memoriesEnabled, memoryTTL),
			tools.NewMemoryWriteTool(remembrances.KB, memoriesEnabled, memoryTTL),
			tools.NewKBAddDocumentTool(remembrances.KB),
			tools.NewKBSearchDocumentsTool(remembrances.KB),
			tools.NewKBGetDocumentTool(remembrances.KB),
			tools.NewKBDeleteDocumentTool(remembrances.KB),
			tools.NewKBMarkOutdatedTool(remembrances.KB),
			tools.NewSaveEventTool(remembrances.Events),
			tools.NewSearchEventsTool(remembrances.Events),
			tools.NewHybridSearchRemembrancesTool(remembrances),
			tools.NewCodeIndexProjectTool(remembrances.Code),
			tools.NewCodeIndexStatusTool(remembrances.Code),
			tools.NewCodeHybridSearchTool(remembrances.Code),
			tools.NewCodeFindSymbolTool(remembrances.Code),
			tools.NewCodeFindReferencesTool(remembrances.Code),
			tools.NewCodeGetSymbolsOverviewTool(remembrances.Code),
			tools.NewCodeGetProjectStatsTool(remembrances.Code),
			tools.NewCodeDeleteProjectTool(remembrances.Code),
			tools.NewCodeReindexFileTool(remembrances.Code),
			tools.NewCodeListProjectsTool(remembrances.Code),
			tools.NewCodeSearchPatternTool(remembrances.Code),
			tools.NewCodeImpactAnalysisTool(remembrances.Code),
			tools.NewCodeRelatedFilesTool(remembrances.Code),
		)
		// The wiki graph navigator only exists when the graph does: with
		// KBWikiLinks off it would answer empty on every call.
		if remembrances.KB != nil && remembrances.KB.WikiLinksEnabled() {
			baseTools = append(baseTools, tools.NewKBRelatedDocumentsTool(remembrances.KB))
		}
		if memoriesEnabled {
			baseTools = append(baseTools,
				tools.NewRememberTool(remembrances.KB, memoryTTL),
				tools.NewRecallTool(remembrances.KB, memoryTTL),
				tools.NewForgetTool(remembrances.KB),
			)
		}
	}
	result := appendLuaTools(baseTools)
	return ApplyToolDiscovery(result, gateway)
}

// ContextEnricherAgentTools returns the read-only retrieval tool set used by the
// context-enrichment agent loop: knowledge base, memories, past events and the code
// index, plus plain file inspection. No tool in this set can modify state, so the loop
// can never touch the workspace while it gathers context for the main agent.
func ContextEnricherAgentTools(remembrances *rag.RemembrancesService, lspProvider tools.LSPProvider) []tools.BaseTool {
	base := []tools.BaseTool{
		tools.NewGlobTool(),
		tools.NewGrepTool(),
		tools.NewLsTool(),
		tools.NewViewTool(lspProvider),
	}
	if remembrances != nil {
		memoriesEnabled, memoryTTL := false, 0
		if cfg := config.Get(); cfg != nil {
			memoriesEnabled, memoryTTL = cfg.Remembrances.MemoryEnabled, cfg.Remembrances.MemoryDefaultTTLDays
		}
		// memory_search is the broad first step: it covers KB documents, stored
		// facts, past sessions and the code index in one call, so the separate
		// kb_search_documents / recall / search_events / hybrid_search_remembrances
		// tools would only add schema tokens and redundant round trips. The rest
		// are the drill-down tools the prompt names.
		base = append(base,
			tools.NewMemorySearchTool(remembrances, memoriesEnabled, memoryTTL),
			tools.NewKBGetDocumentTool(remembrances.KB),
			tools.NewCodeHybridSearchTool(remembrances.Code),
			tools.NewCodeFindSymbolTool(remembrances.Code),
			tools.NewCodeFindReferencesTool(remembrances.Code),
			tools.NewCodeGetSymbolsOverviewTool(remembrances.Code),
			tools.NewCodeSearchPatternTool(remembrances.Code),
			tools.NewCodeRelatedFilesTool(remembrances.Code),
			tools.NewCodeListProjectsTool(remembrances.Code),
		)
		if remembrances.KB != nil && remembrances.KB.WikiLinksEnabled() {
			base = append(base, tools.NewKBRelatedDocumentsTool(remembrances.KB))
		}
	}
	return ApplyExtensionPolicy(base)
}

func TaskAgentTools(lspProvider tools.LSPProvider) []tools.BaseTool {
	base := []tools.BaseTool{
		tools.NewGlobTool(),
		tools.NewGrepTool(),
		tools.NewLsTool(),
		tools.NewViewTool(lspProvider),
		tools.NewCacheReadTool(),
	}
	if cfg := config.Get(); cfg != nil && cfg.InternalTools.SourcegraphEnabled {
		base = append(base, tools.NewSourcegraphTool())
	}
	return ApplyExtensionPolicy(appendLuaTools(base))
}

// DesignTools returns the full Design Studio tool set. The Design Studio is
// always active; MCP server mode decides separately whether to expose these
// tools to external clients.
func DesignTools(permissions permission.Service) []tools.BaseTool {
	return []tools.BaseTool{
		tools.NewDesignCreateTool(permissions),
		tools.NewDesignRenderTool(),
		tools.NewDesignInspectTool(),
		tools.NewDesignPatchTool(permissions),
		tools.NewDesignScreenshotTool(),
		tools.NewDesignVersionsTool(permissions),
		tools.NewDesignExportTool(permissions),
		tools.NewDesignCanvasTool(permissions),
		tools.NewDesignSystemTool(permissions),
		tools.NewDesignCritiqueTool(),
		tools.NewDesignSkillsTool(permissions),
		tools.NewDesignPresentTool(),
	}
}

// nativeSearchDuplicates are Pando's own web search tools. They are not
// advertised when the agent's model runs a provider-native web search (see
// provider.NativeWebSearchActive); dispatch still finds them by name.
var nativeSearchDuplicates = map[string]bool{
	tools.WebSearchToolName: true,
}

// withoutNativeDuplicateTools drops Pando's search tools from the advertised
// list when requests through p carry a provider-native web search (Anthropic
// server tool, or OpenAI Responses built-in web_search) for agentName.
func withoutNativeDuplicateTools(list []tools.BaseTool, agentName string, p provider.Provider) []tools.BaseTool {
	if !provider.NativeWebSearchActiveFor(p, agentName) {
		return list
	}
	out := make([]tools.BaseTool, 0, len(list))
	for _, t := range list {
		if !nativeSearchDuplicates[t.Info().Name] {
			out = append(out, t)
		}
	}
	return out
}
