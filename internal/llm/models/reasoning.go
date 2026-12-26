package models

import (
	"regexp"
	"strings"
)

// Reasoning-effort value sets, ordered weakest to strongest. They mirror the
// per-model-family reasoning controls opencode models (see
// packages/opencode/src/provider/transform.ts in the opencode project) so that
// Pando never sends an effort value a model rejects — the root cause of issue #6.
//
// Where the models.dev catalog supplies a per-model value set (copied onto
// Model.ReasoningEfforts), that list is authoritative. These tables only back
// models the catalog misses or that advertise no effort-style control.
var (
	widelySupportedEfforts = []string{"low", "medium", "high"}

	openaiGPT51Efforts     = []string{"none", "low", "medium", "high"}
	openaiGPT52PlusEfforts = []string{"none", "low", "medium", "high", "xhigh"}
	openaiGPT5ProEfforts   = []string{"high"}
	openaiGPT5Pro2Plus     = []string{"medium", "high", "xhigh"}
	openaiGPT5ChatEfforts  = []string{"medium"}
	openaiGPT5CodexXHigh   = []string{"low", "medium", "high", "xhigh"}
	openaiGPT5Codex3Plus   = []string{"none", "low", "medium", "high", "xhigh"}

	// GPT-6 family (Sol, Luna, Terra, Astra, 6.x): every model page lists
	// low..max; "none" is accepted by some (Sol, Luna) but returns a 400 on
	// Astra and the 6.1/6.2 Sol releases, so it is left out.
	openaiGPT6Efforts = []string{"low", "medium", "high", "xhigh", "max"}

	anthropicAdaptiveEfforts = []string{"low", "medium", "high", "xhigh", "max"}
	anthropic46Efforts       = []string{"low", "medium", "high", "max"}
	anthropic45Efforts       = []string{"low", "medium", "high"}
)

var (
	gpt5VersionRE      = regexp.MustCompile(`(?:^|/)gpt-5[.-](\d+)(?:[.-]|$)`)
	gpt5ProRE          = regexp.MustCompile(`(?:^|/)gpt-5[.-]?pro(?:[.-]|$)`)
	gpt5VersionedProRE = regexp.MustCompile(`(?:^|/)gpt-5[.-]\d+[.-]pro(?:[.-]|$)`)
	gpt5FamilyRE       = regexp.MustCompile(`(?:^|/)gpt-5(?:[.-]|$)`)
	gpt6FamilyRE       = regexp.MustCompile(`(?:^|/)gpt-6(?:[.-]|$)`)
	anthropicOpus47RE  = regexp.MustCompile(`opus-(\d+)[.-](\d+)(?:[.@-]|$)|claude-(\d+)[.-](\d+)-opus(?:[.@-]|$)`)
	anthropicSonnet5RE = regexp.MustCompile(`sonnet-(\d+)(?:[.@-]|$)|claude-(\d+)-sonnet(?:[.@-]|$)`)
	anthropic46IDRE    = regexp.MustCompile(`(?:opus|sonnet)-4[.-]6|4[.-]6-(?:opus|sonnet)`)
)

// ReasoningEffortsFor returns the ordered reasoning-effort values a model
// accepts. A non-empty list on Model.ReasoningEfforts (from the models.dev
// catalog) is authoritative; otherwise a per-provider/family fallback table is
// consulted. It returns nil when the model's effort set is unknown.
func ReasoningEffortsFor(model Model) []string {
	id := reasoningEffortID(model)
	// xAI and Groq document per-model effort sets that differ from the
	// OpenAI-style defaults (and some models reject the parameter outright);
	// the provider docs win over the catalog for the models they cover.
	if efforts, known := gatewayReasoningEfforts(model.Provider, id); known {
		return cloneEfforts(efforts)
	}
	if len(model.ReasoningEfforts) > 0 {
		return model.ReasoningEfforts
	}
	switch model.Provider {
	case ProviderAnthropic:
		return cloneEfforts(anthropicReasoningEfforts(id))
	case ProviderOpenAI, ProviderCopilot, ProviderAzure, ProviderOpenAICompatible, ProviderOpenRouter:
		return cloneEfforts(openaiReasoningEfforts(id))
	case ProviderGemini, ProviderVertexAI:
		return cloneEfforts(geminiReasoningEfforts(id))
	default:
		return nil
	}
}

// DefaultReasoningEffort returns a reasoning-effort value that is always valid
// for the model: "medium" when acceptable, else "high" (the most common safe
// strong default), else the weakest value the model supports. It never returns a
// value absent from the model's allowed set; for a model with no known set it
// falls back to "medium" to preserve prior behaviour.
func DefaultReasoningEffort(model Model) string {
	efforts := ReasoningEffortsFor(model)
	if len(efforts) == 0 {
		return "medium"
	}
	if preferred := modelDefaultReasoningEffort(model); preferred != "" && effortContains(efforts, preferred) {
		return preferred
	}
	for _, preferred := range []string{"medium", "high"} {
		if effortContains(efforts, preferred) {
			return preferred
		}
	}
	return efforts[0]
}

// NormalizeReasoningEffort returns the canonical form of value when it is one of
// the model's accepted reasoning efforts, or "" otherwise. Passing an empty
// value also returns "" (callers distinguish "unset" from "invalid").
func NormalizeReasoningEffort(model Model, value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return ""
	}
	for _, effort := range ReasoningEffortsFor(model) {
		if strings.EqualFold(effort, value) {
			return strings.ToLower(effort)
		}
	}
	return ""
}

// modelDefaultReasoningEffort is the per-model default effort, consulted
// before the global "medium" preference. It returns "" when the model has no
// specific default. Changing an entry changes behaviour for every user of the
// model, so new entries need an eval run.
//
// Current entries keep pre-existing behaviour, not new tuning:
//   - Gemini 3.x: "high", the level Pando sent before effort was routed to
//     Gemini, and the API default for Gemini 3 Pro / 3 Flash.
func modelDefaultReasoningEffort(model Model) string {
	switch model.Provider {
	case ProviderXAI, ProviderGROQ:
		// The documented API default of each model, so selecting a model
		// without an explicit effort behaves as the provider intends.
		return gatewayDefaultReasoningEffort(model.Provider, reasoningEffortID(model))
	case ProviderGemini, ProviderVertexAI:
		if isGemini3OrLater(reasoningEffortID(model)) {
			return "high"
		}
	}
	return ""
}

func reasoningEffortID(model Model) string {
	if s := strings.TrimSpace(model.APIModel); s != "" {
		return strings.ToLower(s)
	}
	return strings.ToLower(string(model.ID))
}

func anthropicReasoningEfforts(id string) []string {
	if caps := AnthropicCapabilitiesFor(id); caps.Known && len(caps.EffortLevels) > 0 && caps.EffortParam {
		if caps.AdaptiveThinking && len(caps.EffortLevels) == len(anthropicAdaptiveEfforts) {
			return anthropicAdaptiveEfforts
		}
	}
	if anthropicOpus47OrLater(id) || anthropicSonnet5OrLater(id) || strings.Contains(id, "fable-5") {
		return anthropicAdaptiveEfforts
	}
	if anthropic46IDRE.MatchString(id) {
		return anthropic46Efforts
	}
	return anthropic45Efforts
}

func anthropicOpus47OrLater(id string) bool {
	m := anthropicOpus47RE.FindStringSubmatch(id)
	if m == nil {
		return false
	}
	major, minor := atoi(m[1], m[3]), atoi(m[2], m[4])
	return major > 4 || (major == 4 && minor >= 7)
}

func anthropicSonnet5OrLater(id string) bool {
	m := anthropicSonnet5RE.FindStringSubmatch(id)
	if m == nil {
		return false
	}
	return atoi(m[1], m[2]) >= 5
}

func openaiReasoningEfforts(id string) []string {
	if strings.Contains(id, "deep-research") {
		return []string{"medium"}
	}
	if gpt5Chat(id) {
		return openaiGPT5ChatEfforts
	}
	if gpt5ProRE.MatchString(id) {
		if gpt5VersionedProRE.MatchString(id) {
			return openaiGPT5Pro2Plus
		}
		return openaiGPT5ProEfforts
	}
	if efforts := gpt5CodexEfforts(id); efforts != nil {
		return efforts
	}
	if efforts := versionedGpt5Efforts(id); efforts != nil {
		return efforts
	}
	if gpt6FamilyRE.MatchString(id) {
		return openaiGPT6Efforts
	}
	return widelySupportedEfforts
}

// Gemini thinking levels per model (Gemini API thinking guide, 2026-12):
//
//	gemini-3-pro-preview          low, high
//	gemini-3.1-pro-preview        low, medium, high
//	gemini-3-flash-preview        minimal, low, medium, high
//	gemini-3.1-flash-lite / 3.5-flash-lite / 3.6-flash   minimal, low, medium, high
//	gemini-3.8-flash              low, medium, high
//
// Newer Gemini 3+ ids default to low/medium/high, which every listed model
// from 3.1 on accepts. Gemini 2.5 (thinking budget) maps low/medium/high onto
// budgets; 2.5 Flash-Lite and older models have no thinking control here.
var (
	gemini3ProEfforts     = []string{"low", "high"}
	gemini3FlashEfforts   = []string{"minimal", "low", "medium", "high"}
	gemini3DefaultEfforts = []string{"low", "medium", "high"}

	geminiVersionRE = regexp.MustCompile(`gemini-(\d+)(?:\.(\d+))?`)
)

// GeminiThinkingLevels returns the thinking levels a Gemini 3+ model accepts,
// weakest first, or nil for models that use a thinking budget or no thinking.
func GeminiThinkingLevels(apiModel string) []string {
	id := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(apiModel), "models/"))
	if !isGemini3OrLater(id) {
		return nil
	}
	major, minor := geminiVersion(id)
	switch {
	case major == 3 && minor == 0 && !strings.Contains(id, "flash"):
		return gemini3ProEfforts
	case major == 3 && minor == 8 && strings.Contains(id, "flash"):
		return gemini3DefaultEfforts
	case major == 3 && strings.Contains(id, "flash"):
		return gemini3FlashEfforts
	default:
		return gemini3DefaultEfforts
	}
}

func geminiReasoningEfforts(id string) []string {
	if levels := GeminiThinkingLevels(id); levels != nil {
		return levels
	}
	if GeminiUsesThinkingBudget(id) {
		return widelySupportedEfforts
	}
	return nil
}

// GeminiUsesThinkingBudget reports whether a Gemini model takes a numeric
// thinking budget (Gemini 2.5 Pro / Flash) rather than a thinking level.
func GeminiUsesThinkingBudget(apiModel string) bool {
	id := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(apiModel), "models/"))
	return strings.HasPrefix(id, "gemini-2.5") && !strings.Contains(id, "flash-lite")
}

func isGemini3OrLater(id string) bool {
	id = strings.TrimPrefix(id, "models/")
	if !strings.HasPrefix(id, "gemini-") {
		return false
	}
	major, _ := geminiVersion(id)
	return major >= 3
}

func geminiVersion(id string) (major, minor int) {
	m := geminiVersionRE.FindStringSubmatch(id)
	if m == nil {
		return 0, 0
	}
	return atoi(m[1], ""), atoi(m[2], "")
}

func versionedGpt5Efforts(id string) []string {
	m := gpt5VersionRE.FindStringSubmatch(id)
	if m == nil {
		return nil
	}
	if atoi(m[1], "") == 1 {
		return openaiGPT51Efforts
	}
	return openaiGPT52PlusEfforts
}

func gpt5CodexEfforts(id string) []string {
	if !gpt5FamilyRE.MatchString(id) || !strings.Contains(id, "codex") {
		return nil
	}
	version := 0
	if m := gpt5VersionRE.FindStringSubmatch(id); m != nil {
		version = atoi(m[1], "")
	}
	if version >= 3 {
		return openaiGPT5Codex3Plus
	}
	if strings.Contains(id, "codex-max") || version >= 2 {
		return openaiGPT5CodexXHigh
	}
	return widelySupportedEfforts
}

func gpt5Chat(id string) bool {
	return gpt5FamilyRE.MatchString(id) && strings.Contains(id, "-chat")
}

func cloneEfforts(in []string) []string {
	if in == nil {
		return nil
	}
	return append([]string(nil), in...)
}

func effortContains(efforts []string, value string) bool {
	for _, e := range efforts {
		if strings.EqualFold(e, value) {
			return true
		}
	}
	return false
}

// atoi parses a decimal string, returning the second choice when the first is
// empty. It returns 0 for non-numeric input.
func atoi(primary, fallback string) int {
	s := primary
	if s == "" {
		s = fallback
	}
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// xAI reasoning_effort per model (docs.x.ai reasoning guide, 2026-12):
//
//	grok-3-mini, grok-3-mini-fast   low, high
//	grok-4.3                        none, low (default), medium
//	grok-4.5                        low, medium, high (default)
//	grok-4.6, grok-4.7 and later    low, medium, high (default), xhigh
//	grok-4.20-multi-agent           low, medium, high, xhigh (agent count)
//
// grok-3, grok-4 (0709), grok-4-fast, grok-4.1-fast and grok-code-fast reason
// (or not) on their own and answer 400 when reasoning_effort is sent.
//
// Groq reasoning_effort per model (console.groq.com/docs/reasoning):
//
//	openai/gpt-oss-*   low, medium, high
//	qwen/qwen3-32b     none, default
//	qwen 3.x (newer)   none, default, low, medium, high
//
// Other Groq reasoning models (DeepSeek R1 distills, QwQ) take
// reasoning_format only, never reasoning_effort.
var (
	xaiGrok3MiniEfforts  = []string{"low", "high"}
	xaiGrok43Efforts     = []string{"none", "low", "medium"}
	xaiGrok45Efforts     = []string{"low", "medium", "high"}
	xaiGrok46PlusEfforts = []string{"low", "medium", "high", "xhigh"}

	groqGPTOSSEfforts   = []string{"low", "medium", "high"}
	groqQwen3Efforts    = []string{"none", "default"}
	groqQwen3xEfforts   = []string{"none", "default", "low", "medium", "high"}
	grokVersionRE       = regexp.MustCompile(`grok-(\d+)(?:\.(\d+))?`)
	groqQwenVersionedRE = regexp.MustCompile(`qwen3\.\d+`)
)

// gatewayReasoningEfforts returns the documented effort set for xAI and Groq
// models. known is false when the table has no opinion about the model (the
// caller then uses the catalog). known with a nil list means the model does
// not accept reasoning_effort at all.
func gatewayReasoningEfforts(provider ModelProvider, id string) (efforts []string, known bool) {
	switch provider {
	case ProviderXAI:
		return xaiReasoningEfforts(id)
	case ProviderGROQ:
		return groqReasoningEfforts(id)
	}
	return nil, false
}

func xaiReasoningEfforts(id string) ([]string, bool) {
	if !strings.Contains(id, "grok") {
		return nil, false
	}
	if strings.Contains(id, "grok-3-mini") {
		return xaiGrok3MiniEfforts, true
	}
	if strings.Contains(id, "multi-agent") {
		return xaiGrok46PlusEfforts, true
	}
	m := grokVersionRE.FindStringSubmatch(id)
	if m == nil {
		// grok-code-fast and other unversioned ids: no effort control.
		return nil, true
	}
	major, minor := atoi(m[1], ""), atoi(m[2], "")
	switch {
	case major < 4:
		return nil, true
	case major == 4 && minor == 3:
		return xaiGrok43Efforts, true
	case major == 4 && minor == 5:
		return xaiGrok45Efforts, true
	case major == 4 && minor >= 6 && minor < 20, major > 4:
		return xaiGrok46PlusEfforts, true
	}
	// grok-4, grok-4-0709, grok-4-fast, grok-4.1-fast, grok-4.20 (non
	// multi-agent): reasoning without an effort parameter.
	return nil, true
}

func groqReasoningEfforts(id string) ([]string, bool) {
	switch {
	case strings.Contains(id, "gpt-oss"):
		return groqGPTOSSEfforts, true
	case strings.Contains(id, "qwen3-32b"):
		return groqQwen3Efforts, true
	case groqQwenVersionedRE.MatchString(id):
		return groqQwen3xEfforts, true
	case strings.Contains(id, "deepseek-r1"), strings.Contains(id, "qwq"):
		return nil, true
	}
	return nil, false
}

func gatewayDefaultReasoningEffort(provider ModelProvider, id string) string {
	switch provider {
	case ProviderXAI:
		efforts, _ := xaiReasoningEfforts(id)
		switch {
		case len(efforts) == 0:
			return ""
		case strings.Contains(id, "grok-3-mini"), effortContains(efforts, "none"):
			return "low" // grok-3-mini and grok-4.3 API default
		case effortContains(efforts, "high") && len(efforts) > 2:
			return "high" // grok-4.5 and later
		}
	case ProviderGROQ:
		efforts, _ := groqReasoningEfforts(id)
		if effortContains(efforts, "default") {
			return "default"
		}
	}
	return ""
}

// ReasoningEffortParamSupported reports whether an OpenAI-style request for
// this model may carry reasoning_effort. Sending it to a model that does not
// take it is a 400 on several providers (xAI grok-4 family, Groq models other
// than gpt-oss / qwen3), so the parameter is only sent when the model is
// known to accept it.
func ReasoningEffortParamSupported(model Model) bool {
	id := reasoningEffortID(model)
	if efforts, known := gatewayReasoningEfforts(model.Provider, id); known {
		return len(efforts) > 0
	}
	switch model.Provider {
	case ProviderXAI, ProviderGROQ:
		// Unknown gateway model: only the catalog can vouch for it.
		return model.SupportsReasoningEffort && len(model.ReasoningEfforts) > 0
	}
	if !model.CanReason {
		return false
	}
	if model.SupportsReasoningEffort {
		return true
	}
	return len(ReasoningEffortsFor(model)) > 0
}
