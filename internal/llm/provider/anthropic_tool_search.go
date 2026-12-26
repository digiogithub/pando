package provider

// Native (server-side) tool search for the Anthropic Messages API.
//
// Pando's own tool_search surfaces a deferred tool by appending it to the
// request's tools array. tools is the first segment of the prompt-cache
// prefix, so every discovery used to invalidate the cached system prompt and
// the whole history (and, on models with preserved thinking, every replayed
// thinking block: rebuilding tools is a history edit).
//
// On models with the capability (models.AnthropicCapabilities.ToolSearch) the
// agent instead sends EVERY deferred tool up front with defer_loading:true plus
// the server tool search tool. Per the platform docs ("Tool search tool",
// checked 2026-12-26):
//   - deferred tools are excluded from the system-prompt prefix, so the cached
//     prefix stays stable while the catalogue grows or is searched;
//   - the API runs the search and answers with a server_tool_use block plus a
//     tool_search_tool_result block holding tool_reference entries, which it
//     expands into full definitions itself;
//   - both blocks must be passed back unchanged on the next request (they are
//     stored and replayed verbatim by the server-tool machinery in
//     anthropic_server_tools.go), and no tool_result is ever sent for the
//     srvtoolu_ id;
//   - a deferred tool cannot carry cache_control (400), and at least one tool
//     must stay non-deferred (the search tool itself is never deferred);
//   - adding a defer_loading tool nothing has referenced yet is not a history
//     edit for the preserved-thinking check.
// No beta header is required. Pando uses the BM25 variant (natural-language
// queries), which suits its descriptive tool names better than regex.
//
// The agent decides which tools are deferred and passes their names through
// the request context (WithDeferredTools); other providers never see them.

import (
	"context"
	"encoding/json"
	"os"
	"strings"

	"github.com/digiogithub/pando/internal/llm/models"
)

// Tool search tool type/name sent on capable models.
const (
	anthropicToolSearchType = "tool_search_tool_bm25_20251119"
	anthropicToolSearchName = "tool_search_tool_bm25"
)

// nativeToolSearchEnv disables native tool search when set to a false value
// ("0", "false", "off"), as a kill switch.
const nativeToolSearchEnv = "PANDO_ANTHROPIC_NATIVE_TOOL_SEARCH"

type deferredToolsKey struct{}

// WithDeferredTools marks the named tools of the request as deferred
// (defer_loading:true). Only providers that report native tool search honour
// it; see NativeToolSearchActiveFor.
func WithDeferredTools(ctx context.Context, names []string) context.Context {
	if len(names) == 0 {
		return ctx
	}
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return context.WithValue(ctx, deferredToolsKey{}, set)
}

// deferredToolsFrom returns the deferred tool names carried by ctx.
func deferredToolsFrom(ctx context.Context) map[string]bool {
	if ctx == nil {
		return nil
	}
	set, _ := ctx.Value(deferredToolsKey{}).(map[string]bool)
	return set
}

// nativeToolSearchReporter is implemented by provider clients (and wrappers)
// that can run a provider-native tool search over deferred tools.
type nativeToolSearchReporter interface {
	nativeToolSearchActive() bool
}

// NativeToolSearchActiveFor reports whether requests through p can send
// deferred tools (defer_loading) with the provider's own tool search. It is
// false for every provider that does not report the capability.
func NativeToolSearchActiveFor(p Provider) bool {
	if p == nil {
		return false
	}
	if r, ok := p.(nativeToolSearchReporter); ok {
		return r.nativeToolSearchActive()
	}
	return false
}

func (p *baseProvider[C]) nativeToolSearchActive() bool {
	if r, ok := any(p.client).(nativeToolSearchReporter); ok {
		return r.nativeToolSearchActive()
	}
	return false
}

func (ip *instrumentedProvider) nativeToolSearchActive() bool {
	return NativeToolSearchActiveFor(ip.inner)
}

// nativeToolSearchActive: first-party Claude API (Bedrock goes through its own
// provider and keeps Pando's tool_search) and a model with the capability.
func (a *anthropicClient) nativeToolSearchActive() bool {
	if a.options.useBedrock {
		return false
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv(nativeToolSearchEnv))); v == "0" || v == "false" || v == "off" || v == "no" {
		return false
	}
	return a.providerOptions.model.Provider == models.ProviderAnthropic &&
		models.AnthropicCapabilitiesFor(a.providerOptions.model.APIModel).ToolSearch
}

// requestDeferredTools returns the deferred names that apply to this request:
// none unless native tool search is active.
func (a *anthropicClient) requestDeferredTools(ctx context.Context) map[string]bool {
	set := deferredToolsFrom(ctx)
	if len(set) == 0 || !a.nativeToolSearchActive() {
		return nil
	}
	return set
}

// toolSearchToolDef is the tools[] entry of the server tool search tool.
func toolSearchToolDef() json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"type": anthropicToolSearchType, "name": anthropicToolSearchName})
	return raw
}

// toolSearchResultSummary summarizes a tool_search_tool_result block for the
// UI: the tool names the search surfaced, or the error code.
func toolSearchResultSummary(content json.RawMessage) string {
	var res struct {
		Type           string `json:"type"`
		ErrorCode      string `json:"error_code"`
		ToolReferences []struct {
			ToolName string `json:"tool_name"`
		} `json:"tool_references"`
	}
	if json.Unmarshal(content, &res) != nil {
		return "Executed by the provider."
	}
	if len(res.ToolReferences) == 0 {
		return "No matching tools."
	}
	names := make([]string, 0, len(res.ToolReferences))
	for _, r := range res.ToolReferences {
		names = append(names, r.ToolName)
	}
	return "Loaded tools: " + strings.Join(names, ", ")
}
