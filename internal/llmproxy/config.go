package llmproxy

// ProxyConfig holds configuration for the LLM proxy server.
type ProxyConfig struct {
	Host   string
	Port   int
	APIKey string // optional, for Bearer auth
	Debug  bool
	// NoPassthrough disables forwarding /v1/messages unchanged to providers
	// that serve the Anthropic Messages API natively; every request is then
	// translated through Pando's provider layer.
	NoPassthrough bool
	// TierModels maps Claude tier names ("opus", "sonnet", "haiku") to model
	// ids. A requested id that resolves to nothing and names a tier (e.g. a
	// built-in "claude-haiku-4-5" background request) is served by the mapped
	// model instead of failing.
	TierModels map[string]string
}
