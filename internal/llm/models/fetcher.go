package models

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/digiogithub/pando/internal/auth"
)

const defaultCopilotModelsURL = "https://api.githubcopilot.com/models"

var (
	geminiModelsURL     = "https://generativelanguage.googleapis.com/v1beta/models"
	openRouterModelsURL = "https://openrouter.ai/api/v1/models"
	groqModelsURL       = "https://api.groq.com/openai/v1/models"
	copilotModelsURL    = defaultCopilotModelsURL
)

// FetchedModel represents a model returned by a provider's API
type FetchedModel struct {
	ID              string `json:"id"`
	Name            string `json:"name,omitempty"`
	Description     string `json:"description,omitempty"`
	Created         int64  `json:"created,omitempty"`
	ContextWindow   int64  `json:"context_window,omitempty"`
	MaxOutputTokens int64  `json:"max_output_tokens,omitempty"`
	// SupportedEndpoints lists the API routes the provider accepts for this
	// model (e.g. "/responses", "/chat/completions"). Empty when the provider's
	// listing API does not report it, in which case callers fall back to
	// name-based heuristics.
	SupportedEndpoints      []string `json:"supported_endpoints,omitempty"`
	CanReason               bool     `json:"can_reason,omitempty"`
	SupportsReasoningEffort bool     `json:"supports_reasoning_effort,omitempty"`
	SupportsAttachments     bool     `json:"supports_attachments,omitempty"`
	// ToolsUnsupported is true when the provider reports the model cannot do
	// native tool calling (see Model.ToolsUnsupported).
	ToolsUnsupported bool `json:"tools_unsupported,omitempty"`
	// ReasoningEfforts lists the effort values the provider reports for the
	// model, weakest first (Anthropic Models API "capabilities.effort").
	ReasoningEfforts []string `json:"reasoning_efforts,omitempty"`
	// SupportsTools reports whether the model accepts tool definitions, when
	// the listing says so (OpenRouter supported_parameters "tools"). nil means
	// the listing does not report it.
	SupportsTools *bool `json:"supports_tools,omitempty"`
}

// ProviderSupportsModelListing reports whether a provider exposes a model-listing
// API that FetchModelsFromProvider can query. Providers that return false (e.g.
// Azure, Vertex AI) rely on a curated static catalog instead, and must
// register per-account model copies separately to support multiple accounts.
func ProviderSupportsModelListing(provider ModelProvider) bool {
	switch provider {
	case ProviderCopilot, ProviderOpenAI, ProviderOllama, ProviderAnthropic,
		ProviderGemini, ProviderGROQ, ProviderOpenRouter, ProviderXAI,
		ProviderLlamaCpp, ProviderOpenAICompatible, ProviderBedrock:
		return true
	default:
		return false
	}
}

// ProviderListsModelsWithoutAPIKey reports whether an account of this type can
// list its models without an API key: local servers (Ollama, llama.cpp) and
// OpenAI-compatible endpoints, which are very often unauthenticated gateways
// on a private network. A key, when configured, is still sent. Bedrock
// authenticates with the AWS credential chain (an optional Bedrock API key
// goes in the key field).
func ProviderListsModelsWithoutAPIKey(provider ModelProvider) bool {
	switch provider {
	case ProviderOllama, ProviderLlamaCpp, ProviderOpenAICompatible, ProviderBedrock:
		return true
	default:
		return false
	}
}

// FetchModelsFromProvider queries a provider's API for available models
func FetchModelsFromProvider(ctx context.Context, provider ModelProvider, apiKey string, bearerToken string, baseURL string) ([]FetchedModel, error) {
	switch provider {
	case ProviderCopilot:
		return fetchCopilotModels(ctx, bearerToken)
	case ProviderOpenAI:
		return fetchOpenAIModels(ctx, apiKey)
	case ProviderOllama:
		return fetchOllamaModels(ctx, apiKey, baseURL)
	case ProviderAnthropic:
		return fetchAnthropicModels(ctx, apiKey)
	case ProviderGemini:
		return fetchGeminiModels(ctx, apiKey)
	case ProviderGROQ:
		return fetchGroqModels(ctx, apiKey)
	case ProviderOpenRouter:
		return fetchOpenRouterModels(ctx, apiKey)
	case ProviderXAI:
		return fetchXAIModels(ctx, apiKey)
	case ProviderLlamaCpp:
		return fetchLlamaCppModels(ctx, apiKey, baseURL)
	case ProviderOpenAICompatible:
		return fetchOpenAICompatibleModels(ctx, apiKey, baseURL)
	case ProviderBedrock:
		return FetchBedrockModels(ctx, apiKey)
	default:
		return nil, fmt.Errorf("provider %s does not support model listing", provider)
	}
}

// anthropicModelsURL is a variable so tests can point it at an httptest server.
var anthropicModelsURL = "https://api.anthropic.com/v1/models"

// anthropicModelsPageLimit is the page size requested from the Models API
// (the API maximum is 1000; the default page is much smaller, so without it
// older models fall off the list).
const anthropicModelsPageLimit = 1000

// anthropicMaxModelPages bounds pagination so a misbehaving server can never
// keep the refresh looping.
const anthropicMaxModelPages = 20

// anthropicEffortOrder is the canonical effort order, weakest first.
var anthropicEffortOrder = []string{"low", "medium", "high", "xhigh", "max"}

// anthropicModelEntry is one model object of the Anthropic Models API. Since
// March 2026 it carries max_input_tokens (the context window), max_tokens (the
// output cap) and a capability tree with a "supported" flag at each leaf.
type anthropicModelEntry struct {
	ID             string                     `json:"id"`
	DisplayName    string                     `json:"display_name"`
	MaxInputTokens int64                      `json:"max_input_tokens"`
	MaxTokens      int64                      `json:"max_tokens"`
	Capabilities   map[string]json.RawMessage `json:"capabilities"`
}

type anthropicModelsPage struct {
	Data    []anthropicModelEntry `json:"data"`
	HasMore bool                  `json:"has_more"`
	LastID  string                `json:"last_id"`
}

func fetchAnthropicModels(ctx context.Context, apiKey string) ([]FetchedModel, error) {
	if apiKey == "" {
		return nil, fmt.Errorf("API key required for Anthropic")
	}

	var result []FetchedModel
	afterID := ""
	for page := 0; page < anthropicMaxModelPages; page++ {
		pageURL, err := url.Parse(anthropicModelsURL)
		if err != nil {
			return nil, fmt.Errorf("parse models URL: %w", err)
		}
		q := pageURL.Query()
		q.Set("limit", fmt.Sprint(anthropicModelsPageLimit))
		if afterID != "" {
			q.Set("after_id", afterID)
		}
		pageURL.RawQuery = q.Encode()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL.String(), nil)
		if err != nil {
			return nil, fmt.Errorf("create request: %w", err)
		}
		req.Header.Set("anthropic-version", "2023-06-01")
		req.Header.Set("x-api-key", apiKey)

		var parsed anthropicModelsPage
		pageModels, err := doModelRequest(req, func(body []byte) ([]FetchedModel, error) {
			if err := json.Unmarshal(body, &parsed); err != nil {
				return nil, fmt.Errorf("parse response: %w", err)
			}
			out := make([]FetchedModel, 0, len(parsed.Data))
			for _, m := range parsed.Data {
				out = append(out, anthropicFetchedModel(m))
			}
			return out, nil
		})
		if err != nil {
			return nil, err
		}
		result = append(result, pageModels...)

		next := parsed.LastID
		if next == "" && len(parsed.Data) > 0 {
			next = parsed.Data[len(parsed.Data)-1].ID
		}
		if !parsed.HasMore || next == "" || next == afterID {
			break
		}
		afterID = next
	}
	return result, nil
}

// anthropicFetchedModel converts one Models API entry, reading the limits and
// the capability tree. Missing fields stay zero/false so the registry can fall
// back to models.dev and the family defaults.
func anthropicFetchedModel(m anthropicModelEntry) FetchedModel {
	name := m.DisplayName
	if name == "" {
		name = m.ID
	}
	fm := FetchedModel{
		ID:              m.ID,
		Name:            name,
		ContextWindow:   m.MaxInputTokens,
		MaxOutputTokens: m.MaxTokens,
	}
	if len(m.Capabilities) == 0 {
		return fm
	}
	fm.SupportsAttachments = anthropicCapSupported(m.Capabilities["image_input"])
	fm.CanReason = anthropicCapSupported(m.Capabilities["thinking"])

	if raw, ok := m.Capabilities["effort"]; ok {
		var effort map[string]json.RawMessage
		if err := json.Unmarshal(raw, &effort); err == nil && anthropicCapSupported(raw) {
			for _, level := range anthropicEffortOrder {
				if anthropicCapSupported(effort[level]) {
					fm.ReasoningEfforts = append(fm.ReasoningEfforts, level)
				}
			}
			fm.SupportsReasoningEffort = len(fm.ReasoningEfforts) > 0
			if fm.SupportsReasoningEffort {
				// Effort without a thinking capability still means the model
				// reasons (effort controls thinking depth).
				fm.CanReason = true
			}
		}
	}
	return fm
}

// anthropicCapSupported reads {"supported": bool} from a capability node.
func anthropicCapSupported(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var node struct {
		Supported bool `json:"supported"`
	}
	if err := json.Unmarshal(raw, &node); err != nil {
		return false
	}
	return node.Supported
}

func fetchXAIModels(ctx context.Context, apiKey string) ([]FetchedModel, error) {
	if apiKey == "" {
		return nil, fmt.Errorf("API key required for xAI")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.x.ai/v1/models", nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)

	return doModelRequest(req, func(body []byte) ([]FetchedModel, error) {
		var response struct {
			Data []struct {
				ID      string `json:"id"`
				Created int64  `json:"created"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &response); err != nil {
			return nil, fmt.Errorf("parse response: %w", err)
		}
		result := make([]FetchedModel, 0, len(response.Data))
		for _, m := range response.Data {
			result = append(result, withGatewayReasoning(ProviderXAI, FetchedModel{
				ID:      m.ID,
				Name:    m.ID,
				Created: m.Created,
			}))
		}
		return result, nil
	})
}

func fetchOllamaModels(ctx context.Context, apiKey string, baseURL string) ([]FetchedModel, error) {
	// Try OpenAI-compat endpoint first (/v1/models)
	modelsURL, err := url.JoinPath(ResolveOllamaBaseURL(baseURL), "models")
	if err != nil {
		return nil, fmt.Errorf("build Ollama models URL: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	if strings.TrimSpace(apiKey) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(apiKey))
	}

	result, err := doModelRequest(req, func(body []byte) ([]FetchedModel, error) {
		var response struct {
			Data []struct {
				ID      string `json:"id"`
				Created int64  `json:"created"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &response); err != nil {
			return nil, fmt.Errorf("parse response: %w", err)
		}

		fetched := make([]FetchedModel, 0, len(response.Data))
		for _, m := range response.Data {
			fetched = append(fetched, FetchedModel{
				ID:      m.ID,
				Name:    m.ID,
				Created: m.Created,
			})
		}

		return fetched, nil
	})

	if err != nil || len(result) == 0 {
		// Fallback to native Ollama API (/api/tags)
		result, err = fetchOllamaModelsNative(ctx, apiKey, baseURL)
		if err != nil {
			return nil, err
		}
	}

	// The listing carries no context or capabilities: read them from
	// /api/show and /api/ps (see ollama_show.go).
	return enrichOllamaModels(ctx, apiKey, baseURL, result), nil
}

func fetchOllamaModelsNative(ctx context.Context, apiKey string, baseURL string) ([]FetchedModel, error) {
	tagsURL, err := url.JoinPath(ResolveOllamaRawBaseURL(baseURL), "api", "tags")
	if err != nil {
		return nil, fmt.Errorf("build Ollama tags URL: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tagsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	if strings.TrimSpace(apiKey) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(apiKey))
	}

	return doModelRequest(req, func(body []byte) ([]FetchedModel, error) {
		var response struct {
			Models []struct {
				Name  string `json:"name"`
				Model string `json:"model"`
			} `json:"models"`
		}
		if err := json.Unmarshal(body, &response); err != nil {
			return nil, fmt.Errorf("parse native response: %w", err)
		}

		result := make([]FetchedModel, 0, len(response.Models))
		for _, m := range response.Models {
			id := m.Model
			if id == "" {
				id = m.Name
			}
			result = append(result, FetchedModel{
				ID:   id,
				Name: m.Name,
			})
		}

		return result, nil
	})
}

func fetchCopilotModels(ctx context.Context, bearerToken string) ([]FetchedModel, error) {
	if bearerToken == "" {
		return nil, fmt.Errorf("bearer token required for copilot")
	}

	// A caller (or a test) pointing copilotModelsURL somewhere else wants that
	// exact endpoint, so skip the token exchange and its host resolution.
	if copilotModelsURL != defaultCopilotModelsURL {
		return requestCopilotModels(ctx, copilotModelsURL, bearerToken)
	}

	// Exchanging the GitHub OAuth token for a Copilot API token is what makes
	// the seat's organization BYOK custom models show up in the listing; on
	// failure this returns the original token and the default host.
	apiToken, baseURL := auth.ResolveCopilotAPIAccess(ctx, bearerToken, "", "")
	modelsURL := copilotModelsURL
	if baseURL != "" {
		modelsURL = strings.TrimSuffix(baseURL, "/") + "/models"
	}

	fetched, err := requestCopilotModels(ctx, modelsURL, apiToken)
	if err == nil {
		return fetched, nil
	}
	// Fall back to the legacy call (raw OAuth token against the default host)
	// so a rejected or misrouted exchanged token never leaves the user without
	// a model list.
	if apiToken == bearerToken && modelsURL == copilotModelsURL {
		return nil, err
	}
	fallback, fallbackErr := requestCopilotModels(ctx, copilotModelsURL, bearerToken)
	if fallbackErr != nil {
		return nil, err
	}
	return fallback, nil
}

func requestCopilotModels(ctx context.Context, modelsURL, bearerToken string) ([]FetchedModel, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+bearerToken)
	req.Header.Set("Accept", "application/json")
	auth.ApplyCopilotClientHeaders(req.Header)

	return doModelRequest(req, func(body []byte) ([]FetchedModel, error) {
		var response struct {
			Data []struct {
				ID                 string   `json:"id"`
				Name               string   `json:"name"`
				Version            string   `json:"version"`
				ModelPickerEnabled bool     `json:"model_picker_enabled"`
				SupportedEndpoints []string `json:"supported_endpoints,omitempty"`
				IsChatFallback     bool     `json:"is_chat_fallback,omitempty"`
				Policy             *struct {
					State string `json:"state,omitempty"`
				} `json:"policy,omitempty"`
				Billing *struct {
					AutoDiscount *float64 `json:"auto_discount,omitempty"`
				} `json:"billing,omitempty"`
				Capabilities struct {
					Type   string `json:"type,omitempty"`
					Limits struct {
						MaxContextWindowTokens int64 `json:"max_context_window_tokens,omitempty"`
						MaxOutputTokens        int64 `json:"max_output_tokens,omitempty"`
						MaxPromptTokens        int64 `json:"max_prompt_tokens,omitempty"`
					} `json:"limits"`
					Supports struct {
						ReasoningEffort []string `json:"reasoning_effort,omitempty"`
						Vision          bool     `json:"vision,omitempty"`
						ToolCalls       bool     `json:"tool_calls,omitempty"`
					} `json:"supports"`
				} `json:"capabilities"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &response); err != nil {
			return nil, fmt.Errorf("parse response: %w", err)
		}
		result := make([]FetchedModel, 0, len(response.Data)+1)
		// Copilot's Auto pool: the models its router may pick for a session.
		auto := FetchedModel{ID: CopilotAutoModelID, Name: "Auto"}
		autoPool := 0
		for _, m := range response.Data {
			// Filter out models not shown in the model picker or explicitly disabled.
			// Matches the opencode reference implementation filter logic.
			if !m.ModelPickerEnabled {
				continue
			}
			if m.Policy != nil && m.Policy.State == "disabled" {
				continue
			}
			// Non-chat models (embeddings, ...) cannot back a chat agent.
			if m.Capabilities.Type != "" && m.Capabilities.Type != "chat" {
				continue
			}
			// Prefer the explicit context window; fall back to max prompt tokens,
			// matching opencode's github-copilot plugin (models.ts).
			contextWindow := m.Capabilities.Limits.MaxContextWindowTokens
			if contextWindow == 0 {
				contextWindow = m.Capabilities.Limits.MaxPromptTokens
			}
			// The API is authoritative about reasoning and image support; relying
			// on model-name heuristics breaks every time a new family lands.
			supportsReasoningEffort := len(m.Capabilities.Supports.ReasoningEffort) > 0
			result = append(result, FetchedModel{
				ID:                      m.ID,
				Name:                    m.Name,
				ContextWindow:           contextWindow,
				MaxOutputTokens:         m.Capabilities.Limits.MaxOutputTokens,
				SupportedEndpoints:      m.SupportedEndpoints,
				CanReason:               supportsReasoningEffort,
				SupportsReasoningEffort: supportsReasoningEffort,
				SupportsAttachments:     m.Capabilities.Supports.Vision,
			})

			if m.Billing == nil || m.Billing.AutoDiscount == nil || !m.Capabilities.Supports.ToolCalls {
				continue
			}
			// Any pool model may serve a session, so Auto advertises the
			// smallest window and output cap, and images only if all take them.
			maxOutput := m.Capabilities.Limits.MaxOutputTokens
			if autoPool == 0 {
				auto.ContextWindow, auto.MaxOutputTokens = contextWindow, maxOutput
				auto.SupportsAttachments = m.Capabilities.Supports.Vision
			} else {
				auto.ContextWindow = minPositive(auto.ContextWindow, contextWindow)
				auto.MaxOutputTokens = minPositive(auto.MaxOutputTokens, maxOutput)
				auto.SupportsAttachments = auto.SupportsAttachments && m.Capabilities.Supports.Vision
			}
			autoPool++
		}
		if autoPool > 0 {
			auto.Description = "Copilot picks the model for each session from the account's Auto pool."
			result = append(result, auto)
		}
		return result, nil
	})
}

// minPositive returns the smaller of two values, ignoring non-positive ones.
func minPositive(a, b int64) int64 {
	if a <= 0 {
		return b
	}
	if b <= 0 || a < b {
		return a
	}
	return b
}

func fetchOpenAIModels(ctx context.Context, apiKey string) ([]FetchedModel, error) {
	if apiKey == "" {
		return nil, fmt.Errorf("API key required for OpenAI")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.openai.com/v1/models", nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)

	return doModelRequest(req, func(body []byte) ([]FetchedModel, error) {
		var response struct {
			Data []struct {
				ID      string `json:"id"`
				Created int64  `json:"created"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &response); err != nil {
			return nil, fmt.Errorf("parse response: %w", err)
		}
		result := make([]FetchedModel, 0, len(response.Data))
		for _, m := range response.Data {
			result = append(result, FetchedModel{
				ID:      m.ID,
				Name:    m.ID,
				Created: m.Created,
			})
		}
		return result, nil
	})
}

func fetchGeminiModels(ctx context.Context, apiKey string) ([]FetchedModel, error) {
	if apiKey == "" {
		return nil, fmt.Errorf("API key required for Gemini")
	}

	url := fmt.Sprintf("%s?key=%s", geminiModelsURL, apiKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	return doModelRequest(req, func(body []byte) ([]FetchedModel, error) {
		var response struct {
			Models []struct {
				Name             string `json:"name"`
				DisplayName      string `json:"displayName"`
				Description      string `json:"description"`
				InputTokenLimit  int64  `json:"inputTokenLimit"`
				OutputTokenLimit int64  `json:"outputTokenLimit"`
				Thinking         bool   `json:"thinking"`
			} `json:"models"`
		}
		if err := json.Unmarshal(body, &response); err != nil {
			return nil, fmt.Errorf("parse response: %w", err)
		}
		result := make([]FetchedModel, 0, len(response.Models))
		for _, m := range response.Models {
			// Gemini returns names like "models/gemini-2.5-pro", strip the prefix
			id := strings.TrimPrefix(m.Name, "models/")
			result = append(result, FetchedModel{
				ID:              id,
				Name:            m.DisplayName,
				Description:     m.Description,
				ContextWindow:   m.InputTokenLimit,
				MaxOutputTokens: m.OutputTokenLimit,
				CanReason:       m.Thinking,
			})
		}
		return result, nil
	})
}

func fetchGroqModels(ctx context.Context, apiKey string) ([]FetchedModel, error) {
	if apiKey == "" {
		return nil, fmt.Errorf("API key required for Groq")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, groqModelsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)

	return doModelRequest(req, func(body []byte) ([]FetchedModel, error) {
		var response struct {
			Data []struct {
				ID                  string `json:"id"`
				Created             int64  `json:"created"`
				ContextWindow       int64  `json:"context_window"`
				MaxCompletionTokens int64  `json:"max_completion_tokens"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &response); err != nil {
			return nil, fmt.Errorf("parse response: %w", err)
		}
		result := make([]FetchedModel, 0, len(response.Data))
		for _, m := range response.Data {
			result = append(result, withGatewayReasoning(ProviderGROQ, FetchedModel{
				ID:              m.ID,
				Name:            m.ID,
				Created:         m.Created,
				ContextWindow:   m.ContextWindow,
				MaxOutputTokens: m.MaxCompletionTokens,
			}))
		}
		return result, nil
	})
}

func fetchOpenRouterModels(ctx context.Context, apiKey string) ([]FetchedModel, error) {
	if apiKey == "" {
		return nil, fmt.Errorf("API key required for OpenRouter")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, openRouterModelsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)

	return doModelRequest(req, parseOpenRouterStyleModels)
}

// parseOpenRouterStyleModels decodes an OpenRouter-shaped /models listing.
// Many OpenAI-compatible gateways (Kilo, OpenRouter clones, …) return the same
// shape, so the optional fields (context_length, top_provider, architecture,
// supported_parameters) are read whenever present; plain OpenAI-style
// listings that only carry id/created decode to zero values.
func parseOpenRouterStyleModels(body []byte) ([]FetchedModel, error) {
	var response struct {
		Data []struct {
			ID            string `json:"id"`
			Name          string `json:"name"`
			Description   string `json:"description"`
			Created       int64  `json:"created"`
			ContextLength int64  `json:"context_length"`
			TopProvider   *struct {
				ContextLength       int64 `json:"context_length"`
				MaxCompletionTokens int64 `json:"max_completion_tokens,omitempty"`
			} `json:"top_provider,omitempty"`
			Architecture *struct {
				InputModalities []string `json:"input_modalities,omitempty"`
			} `json:"architecture,omitempty"`
			SupportedParameters []string `json:"supported_parameters,omitempty"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}
	result := make([]FetchedModel, 0, len(response.Data))
	for _, m := range response.Data {
		contextWindow := m.ContextLength
		var maxOutputTokens int64
		if m.TopProvider != nil {
			if m.TopProvider.ContextLength > 0 {
				contextWindow = m.TopProvider.ContextLength
			}
			maxOutputTokens = m.TopProvider.MaxCompletionTokens
		}
		// OpenRouter reports capabilities per model: "reasoning"/"include_reasoning"
		// in supported_parameters, "image" among the input modalities.
		canReason := slices.Contains(m.SupportedParameters, "reasoning") ||
			slices.Contains(m.SupportedParameters, "include_reasoning")
		supportsAttachments := m.Architecture != nil &&
			slices.Contains(m.Architecture.InputModalities, "image")
		var supportsTools *bool
		if len(m.SupportedParameters) > 0 {
			v := slices.Contains(m.SupportedParameters, "tools")
			supportsTools = &v
		}
		result = append(result, FetchedModel{
			ID:                      m.ID,
			Name:                    m.Name,
			Description:             m.Description,
			Created:                 m.Created,
			ContextWindow:           contextWindow,
			MaxOutputTokens:         maxOutputTokens,
			CanReason:               canReason,
			SupportsReasoningEffort: slices.Contains(m.SupportedParameters, "reasoning"),
			SupportsAttachments:     supportsAttachments,
			SupportsTools:           supportsTools,
		})
	}
	return result, nil
}

func fetchOpenAICompatibleModels(ctx context.Context, apiKey, baseURL string) ([]FetchedModel, error) {
	if strings.TrimSpace(baseURL) == "" {
		return nil, fmt.Errorf("openai-compatible provider requires a base URL")
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	req.Header.Set("Content-Type", "application/json")

	// Gateways like Kilo answer with an OpenRouter-shaped listing that carries
	// the real context window and output cap; reading it avoids the 128K guess.
	return doModelRequest(req, parseOpenRouterStyleModels)
}

// fetchLlamaCppModels queries a running llama-server for its loaded model(s)
// via the OpenAI-compatible /v1/models endpoint.  No API key is required.
// The runtime context comes from the entry's context_length (router mode) or
// /props (default_generation_settings.n_ctx, the per-slot context), capped by
// meta.n_ctx_train; see llamacpp.go.
func fetchLlamaCppModels(ctx context.Context, apiKey string, baseURL string) ([]FetchedModel, error) {
	modelsURL, err := url.JoinPath(ResolveLlamaCppBaseURL(baseURL), "models")
	if err != nil {
		return nil, fmt.Errorf("build llama-cpp models URL: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	if strings.TrimSpace(apiKey) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(apiKey))
	}

	result, err := doModelRequest(req, parseLlamaCppModels)
	if err != nil {
		return nil, err
	}
	// A single-model server answers /props for that model; in router mode
	// /props needs a model and may load it, so only the listing is used.
	if len(result) == 1 {
		if props, ok := fetchLlamaCppProps(ctx, apiKey, baseURL); ok {
			result[0] = applyLlamaCppProps(result[0], props)
		}
	}
	return result, nil
}

type modelParser func(body []byte) ([]FetchedModel, error)

func doModelRequest(req *http.Request, parse modelParser) ([]FetchedModel, error) {
	client := &http.Client{
		Timeout: 10 * time.Second,
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code: %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	return parse(body)
}

// withGatewayReasoning fills the reasoning capabilities of an xAI or Groq
// listing entry (their /models APIs report none) from the documented
// per-model effort tables in reasoning.go.
func withGatewayReasoning(provider ModelProvider, fm FetchedModel) FetchedModel {
	id := strings.ToLower(fm.ID)
	efforts, known := gatewayReasoningEfforts(provider, id)
	if !known {
		return fm
	}
	if provider == ProviderXAI && strings.Contains(id, "grok-4") {
		// The whole grok-4 family reasons, with or without an effort knob.
		fm.CanReason = true
	}
	if len(efforts) > 0 {
		fm.CanReason = true
		fm.SupportsReasoningEffort = true
		fm.ReasoningEfforts = cloneEfforts(efforts)
	}
	return fm
}
