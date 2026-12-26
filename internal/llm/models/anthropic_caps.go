package models

import (
	"regexp"
	"strings"
)

// AnthropicCapabilities describes what the Anthropic Messages API accepts for a
// given model id. It replaces scattered model-name checks: every request-shape
// decision (thinking mode, effort, sampling, context editing, ...) is derived
// from this single table.
//
// The zero value describes an unknown model: callers keep their legacy
// behaviour (manual thinking budget, sampling parameters allowed).
type AnthropicCapabilities struct {
	// Known is true when the model id matched a known Claude family.
	Known bool
	// AdaptiveThinking: thinking {type:"adaptive"} is the on-mode and manual
	// budget_tokens is rejected (or deprecated) for the model.
	AdaptiveThinking bool
	// EffortParam: the model accepts output_config.effort.
	EffortParam bool
	// EffortLevels lists the accepted effort values, weakest first.
	EffortLevels []string
	// ThinkingCannotBeDisabled: thinking is always on; {type:"disabled"} and
	// budget_tokens return a 400. Pando never sends them on these models.
	ThinkingCannotBeDisabled bool
	// BetweenToolsThinking: the model's off-switch for thinking is
	// thinking {type:"between_tools"} (no other field), accepted only at
	// effort high or below. Claude Sonnet 5.5.
	BetweenToolsThinking bool
	// ContextManagement: the model accepts context_management edits
	// (beta context-management-2025-06-27).
	ContextManagement bool
	// MaxBudget caps the manual thinking budget (0 = no model-specific cap).
	MaxBudget int64
	// NoSampling: temperature/top_p/top_k are rejected (400).
	NoSampling bool
	// NoPrefill: a trailing assistant message (prefill) is rejected (400).
	NoPrefill bool
	// NoForcedToolChoice: tool_choice any/tool is rejected (400).
	NoForcedToolChoice bool
	// PreservedThinking: replayed thinking blocks go through the history-editing
	// check, so the history must be append-only between requests.
	PreservedThinking bool
	// SupportsMidConversationSystem: role "system" messages are accepted inside
	// messages[] (no beta header).
	SupportsMidConversationSystem bool
	// WebSearchToolType / WebFetchToolType are the server tool type versions
	// the model accepts for Anthropic's native web search / web fetch ("" =
	// unsupported). Claude 4.6 and later take the dynamic-filtering variants
	// (_20260318); Claude 4.0-4.5 only the basic ones. Pando enables them only
	// for Claude 4.x / 5.x.
	WebSearchToolType string
	WebFetchToolType  string
	// ToolSearch: the model accepts the server-side tool search tool
	// (tool_search_tool_regex_20251119 / tool_search_tool_bm25_20251119) and
	// tools marked defer_loading:true. Platform docs "Tool search tool"
	// (checked 2026-12-26), supportedModels: Claude Opus 4.5, Haiku 4.5, and
	// every Claude 4.6+ model (Opus/Sonnet 4.6, Opus 4.7/4.8, all 5.x incl.
	// Fable/Mythos). Sonnet 4.5 is not listed.
	ToolSearch bool
}

// Anthropic server tool type versions (claude-api skill, Server Tools table,
// cached 2026-11; platform docs "Web search tool" / "Web fetch tool").
const (
	AnthropicWebSearchDynamic = "web_search_20260318"
	AnthropicWebFetchDynamic  = "web_fetch_20260318"
	AnthropicWebSearchBasic   = "web_search_20250305"
	AnthropicWebFetchBasic    = "web_fetch_20250910"
)

var (
	anthropicFullEfforts = []string{"low", "medium", "high", "xhigh", "max"}
	anthropic46Levels    = []string{"low", "medium", "high", "max"}
	anthropicBaseLevels  = []string{"low", "medium", "high"}

	// claude-<family>-<major>[-<minor>] (current naming).
	anthropicNewIDRE = regexp.MustCompile(`^claude-(opus|sonnet|haiku|fable|mythos)-(\d+)(?:[-.](\d{1,2}))?(?:$|[-.@:_])`)
	// claude-<major>[-<minor>]-<family> (legacy naming, e.g. claude-3-7-sonnet).
	anthropicOldIDRE = regexp.MustCompile(`^claude-(\d+)(?:[-.](\d{1,2}))?-(opus|sonnet|haiku)(?:$|[-.@:_])`)
)

// ParseAnthropicModelID extracts the family and version from a Claude model id.
// It tolerates provider prefixes (anthropic., us.anthropic., global.anthropic.,
// anthropic/), Vertex "@date" and Bedrock ":0" suffixes. ok is false for ids
// that are not Claude models.
func ParseAnthropicModelID(id string) (family string, major, minor int, ok bool) {
	s := strings.ToLower(strings.TrimSpace(id))
	i := strings.Index(s, "claude-")
	if i < 0 {
		return "", 0, 0, false
	}
	s = s[i:]
	if m := anthropicNewIDRE.FindStringSubmatch(s); m != nil {
		return m[1], atoi(m[2], ""), atoi(m[3], ""), true
	}
	if m := anthropicOldIDRE.FindStringSubmatch(s); m != nil {
		return m[3], atoi(m[1], ""), atoi(m[2], ""), true
	}
	return "", 0, 0, false
}

// AnthropicCapabilitiesFor resolves the capability table entry for an API
// model id. Unknown ids return the zero value.
func AnthropicCapabilitiesFor(apiModel string) AnthropicCapabilities {
	family, major, minor, ok := ParseAnthropicModelID(apiModel)
	if !ok {
		return AnthropicCapabilities{}
	}
	v := major*100 + minor
	caps := AnthropicCapabilities{Known: true}

	switch {
	case v >= 500: // Claude 5 generation, including fable / mythos.
		caps.AdaptiveThinking = true
		caps.EffortParam = true
		caps.EffortLevels = anthropicFullEfforts
		caps.ContextManagement = true
		caps.NoSampling = true
		caps.NoPrefill = true
		switch family {
		case "fable", "mythos":
			caps.ThinkingCannotBeDisabled = true
			caps.SupportsMidConversationSystem = true
			caps.NoForcedToolChoice = v >= 501
			caps.PreservedThinking = v >= 501
			if family == "mythos" {
				caps.PreservedThinking = true
			}
		case "opus":
			caps.SupportsMidConversationSystem = true
			if v >= 505 {
				caps.ThinkingCannotBeDisabled = true
				caps.NoForcedToolChoice = true
				caps.PreservedThinking = true
			}
		case "sonnet":
			if v >= 505 {
				// disabled thinking 400s; the off-switch is {type:"between_tools"}.
				caps.ThinkingCannotBeDisabled = true
				caps.BetweenToolsThinking = true
				caps.NoForcedToolChoice = true
				caps.PreservedThinking = true
				caps.SupportsMidConversationSystem = true
			}
		case "haiku":
			caps.SupportsMidConversationSystem = true
			// Haiku 5.5 runs the history-editing check (claude-api
			// shared/model-migration.md, "Migrating to Claude Haiku 5.5").
			caps.PreservedThinking = v >= 505
		}
	case family == "opus" && v >= 407: // 4.7, 4.8
		caps.AdaptiveThinking = true
		caps.EffortParam = true
		caps.EffortLevels = anthropicFullEfforts
		caps.ContextManagement = true
		caps.NoSampling = true
		caps.NoPrefill = true
		caps.SupportsMidConversationSystem = v >= 408
	case (family == "opus" || family == "sonnet") && v == 406:
		caps.AdaptiveThinking = true
		caps.EffortParam = true
		caps.EffortLevels = anthropic46Levels
		caps.ContextManagement = true
		caps.NoPrefill = true
	case family == "opus" && v == 405:
		caps.EffortParam = true
		caps.EffortLevels = anthropicBaseLevels
		caps.ContextManagement = true
	case v >= 400:
		caps.ContextManagement = true
	}
	caps.ToolSearch = v >= 406 || (v == 405 && (family == "opus" || family == "haiku"))
	switch {
	case v >= 406:
		caps.WebSearchToolType = AnthropicWebSearchDynamic
		caps.WebFetchToolType = AnthropicWebFetchDynamic
	case v >= 400:
		caps.WebSearchToolType = AnthropicWebSearchBasic
		caps.WebFetchToolType = AnthropicWebFetchBasic
	}
	return caps
}

// ClampEffort returns the closest accepted effort level not stronger than
// effort, or "" when the model has no effort levels. An unrecognised value
// returns "".
func (c AnthropicCapabilities) ClampEffort(effort string) string {
	effort = strings.ToLower(strings.TrimSpace(effort))
	if len(c.EffortLevels) == 0 {
		return ""
	}
	rank := func(e string) int {
		for i, l := range anthropicFullEfforts {
			if l == e {
				return i
			}
		}
		return -1
	}
	want := rank(effort)
	if want < 0 {
		return ""
	}
	best := ""
	for _, l := range c.EffortLevels {
		if rank(l) <= want {
			best = l
		}
	}
	if best == "" {
		best = c.EffortLevels[0]
	}
	return best
}

// AnthropicThinkingAlwaysOn reports whether a Claude model reasons on every
// request: either thinking cannot be disabled (Opus/Sonnet 5.5+, Fable, Mythos)
// or it defaults to adaptive thinking (Opus 5.x, Haiku 5.5). On these models the
// reasoning counts toward max_tokens, so budgets sized for thinking-off models
// can end a reply on max_tokens before any text.
func AnthropicThinkingAlwaysOn(apiModel string) bool {
	caps := AnthropicCapabilitiesFor(apiModel)
	if caps.ThinkingCannotBeDisabled {
		return true
	}
	family, major, minor, ok := ParseAnthropicModelID(apiModel)
	if !ok {
		return false
	}
	v := major*100 + minor
	return (family == "opus" && v >= 500) || (family == "haiku" && v >= 505)
}
