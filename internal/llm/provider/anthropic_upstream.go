package provider

// anthropic_upstream.go describes provider endpoints that speak the Anthropic
// Messages API natively, so the LLM proxy can forward Anthropic requests
// (Claude Code, the Anthropic SDKs) byte for byte instead of translating them
// through Pando's internal message format. Forwarding keeps everything the
// translation drops: cache_control breakpoints, thinking blocks and their
// signatures, server tools, context_management and count_tokens.

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
)

// AnthropicUpstreamKind identifies the native Messages endpoint flavour.
type AnthropicUpstreamKind string

const (
	AnthropicUpstreamAnthropic AnthropicUpstreamKind = "anthropic"
	AnthropicUpstreamCopilot   AnthropicUpstreamKind = "copilot"
	AnthropicUpstreamOllama    AnthropicUpstreamKind = "ollama"
)

// DefaultAnthropicBaseURL is the public Anthropic API root.
const DefaultAnthropicBaseURL = "https://api.anthropic.com"

// AnthropicRequestHints carries what the caller knows about a request that
// changes how the upstream is addressed.
type AnthropicRequestHints struct {
	// UserInitiated is true when the request answers a human turn (Copilot
	// bills premium requests only for user-initiated calls).
	UserInitiated bool
	// Vision is true when the request carries image input.
	Vision bool
	// SessionID groups the turns of one conversation (Copilot X-Interaction-Id).
	SessionID string
}

// AnthropicUpstream is a resolved native Messages endpoint.
type AnthropicUpstream struct {
	Kind AnthropicUpstreamKind
	// APIModel is the model id the upstream expects in the request body.
	APIModel string

	baseURL string
	apiKey  string
	extra   map[string]string
	copilot *copilotClient
	bedrock *bedrockUpstream
}

// BaseURL returns the upstream root; requests go to BaseURL()+"/v1/messages".
func (u *AnthropicUpstream) BaseURL() string {
	if u.copilot != nil {
		return strings.TrimRight(u.copilot.baseURL, "/")
	}
	return strings.TrimRight(u.baseURL, "/")
}

// SupportsCountTokens reports whether the upstream serves
// /v1/messages/count_tokens.
func (u *AnthropicUpstream) SupportsCountTokens() bool {
	return u.Kind == AnthropicUpstreamAnthropic
}

// FilterBetas returns the anthropic-beta values to forward. Anthropic and
// Bedrock (in the body, as anthropic_beta) get the client's list unchanged; Copilot's shim accepts only interleaved thinking;
// Ollama ignores betas, so none are sent.
func (u *AnthropicUpstream) FilterBetas(betas []string) []string {
	switch u.Kind {
	case AnthropicUpstreamAnthropic, AnthropicUpstreamBedrock:
		return betas
	case AnthropicUpstreamCopilot:
		return []string{copilotMessagesBeta}
	default:
		return nil
	}
}

// NewRequest builds the upstream request for a Messages body (whose model is
// already rewritten) sent to path ("/v1/messages" or
// "/v1/messages/count_tokens"). version is the anthropic-version header and
// betas the filtered anthropic-beta list.
func (u *AnthropicUpstream) NewRequest(ctx context.Context, path string, body []byte, version string, betas []string, hints AnthropicRequestHints) (*http.Request, error) {
	if u.Kind == AnthropicUpstreamBedrock {
		return u.newBedrockRequest(ctx, body, betas)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.BaseURL()+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Anthropic-Version", version)
	if len(betas) > 0 {
		req.Header.Set("Anthropic-Beta", strings.Join(betas, ","))
	}
	for k, v := range u.Headers(ctx, hints) {
		req.Header.Set(k, v)
	}
	applyDecoratedHeaders(req, RequestInfo{Provider: string(u.Kind), Model: u.APIModel})
	return req, nil
}

// Headers returns the credential and identification headers for one request.
// They replace whatever credential the client sent to the proxy.
func (u *AnthropicUpstream) Headers(ctx context.Context, hints AnthropicRequestHints) map[string]string {
	headers := map[string]string{}
	switch u.Kind {
	case AnthropicUpstreamAnthropic:
		headers["x-api-key"] = u.apiKey
		headers["User-Agent"] = pandoUserAgent()
	case AnthropicUpstreamCopilot:
		c := u.copilot
		c.refreshBearerToken()
		h := c.requestHeaders(ctx, nil)
		for k, v := range h {
			headers[k] = v
		}
		// requestHeaders derives these from Pando messages; the proxy knows
		// them from the raw request instead.
		if c.interactionType() == CopilotInteractionAgent {
			if hints.UserInitiated {
				headers["x-initiator"] = "user"
			} else {
				headers["x-initiator"] = "agent"
			}
		}
		if hints.Vision {
			headers["Copilot-Vision-Request"] = "true"
		}
		if hints.SessionID != "" {
			headers["X-Interaction-Id"] = hints.SessionID
		}
		delete(headers, "anthropic-beta")
		if c.options.bearerToken != "" {
			headers["Authorization"] = "Bearer " + c.options.bearerToken
		}
	case AnthropicUpstreamOllama:
		headers["User-Agent"] = pandoUserAgent()
	}
	for k, v := range u.extra {
		headers[k] = config.ResolveSecretRef(v)
	}
	return headers
}

var (
	copilotUpstreamMu    sync.Mutex
	copilotUpstreamCache = map[string]*copilotClient{}
)

// NativeAnthropicUpstream returns the native Messages endpoint serving model
// through account, or false when the request must be translated. Anthropic
// accounts with an API key, Copilot Claude models that advertise /v1/messages
// Ollama (which serves /v1/messages itself) and Claude on Bedrock (InvokeModel,
// see anthropic_upstream_bedrock.go) qualify. Vertex AI only serves Gemini in
// Pando and stays on the translating path.
func NativeAnthropicUpstream(account config.ProviderAccount, model models.Model) (*AnthropicUpstream, bool) {
	acc := account.Resolved()
	apiModel := model.APIModel
	if apiModel == "" {
		apiModel = string(model.ID)
	}
	switch acc.Type {
	case models.ProviderAnthropic:
		key := strings.TrimSpace(acc.APIKey)
		if key == "" {
			key = strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY"))
		}
		if key == "" {
			return nil, false
		}
		base := strings.TrimSpace(acc.BaseURL)
		if base == "" {
			base = DefaultAnthropicBaseURL
		}
		return &AnthropicUpstream{Kind: AnthropicUpstreamAnthropic, APIModel: apiModel, baseURL: base, apiKey: key, extra: acc.ExtraHeaders}, true
	case models.ProviderCopilot:
		if !models.CopilotModelUsesMessagesAPI(model) {
			return nil, false
		}
		c := copilotUpstreamClient(acc, model)
		if c == nil || strings.TrimSpace(c.options.bearerToken) == "" {
			return nil, false
		}
		return &AnthropicUpstream{Kind: AnthropicUpstreamCopilot, APIModel: apiModel, copilot: c}, true
	case models.ProviderBedrock:
		return nativeBedrockUpstream(acc.APIKey, acc.BaseURL, model)
	case models.ProviderOllama:
		return &AnthropicUpstream{Kind: AnthropicUpstreamOllama, APIModel: apiModel, baseURL: models.ResolveOllamaRawBaseURL(acc.BaseURL), extra: acc.ExtraHeaders}, true
	}
	return nil, false
}

// copilotUpstreamClient builds (once per account and model) the Copilot client
// whose credentials and editor headers the proxy reuses.
func copilotUpstreamClient(acc config.ProviderAccount, model models.Model) *copilotClient {
	key := acc.ID + "|" + model.APIModel
	copilotUpstreamMu.Lock()
	defer copilotUpstreamMu.Unlock()
	if c := copilotUpstreamCache[key]; c != nil {
		return c
	}
	var copts []CopilotOption
	if len(acc.ExtraHeaders) > 0 {
		copts = append(copts, WithCopilotExtraHeaders(acc.ExtraHeaders))
	}
	built, ok := newCopilotClient(providerClientOptions{model: model, copilotOptions: copts}).(*copilotClient)
	if !ok {
		return nil
	}
	copilotUpstreamCache[key] = built
	return built
}
