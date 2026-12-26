package provider

// Server-side tool-result clearing for models with preserved thinking.
//
// Pando normally clears old tool results client-side (agent/context_budget.go):
// the outgoing request carries a placeholder instead of the result. On models
// whose replayed thinking blocks go through the history-editing check
// (models.AnthropicCapabilities.PreservedThinking: Opus/Sonnet/Haiku 5.5,
// Fable 5.1+, Mythos) that rewrite is an edit of an earlier turn and
// invalidates every later thinking block: the replay had to fall back to the
// in-flight turn only, the cache prefix restarted, and the API could 400.
//
// The documented append-only form (claude-api shared/model-migration.md,
// "Breaking change 3": "Deleting old tool results / snipping old turns
// client-side -> server-side context editing (tool-result clearing) or
// compaction - they don't count as edits") is clear_tool_uses_20250919 under
// the context-management-2025-06-27 beta: the client keeps sending the full,
// append-only history and the API clears old results before the model sees it.
// The agent asks for it per request through WithServerToolClearing, with the
// same batching thresholds it uses client-side, and stops clearing locally.

import (
	"context"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/digiogithub/pando/internal/llm/models"
)

// ServerToolClearing configures one request's server-side tool-result
// clearing. Zero numeric fields leave the API defaults.
type ServerToolClearing struct {
	// TriggerTokens: input-token count at which clearing starts.
	TriggerTokens int64
	// KeepToolUses: most recent tool uses that are never cleared.
	KeepToolUses int
	// ClearAtLeastTokens: minimum a clearing pass must free (protects the
	// prompt cache from small, frequent invalidations).
	ClearAtLeastTokens int64
	// ExcludeTools: tools whose results are never cleared (default list when
	// empty).
	ExcludeTools []string
}

type serverToolClearingKey struct{}

// WithServerToolClearing asks the provider to clear old tool results
// server-side for this request. Providers without the capability ignore it;
// check ServerToolClearingActiveFor first.
func WithServerToolClearing(ctx context.Context, spec ServerToolClearing) context.Context {
	return context.WithValue(ctx, serverToolClearingKey{}, spec)
}

func serverToolClearingFrom(ctx context.Context) (ServerToolClearing, bool) {
	if ctx == nil {
		return ServerToolClearing{}, false
	}
	spec, ok := ctx.Value(serverToolClearingKey{}).(ServerToolClearing)
	return spec, ok
}

// serverToolClearingReporter is implemented by provider clients (and the
// wrappers around them) that clear tool results server-side and need an
// append-only history instead of client-side clearing.
type serverToolClearingReporter interface {
	serverToolClearingActive() bool
}

// ServerToolClearingActiveFor reports whether requests through p should keep
// their history append-only and leave tool-result clearing to the provider
// (WithServerToolClearing). False for every provider that does not report it.
func ServerToolClearingActiveFor(p Provider) bool {
	if p == nil {
		return false
	}
	if r, ok := p.(serverToolClearingReporter); ok {
		return r.serverToolClearingActive()
	}
	return false
}

func (p *baseProvider[C]) serverToolClearingActive() bool {
	if r, ok := any(p.client).(serverToolClearingReporter); ok {
		return r.serverToolClearingActive()
	}
	return false
}

func (ip *instrumentedProvider) serverToolClearingActive() bool {
	return ServerToolClearingActiveFor(ip.inner)
}

// serverToolClearingActive: first-party API, a model that both runs the
// preserved-thinking check and accepts context_management edits.
func (a *anthropicClient) serverToolClearingActive() bool {
	if a.options.useBedrock || a.providerOptions.model.Provider != models.ProviderAnthropic {
		return false
	}
	caps := models.AnthropicCapabilitiesFor(a.providerOptions.model.APIModel)
	return caps.PreservedThinking && caps.ContextManagement
}

// requestContextManagementBody returns the context_management object for a
// request: the account configuration when it is enabled, otherwise the
// per-request clearing the agent asked for (supported models only).
func (a *anthropicClient) requestContextManagementBody(ctx context.Context, p anthropicPlan) map[string]any {
	if cm := a.contextManagementBody(p); cm != nil {
		return cm
	}
	spec, ok := serverToolClearingFrom(ctx)
	if !ok || !a.serverToolClearingActive() {
		return nil
	}
	edit := map[string]any{"type": clearToolUsesEditType}
	if spec.TriggerTokens > 0 {
		edit["trigger"] = map[string]any{"type": "input_tokens", "value": spec.TriggerTokens}
	}
	if spec.KeepToolUses > 0 {
		edit["keep"] = map[string]any{"type": "tool_uses", "value": spec.KeepToolUses}
	}
	if spec.ClearAtLeastTokens > 0 {
		edit["clear_at_least"] = map[string]any{"type": "input_tokens", "value": spec.ClearAtLeastTokens}
	}
	exclude := spec.ExcludeTools
	if len(exclude) == 0 {
		exclude = defaultContextManagementExcludeTools
	}
	edit["exclude_tools"] = exclude
	return map[string]any{"edits": []any{edit}}
}

// requestOptions returns every per-request option: thinking / effort JSON
// overrides, context_management, structured output, and one final
// anthropic-beta header carrying all the flags the request needs (a later
// WithHeader replaces an earlier one, so the header is built once here).
func (a *anthropicClient) requestOptions(ctx context.Context, beta bool) []option.RequestOption {
	p := a.plan()
	opts := a.thinkingJSONOptions(p)
	var extra []string
	if beta {
		extra = append(extra, anthropicFilesBeta)
	}
	if cm := a.requestContextManagementBody(ctx, p); cm != nil {
		opts = append(opts, option.WithJSONSet("context_management", cm))
		extra = append(extra, anthropicContextManagementBeta)
	}
	if len(extra) > 0 {
		opts = append(opts, option.WithHeader("anthropic-beta", a.requestBetaHeader(extra...)))
	}
	return append(opts, anthropicStructuredOutputOptions(ctx)...)
}

// hasBetaFlag reports whether a comma-separated anthropic-beta value lists flag.
func hasBetaFlag(header, flag string) bool {
	for _, v := range strings.Split(header, ",") {
		if strings.TrimSpace(v) == flag {
			return true
		}
	}
	return false
}
