package provider

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/message"
)

type EventType string

const (
	maxRetries  = 10    // matches claude-code DEFAULT_MAX_RETRIES
	baseDelayMs = 500   // matches claude-code BASE_DELAY_MS (was 2000)
	maxDelayMs  = 32000 // matches claude-code default cap
)

const (
	EventContentStart  EventType = "content_start"
	EventToolUseStart  EventType = "tool_use_start"
	EventToolUseDelta  EventType = "tool_use_delta"
	EventToolUseStop   EventType = "tool_use_stop"
	EventContentDelta  EventType = "content_delta"
	EventThinkingDelta EventType = "thinking_delta"
	EventContentStop   EventType = "content_stop"
	EventComplete      EventType = "complete"
	EventError         EventType = "error"
	EventWarning       EventType = "warning"
)

type TokenUsage struct {
	InputTokens         int64
	OutputTokens        int64
	CacheCreationTokens int64
	// CacheCreation1hTokens is the part of CacheCreationTokens written with the
	// 1-hour TTL (billed at 2x input instead of 1.25x). Only Anthropic's beta
	// usage reports the per-TTL breakdown; zero elsewhere.
	CacheCreation1hTokens int64
	CacheReadTokens       int64
	// ReasoningTokens is populated only by providers whose SDK response
	// exposes a distinct reasoning/thinking token count; zero otherwise.
	ReasoningTokens int64
	// WebSearchRequests / WebFetchRequests count provider-executed server tool
	// calls (Anthropic usage.server_tool_use, OpenAI web_search_call items).
	// Web search is billed per call on top of tokens (see ServerToolCost).
	WebSearchRequests int64
	WebFetchRequests  int64
	// CostUSD is the request cost the provider reported itself (OpenRouter
	// usage.cost); zero when it reported none.
	CostUSD float64
}

type ProviderResponse struct {
	Content      string
	ToolCalls    []message.ToolCall
	Usage        TokenUsage
	FinishReason message.FinishReason
	// StopDetails is provider text explaining the stop (refusal category and
	// explanation); empty when the provider sent none.
	StopDetails string
}

type ProviderEvent struct {
	Type EventType

	Content  string
	Thinking string
	Response *ProviderResponse
	ToolCall *message.ToolCall
	Error    error
}
type Provider interface {
	SendMessages(ctx context.Context, messages []message.Message, tools []tools.BaseTool) (*ProviderResponse, error)

	StreamResponse(ctx context.Context, messages []message.Message, tools []tools.BaseTool) <-chan ProviderEvent

	Model() models.Model
}

type providerClientOptions struct {
	apiKey        string
	model         models.Model
	maxTokens     int64
	systemMessage string

	anthropicOptions []AnthropicOption
	openaiOptions    []OpenAIOption
	geminiOptions    []GeminiOption
	bedrockOptions   []BedrockOption
	copilotOptions   []CopilotOption

	// maxRetries overrides the package retry budget for this client when > 0.
	// Auto-mode failover uses a small budget on every candidate except the
	// last so a failing provider hands over quickly instead of backing off
	// through all defaultMaxRetries attempts.
	maxRetries int

	// agent names the agent role the client serves; it reaches the request
	// decorator so an extension can tell user-driven roles from internal ones.
	agent string
}

// WithAgentName records the agent role the provider is built for, which the
// request decorator receives as ProviderRequest.Agent.
func WithAgentName(name string) ProviderClientOption {
	return func(options *providerClientOptions) {
		options.agent = name
	}
}

// retryLimit is how many retries a request may make on this client.
func (o providerClientOptions) retryLimit() int {
	if o.maxRetries > 0 {
		return o.maxRetries
	}
	return maxRetries
}

// WithMaxRetries caps the retry budget of the provider. Values <= 0 keep the
// default budget.
func WithMaxRetries(n int) ProviderClientOption {
	return func(options *providerClientOptions) {
		options.maxRetries = n
	}
}

type ProviderClientOption func(*providerClientOptions)

type ProviderClient interface {
	send(ctx context.Context, messages []message.Message, tools []tools.BaseTool) (*ProviderResponse, error)
	stream(ctx context.Context, messages []message.Message, tools []tools.BaseTool) <-chan ProviderEvent
}

type baseProvider[C ProviderClient] struct {
	options providerClientOptions
	client  C
}

func wrapInstrumented(p Provider, err error) (Provider, error) {
	if err != nil || p == nil {
		return nil, err
	}
	// The compact profile (small/local models) is decided per request; when
	// inactive the wrapper is a pass-through. See compact_profile.go.
	return NewInstrumentedProvider(wrapCompactProfile(p)), nil
}

func NewProvider(providerName models.ModelProvider, opts ...ProviderClientOption) (Provider, error) {
	clientOptions := providerClientOptions{}
	for _, o := range opts {
		o(&clientOptions)
	}
	if cfg := config.Get(); cfg != nil && cfg.Debug {
		logging.Debug("Creating provider", "provider", providerName, "model", clientOptions.model.APIModel)
	}
	switch providerName {
	case models.ProviderCopilot:
		return wrapInstrumented(&baseProvider[CopilotClient]{
			options: clientOptions,
			client:  newCopilotClient(clientOptions),
		}, nil)
	case models.ProviderAnthropic:
		return wrapInstrumented(&baseProvider[AnthropicClient]{
			options: clientOptions,
			client:  newAnthropicClient(clientOptions),
		}, nil)
	case models.ProviderOpenAI:
		return wrapInstrumented(&baseProvider[OpenAIClient]{
			options: clientOptions,
			client:  newOpenAIClient(clientOptions),
		}, nil)
	case models.ProviderOllama:
		// Ollama's current /v1/chat/completions and /v1/models endpoints are compatible
		// with the OpenAI client flow already used throughout Pando.
		// Ollama embeds reasoning traces in <think>...</think> tags within the content
		// field (OpenAI compat has no dedicated reasoning field). Enable tag extraction
		// so thinking tokens are routed correctly instead of appearing as raw text.
		clientOptions.openaiOptions = ensureOpenAIBaseURL(
			clientOptions.openaiOptions,
			models.ResolveOllamaBaseURL(""),
		)
		clientOptions.openaiOptions = append(clientOptions.openaiOptions, WithThinkTagParsing())
		// Tool-support guard and keep-alive: see ollama_runtime.go.
		return wrapInstrumented(newOllamaRuntimeProvider(&baseProvider[OpenAIClient]{
			options: clientOptions,
			client:  newOpenAIClient(clientOptions),
		}, ollamaRawBaseFromOptions(clientOptions.openaiOptions), clientOptions.apiKey), nil)
	case models.ProviderGemini:
		return wrapInstrumented(&baseProvider[GeminiClient]{
			options: clientOptions,
			client:  newGeminiClient(clientOptions),
		}, nil)
	case models.ProviderBedrock:
		return wrapInstrumented(&baseProvider[BedrockClient]{
			options: clientOptions,
			client:  newBedrockClient(clientOptions),
		}, nil)
	case models.ProviderGROQ:
		clientOptions.openaiOptions = append(clientOptions.openaiOptions,
			WithOpenAIBaseURL("https://api.groq.com/openai/v1"),
		)
		return wrapInstrumented(&baseProvider[OpenAIClient]{
			options: clientOptions,
			client:  newOpenAIClient(clientOptions),
		}, nil)
	case models.ProviderAzure:
		return wrapInstrumented(&baseProvider[AzureClient]{
			options: clientOptions,
			client:  newAzureClient(clientOptions),
		}, nil)
	case models.ProviderVertexAI:
		return wrapInstrumented(&baseProvider[VertexAIClient]{
			options: clientOptions,
			client:  newVertexAIClient(clientOptions),
		}, nil)
	case models.ProviderOpenRouter:
		clientOptions.openaiOptions = append(clientOptions.openaiOptions,
			WithOpenAIBaseURL("https://openrouter.ai/api/v1"),
			WithOpenAIExtraHeaders(map[string]string{
				"HTTP-Referer": "https://github.com/digiogithub/pando",
				"X-Title":      "Pando",
			}),
		)
		return wrapInstrumented(&baseProvider[OpenAIClient]{
			options: clientOptions,
			client:  newOpenAIClient(clientOptions),
		}, nil)
	case models.ProviderXAI:
		clientOptions.openaiOptions = append(clientOptions.openaiOptions,
			WithOpenAIBaseURL("https://api.x.ai/v1"),
		)
		return wrapInstrumented(&baseProvider[OpenAIClient]{
			options: clientOptions,
			client:  newOpenAIClient(clientOptions),
		}, nil)
	case models.ProviderLlamaCpp:
		clientOptions.openaiOptions = ensureOpenAIBaseURL(
			clientOptions.openaiOptions,
			models.ResolveLlamaCppBaseURL(""),
		)
		// Reasoning templates without a reasoning parser leave <think> tags
		// in content; the parser is a no-op when there are none.
		clientOptions.openaiOptions = append(clientOptions.openaiOptions, WithThinkTagParsing())
		return wrapInstrumented(&baseProvider[OpenAIClient]{
			options: clientOptions,
			client:  newOpenAIClient(clientOptions),
		}, nil)
	case models.ProviderLocal:
		// An account BaseURL (NewProviderFromAccount) wins over LOCAL_ENDPOINT.
		clientOptions.openaiOptions = ensureOpenAIBaseURL(
			clientOptions.openaiOptions,
			os.Getenv("LOCAL_ENDPOINT"),
		)
		clientOptions.openaiOptions = append(clientOptions.openaiOptions, WithThinkTagParsing())
		return wrapInstrumented(&baseProvider[OpenAIClient]{
			options: clientOptions,
			client:  newOpenAIClient(clientOptions),
		}, nil)
	case models.ProviderOpenAICompatible:
		// openai-compatible endpoints use the standard OpenAI client with a custom base URL.
		// BaseURL and ExtraHeaders must be set via WithOpenAIOptions before calling NewProvider.
		// Many gateways serve reasoning models that inline <think> tags in
		// content; the parser is a no-op when there are none.
		clientOptions.openaiOptions = append(clientOptions.openaiOptions, WithThinkTagParsing())
		return wrapInstrumented(&baseProvider[OpenAIClient]{
			options: clientOptions,
			client:  newOpenAIClient(clientOptions),
		}, nil)
	case models.ProviderMock:
		// TODO: implement mock client for test
		panic("not implemented")
	}
	return nil, fmt.Errorf("provider not supported: %s", providerName)
}

// NewProviderFromAccount creates a Provider from a named ProviderAccount configuration.
// This is the preferred way to create providers when using the multi-account system.
func NewProviderFromAccount(account config.ProviderAccount, model models.Model, maxTokens int64, systemMessage string, extra ...ProviderClientOption) (Provider, error) {
	providerType := account.Type
	opts := []ProviderClientOption{
		WithAPIKey(account.APIKey),
		WithModel(model),
		WithMaxTokens(maxTokens),
		WithSystemMessage(systemMessage),
	}
	opts = append(opts, extra...)

	// Apply cache-disable options based on global config
	anthCacheOpts, oaiCacheOpts, gemCacheOpts := CacheDisabledOptions()
	if len(anthCacheOpts) > 0 {
		opts = append(opts, WithAnthropicOptions(anthCacheOpts...))
	}
	if len(oaiCacheOpts) > 0 {
		opts = append(opts, WithOpenAIOptions(oaiCacheOpts...))
	}
	if len(gemCacheOpts) > 0 {
		opts = append(opts, WithGeminiOptions(gemCacheOpts...))
	}

	// For openai-compatible, apply baseURL and extraHeaders via OpenAI options
	if providerType == models.ProviderOpenAICompatible {
		var openaiOpts []OpenAIOption
		if account.BaseURL != "" {
			openaiOpts = append(openaiOpts, WithOpenAIBaseURL(account.BaseURL))
		}
		if len(account.ExtraHeaders) > 0 {
			openaiOpts = append(openaiOpts, WithOpenAIExtraHeaders(account.ExtraHeaders))
		}
		if len(openaiOpts) > 0 {
			opts = append(opts, WithOpenAIOptions(openaiOpts...))
		}
		// openai-compatible uses the OpenAI client
		return NewProvider(models.ProviderOpenAICompatible, opts...)
	}

	// Azure: the account BaseURL is the resource endpoint (v1 or legacy, see
	// azure.go) and its extra headers apply to every request.
	if providerType == models.ProviderAzure {
		var azureOpts []OpenAIOption
		if account.BaseURL != "" {
			azureOpts = append(azureOpts, WithOpenAIBaseURL(account.BaseURL))
		}
		if len(account.ExtraHeaders) > 0 {
			azureOpts = append(azureOpts, WithOpenAIExtraHeaders(account.ExtraHeaders))
		}
		if len(azureOpts) > 0 {
			opts = append(opts, WithOpenAIOptions(azureOpts...))
		}
	}

	// For providers that support a custom BaseURL (ollama, llama-cpp, openai, etc.), pass it via their option
	if account.BaseURL != "" {
		switch providerType {
		case models.ProviderOllama:
			// Accounts usually hold the native root (http://localhost:11434,
			// as the listing uses); chat needs the /v1 OpenAI-compatible path.
			opts = append(opts, WithOpenAIOptions(WithOpenAIBaseURL(models.ResolveOllamaBaseURL(account.BaseURL))))
		case models.ProviderLocal:
			opts = append(opts, WithOpenAIOptions(WithOpenAIBaseURL(account.BaseURL)))
		case models.ProviderOpenAI:
			opts = append(opts, WithOpenAIOptions(WithOpenAIBaseURL(account.BaseURL)))
		case models.ProviderLlamaCpp:
			opts = append(opts, WithOpenAIOptions(WithOpenAIBaseURL(models.ResolveLlamaCppBaseURL(account.BaseURL))))
		}
	}

	if providerType == models.ProviderVertexAI {
		// Vertex AI: account BaseURL is a custom endpoint (proxy / PSC) and
		// ExtraHeaders go on every request (e.g. x-goog-user-project).
		opts = append(opts, WithGeminiOptions(WithGeminiBaseURL(account.BaseURL), WithGeminiHeaders(account.ExtraHeaders)))
	}

	return NewProvider(providerType, opts...)
}

func (p *baseProvider[C]) cleanMessages(messages []message.Message) (cleaned []message.Message) {
	for _, msg := range messages {
		// The message has no content
		if len(msg.Parts) == 0 {
			continue
		}
		cleaned = append(cleaned, msg)
	}
	return
}

func (p *baseProvider[C]) SendMessages(ctx context.Context, messages []message.Message, tools []tools.BaseTool) (*ProviderResponse, error) {
	if err := checkGate(ctx); err != nil {
		return nil, err
	}
	messages = p.cleanMessages(messages)
	if cfg := config.Get(); cfg != nil && cfg.Debug {
		logging.Debug("Sending messages", "model", p.options.model.APIModel, "message_count", len(messages))
	}
	response, err := p.client.send(ctx, messages, tools)
	return response, err
}

func (p *baseProvider[C]) Model() models.Model {
	return p.options.model
}

func (p *baseProvider[C]) StreamResponse(ctx context.Context, messages []message.Message, tools []tools.BaseTool) <-chan ProviderEvent {
	if err := checkGate(ctx); err != nil {
		refused := make(chan ProviderEvent, 1)
		refused <- ProviderEvent{Type: EventError, Error: err}
		close(refused)
		return refused
	}
	messages = p.cleanMessages(messages)
	if cfg := config.Get(); cfg != nil && cfg.Debug {
		logging.Debug("Starting stream response", "model", p.options.model.APIModel, "message_count", len(messages), "tool_count", len(tools))
	}
	return p.client.stream(ctx, messages, tools)
}

func WithAPIKey(apiKey string) ProviderClientOption {
	return func(options *providerClientOptions) {
		options.apiKey = apiKey
	}
}

func WithModel(model models.Model) ProviderClientOption {
	return func(options *providerClientOptions) {
		options.model = model
	}
}

func WithMaxTokens(maxTokens int64) ProviderClientOption {
	return func(options *providerClientOptions) {
		options.maxTokens = maxTokens
	}
}

func WithSystemMessage(systemMessage string) ProviderClientOption {
	return func(options *providerClientOptions) {
		options.systemMessage = systemMessage
	}
}

func WithAnthropicOptions(anthropicOptions ...AnthropicOption) ProviderClientOption {
	return func(options *providerClientOptions) {
		options.anthropicOptions = append(options.anthropicOptions, anthropicOptions...)
	}
}

func WithOpenAIOptions(openaiOptions ...OpenAIOption) ProviderClientOption {
	return func(options *providerClientOptions) {
		options.openaiOptions = append(options.openaiOptions, openaiOptions...)
	}
}

func WithGeminiOptions(geminiOptions ...GeminiOption) ProviderClientOption {
	return func(options *providerClientOptions) {
		options.geminiOptions = append(options.geminiOptions, geminiOptions...)
	}
}

func WithBedrockOptions(bedrockOptions ...BedrockOption) ProviderClientOption {
	return func(options *providerClientOptions) {
		options.bedrockOptions = append(options.bedrockOptions, bedrockOptions...)
	}
}

func WithCopilotOptions(copilotOptions ...CopilotOption) ProviderClientOption {
	return func(options *providerClientOptions) {
		// Append: the agent adds its own options on top of the account's.
		options.copilotOptions = append(options.copilotOptions, copilotOptions...)
	}
}

// CacheDisabledOptions returns provider options that disable LLM prompt caching,
// based on the global config. Returns nil slices if caching is enabled.
func CacheDisabledOptions() (anthropicOpts []AnthropicOption, openaiOpts []OpenAIOption, geminiOpts []GeminiOption) {
	cfg := config.Get()
	if cfg == nil || cfg.LLMCache.Enabled {
		return // caching enabled, no extra options needed
	}
	// Caching disabled — apply disable-cache options per provider
	anthropicOpts = append(anthropicOpts, WithAnthropicDisableCache())
	openaiOpts = append(openaiOpts, WithOpenAIDisableCache())
	geminiOpts = append(geminiOpts, WithGeminiDisableCache())
	return
}

func ensureOpenAIBaseURL(options []OpenAIOption, baseURL string) []OpenAIOption {
	if strings.TrimSpace(baseURL) == "" {
		return options
	}

	configured := openaiOptions{}
	for _, option := range options {
		option(&configured)
	}
	if strings.TrimSpace(configured.baseURL) != "" {
		return options
	}

	return append(options, WithOpenAIBaseURL(baseURL))
}

// ReasoningEffortOptions returns the client options that carry a resolved
// reasoning effort to providers created through NewProviderFromAccount:
// OpenAI-style aggregators and gateways (OpenRouter, xAI, Groq,
// openai-compatible) get reasoning_effort when the model reasons, and Gemini /
// Vertex AI get it mapped to a thinking level or budget. Providers with their
// own effort wiring (OpenAI, Copilot, Anthropic, local) return nil.
//
// The effort must already be valid for the model (the agent layer resolves it
// with models.NormalizeReasoningEffort / DefaultReasoningEffort).
func ReasoningEffortOptions(model models.Model, effort string) []ProviderClientOption {
	if strings.TrimSpace(effort) == "" {
		return nil
	}
	switch model.Provider {
	case models.ProviderOpenRouter, models.ProviderXAI, models.ProviderGROQ, models.ProviderOpenAICompatible, models.ProviderAzure:
		if !model.CanReason {
			return nil
		}
		return []ProviderClientOption{WithOpenAIOptions(WithReasoningEffort(effort))}
	case models.ProviderGemini, models.ProviderVertexAI:
		return []ProviderClientOption{WithGeminiOptions(WithGeminiReasoningEffort(effort))}
	case models.ProviderBedrock:
		return []ProviderClientOption{WithBedrockOptions(WithBedrockReasoningEffort(effort))}
	}
	return nil
}
