package models

import "strings"

const (
	ProviderOpenAI           ModelProvider = "openai"
	ProviderOpenAICompatible ModelProvider = "openai-compatible"

	// Model IDs match the dynamic format: "openai.{api-id}"
	GPT41        ModelID = "openai.gpt-4.1"
	GPT41Mini    ModelID = "openai.gpt-4.1-mini"
	GPT41Nano    ModelID = "openai.gpt-4.1-nano"
	GPT45Preview ModelID = "openai.gpt-4.5-preview"
	GPT4o        ModelID = "openai.gpt-4o"
	GPT4oMini    ModelID = "openai.gpt-4o-mini"
	O1           ModelID = "openai.o1"
	O1Pro        ModelID = "openai.o1-pro"
	O1Mini       ModelID = "openai.o1-mini"
	O3           ModelID = "openai.o3"
	O3Mini       ModelID = "openai.o3-mini"
	O4Mini       ModelID = "openai.o4-mini"
)

// normalizeOpenAIModelID lower-cases an API model id and strips the optional
// "openai." / "openai/" namespace prefixes so predicates can match family names.
func normalizeOpenAIModelID(apiModel string) string {
	id := strings.ToLower(strings.TrimSpace(apiModel))
	id = strings.TrimPrefix(id, "openai.")
	id = strings.TrimPrefix(id, "openai/")
	return id
}

// isOpenAIOSeries reports whether id is an o-series reasoning model (o1, o3,
// o4-mini, ...). o1-mini and o1-preview predate the Responses API features
// Pando relies on and are excluded.
func isOpenAIOSeries(id string) bool {
	if len(id) < 2 || id[0] != 'o' || id[1] < '1' || id[1] > '9' {
		return false
	}
	return !strings.HasPrefix(id, "o1-mini") && !strings.HasPrefix(id, "o1-preview")
}

// OpenAIModelUsesResponsesAPI reports whether a native OpenAI model should be
// served through the Responses API by default: gpt-5*, gpt-6*, the o-series
// and codex models. Everything else keeps using Chat Completions.
func OpenAIModelUsesResponsesAPI(apiModel string) bool {
	id := normalizeOpenAIModelID(apiModel)
	switch {
	case strings.HasPrefix(id, "gpt-5"), strings.HasPrefix(id, "gpt-6"):
		return true
	case strings.Contains(id, "codex"):
		return true
	}
	return isOpenAIOSeries(id)
}

// OpenAIModelSupportsVerbosity reports whether the model accepts the
// `text.verbosity` request control (gpt-5 / gpt-6 families, excluding codex
// models, which only run at their fixed verbosity).
func OpenAIModelSupportsVerbosity(apiModel string) bool {
	id := normalizeOpenAIModelID(apiModel)
	if strings.Contains(id, "codex") || strings.Contains(id, "chat") {
		return false
	}
	return strings.HasPrefix(id, "gpt-5") || strings.HasPrefix(id, "gpt-6")
}
