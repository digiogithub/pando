package config

import "strings"

// Web search engine identifiers used by the unified web_search tool. They map
// onto the existing internalTools keys (braveSearchEnabled/braveApiKey, ...),
// which keep their names so no user config migration is needed.
const (
	WebSearchEngineBrave      = "brave"
	WebSearchEngineExa        = "exa"
	WebSearchEnginePerplexity = "perplexity"
)

// WebSearchEngines returns the web search engines that are enabled and have an
// API key, in the default link-search priority order: brave, exa, perplexity.
func (it InternalToolsConfig) WebSearchEngines() []string {
	var out []string
	if it.BraveSearchEnabled && strings.TrimSpace(it.BraveAPIKey) != "" {
		out = append(out, WebSearchEngineBrave)
	}
	if it.ExaSearchEnabled && strings.TrimSpace(it.ExaAPIKey) != "" {
		out = append(out, WebSearchEngineExa)
	}
	if it.PerplexitySearchEnabled && strings.TrimSpace(it.PerplexityAPIKey) != "" {
		out = append(out, WebSearchEnginePerplexity)
	}
	return out
}

// WebSearchAPIKey returns the API key configured for engine, or "".
func (it InternalToolsConfig) WebSearchAPIKey(engine string) string {
	switch engine {
	case WebSearchEngineBrave:
		return strings.TrimSpace(it.BraveAPIKey)
	case WebSearchEngineExa:
		return strings.TrimSpace(it.ExaAPIKey)
	case WebSearchEnginePerplexity:
		return strings.TrimSpace(it.PerplexityAPIKey)
	}
	return ""
}
