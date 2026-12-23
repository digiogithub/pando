package prompt

import "strings"

// ModelFamily represents a classification of models within a provider
// that share similar capabilities and warrant different prompting strategies.
type ModelFamily string

const (
	// Anthropic families
	FamilyClaude5 ModelFamily = "claude-5" // Claude 5 generation (Opus/Sonnet/Haiku/Fable 5.x)
	FamilyClaude4 ModelFamily = "claude-4" // Claude 4.x — reasoning capable, extended thinking
	FamilyClaude3 ModelFamily = "claude-3" // Claude 3.x — older, standard chat

	// OpenAI families
	FamilyGPT6    ModelFamily = "gpt-6"    // GPT-6.x and "latest" aliases — current flagship
	FamilyGPT5    ModelFamily = "gpt-5"    // GPT-5.x — previous flagship
	FamilyGPT     ModelFamily = "gpt"      // GPT-4o, GPT-4.1, etc. — standard chat
	FamilyOSeries ModelFamily = "o-series" // o1, o3, o4 — reasoning-first models

	// Gemini families
	FamilyGemini3 ModelFamily = "gemini-3" // Gemini 3.x — latest
	FamilyGemini  ModelFamily = "gemini"   // Gemini 2.x and older

	// Fallback
	FamilyDefault ModelFamily = "" // Use provider-level template
)

// Vendor names used for template lookup (providers/{vendor}/...).
const (
	vendorAnthropic = "anthropic"
	vendorOpenAI    = "openai"
	vendorGemini    = "gemini"
)

// familyRule maps a model id to a family. A rule matches when the normalised
// model id has one of the prefixes or contains one of the substrings.
type familyRule struct {
	prefixes   []string
	substrings []string
	family     ModelFamily
}

func (r familyRule) matches(model string) bool {
	for _, p := range r.prefixes {
		if strings.HasPrefix(model, p) {
			return true
		}
	}
	for _, s := range r.substrings {
		if strings.Contains(model, s) {
			return true
		}
	}
	return false
}

func classifyByRules(rules []familyRule, model string) ModelFamily {
	for _, r := range rules {
		if r.matches(model) {
			return r.family
		}
	}
	return FamilyDefault
}

// Rules are ordered: the first match wins. Model ids are normalised first
// (lowercase, dots turned into dashes) so "claude-opus-4.5" and
// "claude-opus-4-5" are the same.
var anthropicFamilyRules = []familyRule{
	{substrings: []string{"claude-opus-5", "claude-sonnet-5", "claude-haiku-5", "claude-fable", "claude-mythos", "claude-5"}, family: FamilyClaude5},
	{substrings: []string{"claude-opus-4", "claude-sonnet-4", "claude-haiku-4", "claude-4", "claude-3-7", "claude-sonnet-3-7"}, family: FamilyClaude4},
	// Only known legacy generations map to the Claude 3 template.
	{substrings: []string{"claude-3", "claude-2", "claude-instant", "claude-opus-3", "claude-sonnet-3", "claude-haiku-3"}, family: FamilyClaude3},
	// Unknown future ids belong to the newest generation, not the oldest.
	{substrings: []string{"claude"}, family: FamilyClaude5},
}

var openAIFamilyRules = []familyRule{
	// o-series is matched by isOSeriesModel before this table.
	{prefixes: []string{"gpt-6", "gpt-latest", "chatgpt-latest"}, family: FamilyGPT6},
	{prefixes: []string{"gpt-5"}, family: FamilyGPT5},
	{prefixes: []string{"gpt-4", "gpt-3", "gpt-oss", "chatgpt-4"}, family: FamilyGPT},
	// Unknown future ids belong to the newest generation.
	{prefixes: []string{"gpt-", "chatgpt-"}, family: FamilyGPT6},
}

var geminiFamilyRules = []familyRule{
	{substrings: []string{"gemini-3"}, family: FamilyGemini3},
	{substrings: []string{"gemini-1", "gemini-2", "gemini-pro", "gemini-flash"}, family: FamilyGemini},
	// Unknown future ids belong to the newest generation.
	{substrings: []string{"gemini"}, family: FamilyGemini3},
}

func normalizeModelID(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	return strings.ReplaceAll(m, ".", "-")
}

// templateVendor returns the vendor whose templates describe the underlying
// model: anthropic, openai or gemini. It is empty when the model is unknown.
// Hosting providers (bedrock, vertexai, azure) and aggregators (copilot) are
// resolved to the vendor of the model they serve.
func templateVendor(provider, model string) string {
	p := strings.ToLower(strings.TrimSpace(provider))
	m := normalizeModelID(model)
	switch p {
	case "anthropic", "bedrock":
		return vendorAnthropic
	case "openai", "azure":
		return vendorOpenAI
	case "gemini":
		return vendorGemini
	case "vertexai":
		if strings.Contains(m, "gemini") {
			return vendorGemini
		}
		return vendorAnthropic
	case "copilot":
		switch {
		case strings.Contains(m, "claude"):
			return vendorAnthropic
		case strings.Contains(m, "gemini"):
			return vendorGemini
		case isOpenAIModelID(m):
			return vendorOpenAI
		}
	default:
		// OpenRouter, xAI, Groq, Ollama, llama.cpp and OpenAI-compatible
		// endpoints serve models of any vendor: classify by the model id.
		switch {
		case strings.Contains(m, "claude"):
			return vendorAnthropic
		case strings.Contains(m, "gemini"):
			return vendorGemini
		case isOpenAIModelID(modelBaseName(m)):
			return vendorOpenAI
		}
	}
	return ""
}

// modelBaseName strips an aggregator namespace ("openai/gpt-6" -> "gpt-6").
func modelBaseName(m string) string {
	if i := strings.LastIndex(m, "/"); i >= 0 {
		return m[i+1:]
	}
	return m
}

// isOpenAIModelID reports whether a normalised model id names a hosted OpenAI
// model (GPT, ChatGPT or o-series). Open-weight gpt-oss is excluded.
func isOpenAIModelID(m string) bool {
	if strings.HasPrefix(m, "gpt-oss") {
		return false
	}
	return isOSeriesModel(m) || strings.HasPrefix(m, "gpt-") || strings.HasPrefix(m, "chatgpt-")
}

// ClassifyModelFamily determines the model family from the provider and model
// API name. This drives template selection: the builder will look for
// providers/{provider}/{family}.md.tpl (then the same family under the
// underlying vendor) before falling back to providers/{provider}.md.tpl.
func ClassifyModelFamily(provider, model string) ModelFamily {
	m := normalizeModelID(model)
	switch templateVendor(provider, m) {
	case vendorAnthropic:
		return classifyByRules(anthropicFamilyRules, m)
	case vendorOpenAI:
		m = modelBaseName(m)
		if isOSeriesModel(m) {
			return FamilyOSeries
		}
		return classifyByRules(openAIFamilyRules, m)
	case vendorGemini:
		return classifyByRules(geminiFamilyRules, m)
	}
	return FamilyDefault
}

// isOSeriesModel detects OpenAI o-series reasoning models (o1, o3, o4, etc.)
func isOSeriesModel(model string) bool {
	// Match: "o1", "o1-mini", "o1-pro", "o3", "o3-mini", "o4-mini"
	if len(model) < 2 {
		return false
	}
	if model[0] != 'o' {
		return false
	}
	if model[1] >= '0' && model[1] <= '9' {
		// Ensure it's not something like "openai..." by checking the next char
		if len(model) == 2 {
			return true
		}
		return model[2] == '-' || model[2] == '.'
	}
	return false
}
