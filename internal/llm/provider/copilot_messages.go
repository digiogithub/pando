package provider

// copilot_messages.go drives Claude models on GitHub Copilot through Copilot's
// Anthropic-compatible Messages endpoint (POST {copilot base}/v1/messages)
// instead of /chat/completions, reusing Pando's Anthropic client unchanged:
// cache_control breakpoints, native thinking/effort and signed thinking
// replay come from anthropic*.go.
//
// Copilot advertises the route per model in "supported_endpoints" (see
// models.CopilotEndpointMessages). GitHub does not document it, so it is
// opt-in: WithCopilotMessagesEndpoint(true), or PANDO_COPILOT_MESSAGES_ENDPOINT=1
// until a config field is wired. Models that do not advertise the route keep
// using /chat/completions.
//
// Authentication is the short-lived Copilot bearer token plus the usual
// Copilot editor headers; both are applied by a per-request middleware so a
// renewed token or a different session/initiator never needs a new client.
// The middleware also strips any x-api-key the Anthropic SDK picked up from
// ANTHROPIC_API_KEY, so an Anthropic key is never sent to GitHub, and pins
// anthropic-beta to the single beta Copilot's shim accepts.

import (
	"context"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	toolsPkg "github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/message"
)

// copilotMessagesBeta is the only anthropic-beta value Copilot's /v1/messages
// shim is known to accept (see requestHeaders).
const copilotMessagesBeta = "interleaved-thinking-2025-05-14"

// WithCopilotMessagesEndpoint routes Claude models that advertise
// /v1/messages to Copilot's Messages endpoint.
func WithCopilotMessagesEndpoint(enabled bool) CopilotOption {
	return func(o *copilotOptions) {
		o.messagesEndpoint = &enabled
	}
}

func (c *copilotClient) messagesEndpointEnabled() bool {
	if c.options.messagesEndpoint != nil {
		return *c.options.messagesEndpoint
	}
	return isEnvTruthy(os.Getenv("PANDO_COPILOT_MESSAGES_ENDPOINT"))
}

// useMessagesAPI reports whether this request goes to /v1/messages.
func (c *copilotClient) useMessagesAPI() bool {
	return c.messagesEndpointEnabled() && models.CopilotModelUsesMessagesAPI(c.providerOptions.model)
}

type copilotMessagesHeadersKey struct{}

// copilotMessagesClients keeps one Anthropic client per model and base URL
// for a Copilot client, so the Anthropic client's per-session state (thinking
// replay history) survives between requests. It is shared by the per-request
// copies Copilot Auto makes (forRequest copies the pointer).
type copilotMessagesClients struct {
	mu      sync.Mutex
	clients map[string]*anthropicClient
}

var copilotMessagesInitMu sync.Mutex

// ensureMessagesClients allocates the client cache before forRequest copies c.
func (c *copilotClient) ensureMessagesClients() {
	copilotMessagesInitMu.Lock()
	defer copilotMessagesInitMu.Unlock()
	if c.messagesClients == nil {
		c.messagesClients = &copilotMessagesClients{clients: map[string]*anthropicClient{}}
	}
}

// messagesClient returns the Anthropic client serving the current model.
func (c *copilotClient) messagesClient() *anthropicClient {
	c.ensureMessagesClients()
	key := c.providerOptions.model.APIModel + "|" + c.baseURL
	cache := c.messagesClients
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if a := cache.clients[key]; a != nil {
		return a
	}
	a := c.newMessagesClient()
	cache.clients[key] = a
	return a
}

func (c *copilotClient) newMessagesClient() *anthropicClient {
	opts := c.providerOptions
	anthOpts := anthropicOptions{}
	for _, o := range opts.anthropicOptions {
		o(&anthOpts)
	}
	anthOpts.useBedrock = false
	// The 1 hour cache TTL needs the beta API, which Copilot does not serve.
	anthOpts.cacheTTL1h = false
	if anthOpts.reasoningEffort == "" && opts.model.CanReason {
		anthOpts.reasoningEffort = c.options.reasoningEffort
	}

	reqOpts := []option.RequestOption{
		option.WithBaseURL(strings.TrimRight(c.baseURL, "/") + "/"),
		// Satisfies the SDK's credential check; the middleware below sets the
		// current token on every request.
		option.WithAuthToken(c.options.bearerToken),
		option.WithMiddleware(copilotMessagesMiddleware),
	}
	if cfg := config.Get(); cfg != nil && cfg.Debug {
		reqOpts = append(reqOpts, option.WithHTTPClient(&http.Client{Transport: newDebugRoundTripper(nil)}))
	}
	reqOpts = append(reqOpts, option.WithMiddleware(decoratorMiddleware(RequestInfo{
		Provider: string(opts.model.Provider),
		Model:    opts.model.APIModel,
		Agent:    opts.agent,
	})))
	if cfg := config.Get(); cfg != nil && cfg.Debug {
		logging.Debug("Creating Copilot Messages client", "model", opts.model.APIModel, "baseURL", c.baseURL)
	}
	return &anthropicClient{
		providerOptions: opts,
		options:         anthOpts,
		client:          anthropic.NewClient(reqOpts...),
	}
}

// copilotMessagesMiddleware applies the Copilot credential and headers of the
// request, carried in the context by withCopilotMessagesHeaders.
func copilotMessagesMiddleware(r *http.Request, next option.MiddlewareNext) (*http.Response, error) {
	r.Header.Del("X-Api-Key")
	if headers, ok := r.Context().Value(copilotMessagesHeadersKey{}).(map[string]string); ok {
		for k, v := range headers {
			r.Header.Set(k, v)
		}
	}
	r.Header.Set("Anthropic-Beta", copilotMessagesBeta)
	return next(r)
}

// withCopilotMessagesHeaders refreshes the bearer token and stores the
// request's Copilot headers and credential in the context for the middleware.
func (c *copilotClient) withCopilotMessagesHeaders(ctx context.Context, msgs []message.Message) context.Context {
	c.refreshBearerToken()
	headers := c.requestHeaders(ctx, msgs)
	if c.options.bearerToken != "" {
		headers["Authorization"] = "Bearer " + c.options.bearerToken
	}
	return context.WithValue(ctx, copilotMessagesHeadersKey{}, headers)
}

func (c *copilotClient) sendWithMessagesAPI(ctx context.Context, msgs []message.Message, tools []toolsPkg.BaseTool) (*ProviderResponse, error) {
	ctx = c.withCopilotMessagesHeaders(ctx, msgs)
	return c.messagesClient().send(ctx, msgs, tools)
}

func (c *copilotClient) streamWithMessagesAPI(ctx context.Context, msgs []message.Message, tools []toolsPkg.BaseTool) <-chan ProviderEvent {
	ctx = c.withCopilotMessagesHeaders(ctx, msgs)
	return c.messagesClient().stream(ctx, msgs, tools)
}
