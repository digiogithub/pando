package agent

import (
	"context"
	"sort"
	"strings"
	"sync"

	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tooldiscovery"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
)

// Provider-native tool search and server-side context editing.
//
// Pando's tool_search makes a deferred tool visible by appending it to the
// session's tool list. On Anthropic that list is the first segment of the
// prompt-cache prefix, so each discovery lost the cached system prompt and
// history, and on preserved-thinking models it also edited the conversation.
//
// When the request provider reports native tool search
// (provider.NativeToolSearchActiveFor), the session instead lists every
// deferred live tool of the discovery registry up front, sorted by name, and
// the request context names them (provider.WithDeferredTools) so the provider
// sends them with defer_loading:true plus its own search tool. The tools array
// then never changes when the model discovers a tool. Pando's tool_search stays
// available: it still reaches MCP catalog entries that have no live tool.
//
// Other providers keep the append-on-discovery behaviour.

// nativeToolSearchSessions holds the sessions whose current request provider
// runs native tool search. It is refreshed before every request
// (syncNativeToolSearch) so a model switch takes effect on the next turn.
var nativeToolSearchSessions sync.Map // sessionID -> struct{}

// maxNativeDeferredTools is the API limit of defer_loading tools per request.
const maxNativeDeferredTools = 10000

// syncNativeToolSearch records whether requests of sessionID through p use
// provider-native tool search.
func (a *agent) syncNativeToolSearch(sessionID string, p provider.Provider) {
	if sessionID == "" {
		return
	}
	if provider.NativeToolSearchActiveFor(p) {
		nativeToolSearchSessions.Store(sessionID, struct{}{})
		return
	}
	nativeToolSearchSessions.Delete(sessionID)
}

func nativeToolSearchOn(sessionID string) bool {
	if sessionID == "" {
		return false
	}
	_, ok := nativeToolSearchSessions.Load(sessionID)
	return ok
}

// nativeDeferredTools returns the live tools of the discovery registry that
// base does not already advertise (the deferred ones), sorted by name, with
// the same per-session filters toolsForSession applies to base.
func nativeDeferredTools(sessionID string, base []tools.BaseTool) []tools.BaseTool {
	discoveryMu.Lock()
	reg := discoveryReg
	discoveryMu.Unlock()
	if reg == nil {
		return nil
	}
	have := make(map[string]bool, len(base))
	for _, t := range base {
		have[t.Info().Name] = true
	}
	var extra []tools.BaseTool
	seen := map[string]bool{}
	for _, e := range reg.All() {
		t := e.Tool
		if t == nil {
			continue // catalog-only: reachable through Pando's tool_search
		}
		name := t.Info().Name
		if name == "" || name == "tool_search" || have[name] || seen[name] {
			continue
		}
		// Core tools are never deferred: one missing from base was left out of
		// this agent on purpose (read-only agents), so it must not come back
		// as a deferred tool. Heavy optional built-ins are deferred by policy
		// and stay eligible.
		if e.Metadata.Source == tooldiscovery.SourceCore && !tools.IsDeferredBuiltin(name) {
			continue
		}
		seen[name] = true
		extra = append(extra, t)
	}
	if len(extra) == 0 {
		return nil
	}
	if sessionHasXcodeBridge(sessionID) {
		extra = withoutGlobalXcodeBridgeTools(extra)
	}
	if !tools.SessionCanDelegate(sessionID) {
		extra = tools.WithoutDelegationSpawnTools(extra)
	}
	sort.SliceStable(extra, func(i, j int) bool { return extra[i].Info().Name < extra[j].Info().Name })
	if len(extra) > maxNativeDeferredTools {
		extra = extra[:maxNativeDeferredTools]
	}
	return extra
}

// nativeDeferredToolNames returns the names among advertised that the
// provider must send deferred for sessionID: the registry's deferred tools,
// minus any name a session MCP tool overrides.
func (a *agent) nativeDeferredToolNames(sessionID string, advertised []tools.BaseTool) []string {
	if !nativeToolSearchOn(sessionID) {
		return nil
	}
	deferred := map[string]bool{}
	for _, t := range nativeDeferredTools(sessionID, a.currentTools()) {
		deferred[t.Info().Name] = true
	}
	for _, t := range SessionTools(sessionID) {
		delete(deferred, t.Info().Name)
	}
	var names []string
	for _, t := range advertised {
		if n := t.Info().Name; deferred[n] {
			names = append(names, n)
		}
	}
	return names
}

// prepareProviderRequest returns the context and history for one provider
// request. It marks the deferred tools for native tool search and chooses
// between client-side tool-result clearing (prepareRequestHistory) and
// server-side clearing: on providers that need an append-only history
// (provider.ServerToolClearingActiveFor: preserved-thinking Claude models) the
// history is sent unchanged and the provider clears old results itself with
// the same thresholds, so replayed thinking stays valid and the cache prefix
// is not rewritten.
func (a *agent) prepareProviderRequest(ctx context.Context, sessionID string, msgs []message.Message, p provider.Provider, advertised []tools.BaseTool, window, lastPrompt int64) (context.Context, []message.Message) {
	if names := a.nativeDeferredToolNames(sessionID, advertised); len(names) > 0 {
		ctx = provider.WithDeferredTools(ctx, names)
	}
	if !provider.ServerToolClearingActiveFor(p) {
		return ctx, a.prepareRequestHistory(sessionID, msgs, window, lastPrompt)
	}
	if !a.toolResultClearingEnabled() {
		return ctx, msgs
	}
	return provider.WithServerToolClearing(ctx, serverToolClearingSpec(a.requestContextLimit(window))), msgs
}

// serverToolClearingSpec mirrors the client-side batching for a compaction
// trigger of limit tokens: clear when the input passes
// toolClearTriggerFraction of it and free at least down to
// toolClearTargetFraction, keeping the most recent results and the
// state-holding tools.
func serverToolClearingSpec(limit int64) provider.ServerToolClearing {
	spec := provider.ServerToolClearing{KeepToolUses: toolClearKeepRecent}
	if limit > 0 {
		spec.TriggerTokens = int64(float64(limit) * toolClearTriggerFraction)
		spec.ClearAtLeastTokens = int64(float64(limit) * (toolClearTriggerFraction - toolClearTargetFraction))
	}
	for name := range toolClearExcluded {
		spec.ExcludeTools = append(spec.ExcludeTools, strings.ToLower(name))
	}
	sort.Strings(spec.ExcludeTools)
	return spec
}
