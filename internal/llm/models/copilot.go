package models

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const (
	ProviderCopilot ModelProvider = "copilot"

	// Model IDs match the dynamic format: "copilot.{api-id}"
	CopilotGTP35Turbo      ModelID = "copilot.gpt-3.5-turbo"
	CopilotGPT4o           ModelID = "copilot.gpt-4o"
	CopilotGPT4oMini       ModelID = "copilot.gpt-4o-mini"
	CopilotGPT41           ModelID = "copilot.gpt-4.1"
	CopilotClaude35        ModelID = "copilot.claude-3.5-sonnet"
	CopilotClaude37        ModelID = "copilot.claude-3.7-sonnet"
	CopilotClaude4         ModelID = "copilot.claude-sonnet-4"
	CopilotO1              ModelID = "copilot.o1"
	CopilotO3Mini          ModelID = "copilot.o3-mini"
	CopilotO4Mini          ModelID = "copilot.o4-mini"
	CopilotGemini20        ModelID = "copilot.gemini-2.0-flash"
	CopilotGemini25        ModelID = "copilot.gemini-2.5-pro"
	CopilotGPT4            ModelID = "copilot.gpt-4"
	CopilotClaude37Thought ModelID = "copilot.claude-3.7-sonnet-thought"
	CopilotGPT54           ModelID = "copilot.gpt-5.4"
	CopilotClaudeOpus4     ModelID = "copilot.claude-opus-4"
	CopilotGemini25Flash   ModelID = "copilot.gemini-2.5-flash"
)

// IsCopilotAnthropicModel returns true if the given API model name is an Anthropic model
// served through the GitHub Copilot API (detected by name containing "claude").
func IsCopilotAnthropicModel(apiModel string) bool {
	return strings.Contains(strings.ToLower(apiModel), "claude")
}

// CopilotAutoModelID is the API id of Copilot's Auto model. It is not a model
// that can be called: the provider asks Copilot's router (POST /auto) which
// pool model serves the session and sends the request to that one.
const CopilotAutoModelID = "auto"

// IsCopilotAutoModel reports whether m is Copilot's Auto router model.
func IsCopilotAutoModel(m Model) bool {
	return m.Provider == ProviderCopilot && m.APIModel == CopilotAutoModelID
}

// Endpoint identifiers as reported by the Copilot /models API in
// "supported_endpoints".
const (
	CopilotEndpointChatCompletions = "/chat/completions"
	CopilotEndpointResponses       = "/responses"
	CopilotEndpointMessages        = "/v1/messages"
)

// CopilotModelUsesResponsesAPI reports whether a model must be driven through the
// OpenAI Responses API (/responses) instead of Chat Completions.
//
// The Copilot /models API advertises the routes each model accepts, and that
// metadata is authoritative: models such as "mai-code-1-flash-picker" or
// "gpt-5.6-luna" only accept /responses while carrying names that no
// gpt-version heuristic can classify. This mirrors how the official VS Code
// extension routes requests (see chatEndpoint.ts, useResponsesApi).
//
// When a model advertises both routes /responses wins, matching the opencode
// reference (messages > responses > chat): "mai-code-2" lists both yet answers
// 400 "no model endpoints available given user constraints" on
// /chat/completions. The only exception is the gpt-5-mini family, which has
// always been served over Chat Completions.
// Models with no advertised endpoints (static catalogue entries, older API
// responses) fall back to the name heuristic entirely.
func CopilotModelUsesResponsesAPI(m Model) bool {
	if len(m.SupportedEndpoints) == 0 {
		return IsCopilotResponsesAPIModel(m.APIModel)
	}
	if !slices.Contains(m.SupportedEndpoints, CopilotEndpointResponses) {
		return false
	}
	if !slices.Contains(m.SupportedEndpoints, CopilotEndpointChatCompletions) {
		return true
	}
	return !isCopilotGPT5Mini(m.APIModel)
}

func isCopilotGPT5Mini(apiModel string) bool {
	return strings.HasPrefix(strings.ToLower(apiModel), "gpt-5-mini")
}

// responsesAPIModelRE matches models like "gpt-5", "gpt-5.4"; compiled once at package level.
var responsesAPIModelRE = regexp.MustCompile(`(?i)^gpt-(\d+)`)

// IsCopilotResponsesAPIModel reports whether a model requires the Responses API
// based on its name alone. It is the fallback used by CopilotModelUsesResponsesAPI
// when the provider does not advertise the model's supported endpoints; prefer
// that function whenever a full Model is available.
// GPT-5+ models (except gpt-5-mini variants), Grok and MAI Code require the
// Responses API.
func IsCopilotResponsesAPIModel(apiModel string) bool {
	lower := strings.ToLower(apiModel)
	if strings.HasPrefix(lower, "grok-") || strings.HasPrefix(lower, "mai-code-") {
		return true
	}
	m := responsesAPIModelRE.FindStringSubmatch(apiModel)
	if m == nil {
		return false
	}
	major := 0
	fmt.Sscanf(m[1], "%d", &major)
	return major >= 5 && !isCopilotGPT5Mini(apiModel)
}

// CopilotModelUsesMessagesAPI reports whether a Copilot model can be driven
// through Copilot's Anthropic-compatible Messages endpoint (/v1/messages): a
// Claude model whose advertised supported_endpoints include it. The provider
// only uses it when the route is enabled (it is opt-in, see
// provider.WithCopilotMessagesEndpoint); models without endpoint metadata
// never qualify.
func CopilotModelUsesMessagesAPI(m Model) bool {
	return IsCopilotAnthropicModel(m.APIModel) && slices.Contains(m.SupportedEndpoints, CopilotEndpointMessages)
}
