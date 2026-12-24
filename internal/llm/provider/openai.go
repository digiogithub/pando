package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/notify"
	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
	"github.com/openai/openai-go/shared"
)

type openaiOptions struct {
	baseURL string
	// disableCache is wired to the global LLMCache config but has no real effect:
	// OpenAI uses automatic server-side prefix caching (≥1024 tokens) with no API
	// to disable it. This field is kept for future compatibility if OpenAI adds
	// an opt-out mechanism.
	disableCache    bool
	reasoningEffort string
	extraHeaders    map[string]string
	// parseThinkTags enables extraction of <think>...</think> content from the
	// response stream, routing it as EventThinkingDelta instead of EventContentDelta.
	// Used for Ollama and similar OpenAI-compat providers that embed reasoning in
	// the content field rather than a dedicated reasoning_content extra field.
	parseThinkTags bool
	// responsesAPI forces the Responses API on (true) or off (false) for this
	// client. nil selects automatically: on for official OpenAI models served
	// from api.openai.com, off for every other endpoint.
	responsesAPI *bool
	// verbosity is the `text.verbosity` request value for gpt-5/gpt-6 models on
	// the Responses API: "low" (default when empty), "medium", "high", or "off"
	// to omit the parameter.
	verbosity string
}

type OpenAIOption func(*openaiOptions)

type openaiClient struct {
	providerOptions providerClientOptions
	options         openaiOptions
	client          openai.Client
	// responsesEligible is set by newOpenAIClient when this client may talk to
	// the Responses API (see openaiResponsesEligible). Clients built without
	// it, such as Azure's, always use Chat Completions.
	responsesEligible bool
}

type OpenAIClient ProviderClient

func newOpenAIClient(opts providerClientOptions) OpenAIClient {
	openaiOpts := openaiOptions{
		reasoningEffort: "medium",
	}
	for _, o := range opts.openaiOptions {
		o(&openaiOpts)
	}

	openaiClientOptions := []option.RequestOption{}
	if opts.apiKey != "" {
		openaiClientOptions = append(openaiClientOptions, option.WithAPIKey(opts.apiKey))
	}
	if openaiOpts.baseURL != "" {
		openaiClientOptions = append(openaiClientOptions, option.WithBaseURL(openaiOpts.baseURL))
	}

	if openaiOpts.extraHeaders != nil {
		for key, value := range openaiOpts.extraHeaders {
			openaiClientOptions = append(openaiClientOptions, option.WithHeader(key, value))
		}
	}

	if cfg := config.Get(); cfg != nil && cfg.Debug {
		// Inject the debug HTTP transport so every API call is logged to disk.
		openaiClientOptions = append(openaiClientOptions,
			option.WithHTTPClient(&http.Client{Transport: newDebugRoundTripper(nil)}))
	}

	// Per-request decoration. The extraHeaders above are fixed for the life of
	// the client; this middleware is consulted on every request, so a value
	// that varies from call to call can still reach the provider. It is a
	// pass-through when nothing installed a decorator, which is the standard
	// build.
	openaiClientOptions = append(openaiClientOptions, option.WithMiddleware(
		decoratorMiddleware(RequestInfo{
			Provider: string(opts.model.Provider),
			Model:    opts.model.APIModel,
			Agent:    opts.agent,
		})))

	// Route every event stream through Pando's SSE decoder (copilot_sse.go),
	// whatever parameters the server adds to its Content-Type: the SDK's own
	// decoder breaks on SSE keepalive comments such as ": ping".
	openaiClientOptions = append(openaiClientOptions, option.WithMiddleware(sseNormalizeMimeMiddleware))

	client := openai.NewClient(openaiClientOptions...)
	if cfg := config.Get(); cfg != nil && cfg.Debug {
		logging.Debug("Creating OpenAI client", "model", opts.model.APIModel, "baseURL", openaiOpts.baseURL)
	}
	return &openaiClient{
		providerOptions:   opts,
		options:           openaiOpts,
		client:            client,
		responsesEligible: openaiResponsesEligible(opts, openaiOpts),
	}
}

func (o *openaiClient) convertMessages(messages []message.Message) (openaiMessages []openai.ChatCompletionMessageParamUnion) {
	serverIDs := serverToolCallIDs(messages)
	// Add system message first
	if o.providerOptions.systemMessage != "" {
		openaiMessages = append(openaiMessages, openai.SystemMessage(o.providerOptions.systemMessage))
	}

	for _, msg := range messages {
		switch msg.Role {
		case message.User:
			var content []openai.ChatCompletionContentPartUnionParam
			textBlock := openai.ChatCompletionContentPartTextParam{Text: msg.Content().String()}
			content = append(content, openai.ChatCompletionContentPartUnionParam{OfText: &textBlock})
			for _, binaryContent := range msg.BinaryContent() {
				imageURL := openai.ChatCompletionContentPartImageImageURLParam{URL: binaryContent.String(models.ProviderOpenAI)}
				imageBlock := openai.ChatCompletionContentPartImageParam{ImageURL: imageURL}

				content = append(content, openai.ChatCompletionContentPartUnionParam{OfImageURL: &imageBlock})
			}

			openaiMessages = append(openaiMessages, openai.UserMessage(content))

		case message.Assistant:
			assistantMsg := openai.ChatCompletionAssistantMessageParam{
				Role: "assistant",
			}

			// Always set Content (even if empty) to avoid nil content errors
			// with providers like Ollama that require a non-nil content field.
			contentStr := msg.Content().String()

			thinking := msg.ReasoningContent().Thinking
			if thinking != "" {
				if o.options.parseThinkTags {
					// For providers using <think> tags (Ollama), re-inject the thinking
					// into the content field so multi-turn history preserves the
					// model's reasoning context exactly as it was generated.
					contentStr = "<think>" + thinking + "</think>" + contentStr
				} else {
					// For providers that use a separate reasoning_content field
					// (e.g. SiliconFlow via OpenRouter), pass it back as an extra field.
					// Without this, multi-turn conversations with thinking models return a 400 error.
					assistantMsg.WithExtraFields(map[string]any{
						"reasoning_content": thinking,
					})
				}
			}

			assistantMsg.Content = openai.ChatCompletionAssistantMessageParamContentUnion{
				OfString: openai.String(contentStr),
			}

			// Provider-executed server tool calls are not replayed (another
			// provider ran them); their synthesized results are skipped below.
			if clientCalls := ClientToolCalls(msg.ToolCalls()); len(clientCalls) > 0 {
				assistantMsg.ToolCalls = make([]openai.ChatCompletionMessageToolCallParam, len(clientCalls))
				for i, call := range clientCalls {
					args := sanitizeToolCallArguments(call.Name, call.Input)
					assistantMsg.ToolCalls[i] = openai.ChatCompletionMessageToolCallParam{
						ID:   call.ID,
						Type: "function",
						Function: openai.ChatCompletionMessageToolCallFunctionParam{
							Name:      call.Name,
							Arguments: args,
						},
					}
				}
			}

			openaiMessages = append(openaiMessages, openai.ChatCompletionMessageParamUnion{
				OfAssistant: &assistantMsg,
			})

		case message.Tool:
			// OpenAI Chat does not support media inside tool results. Collect any
			// tool-result images and inject them as a synthetic user message right
			// after, so vision models still see them (pattern used by OpenCode).
			var toolImages []openai.ChatCompletionContentPartUnionParam
			for _, result := range msg.ToolResults() {
				if serverIDs[result.ToolCallID] {
					continue
				}
				openaiMessages = append(openaiMessages,
					openai.ToolMessage(result.Content, result.ToolCallID),
				)
				if o.providerOptions.model.SupportsAttachments {
					for _, img := range result.Images {
						imageURL := openai.ChatCompletionContentPartImageImageURLParam{URL: img.String(models.ProviderOpenAI)}
						toolImages = append(toolImages, openai.ChatCompletionContentPartUnionParam{
							OfImageURL: &openai.ChatCompletionContentPartImageParam{ImageURL: imageURL},
						})
					}
				}
			}
			if len(toolImages) > 0 {
				content := []openai.ChatCompletionContentPartUnionParam{
					{OfText: &openai.ChatCompletionContentPartTextParam{Text: "Image(s) returned by the previous tool call:"}},
				}
				content = append(content, toolImages...)
				openaiMessages = append(openaiMessages, openai.UserMessage(content))
			}
		}
	}

	return
}

func (o *openaiClient) convertTools(tools []tools.BaseTool) []openai.ChatCompletionToolParam {
	openaiTools := make([]openai.ChatCompletionToolParam, len(tools))

	for i, tool := range tools {
		info := tool.Info()
		required := info.Required
		if required == nil {
			required = []string{}
		}
		openaiTools[i] = openai.ChatCompletionToolParam{
			Function: openai.FunctionDefinitionParam{
				Name:        info.Name,
				Description: openai.String(info.Description),
				Parameters: openai.FunctionParameters{
					"type":       "object",
					"properties": info.Parameters,
					"required":   required,
				},
			},
		}
	}

	return openaiTools
}

func (o *openaiClient) finishReason(reason string) message.FinishReason {
	switch reason {
	case "stop":
		return message.FinishReasonEndTurn
	case "length":
		return message.FinishReasonMaxTokens
	case "tool_calls":
		return message.FinishReasonToolUse
	case "content_filter":
		return message.FinishReasonRefusal
	default:
		return message.FinishReasonUnknown
	}
}

func (o *openaiClient) preparedParams(messages []openai.ChatCompletionMessageParamUnion, tools []openai.ChatCompletionToolParam) openai.ChatCompletionNewParams {
	params := openai.ChatCompletionNewParams{
		Model:    openai.ChatModel(o.providerOptions.model.APIModel),
		Messages: messages,
		Tools:    tools,
	}

	if o.providerOptions.model.CanReason == true {
		params.MaxCompletionTokens = openai.Int(o.providerOptions.maxTokens)
		// clampReasoningEffort has already validated the value, so pass it
		// through verbatim (including none/minimal/xhigh, which the SDK models
		// as a plain string enum).
		params.ReasoningEffort = shared.ReasoningEffort(o.options.reasoningEffort)
	} else {
		params.MaxTokens = openai.Int(o.providerOptions.maxTokens)
	}

	// For providers that route thinking via the Ollama "reasoning" field,
	// explicitly request thinking output so the model activates its reasoning mode.
	if o.options.parseThinkTags {
		params.WithExtraFields(map[string]any{"think": true})
	}

	return params
}

func (o *openaiClient) sendChat(ctx context.Context, messages []message.Message, tools []tools.BaseTool) (response *ProviderResponse, err error) {
	params := o.preparedParams(o.convertMessages(messages), o.convertTools(tools))
	applyChatResponseFormat(ctx, &params)
	cfg := config.Get()
	if cfg.Debug {
		jsonData, _ := json.Marshal(params)
		logging.Debug("Prepared messages", "messages", string(jsonData))
	}
	attempts := 0
	for {
		attempts++
		openaiResponse, err := o.client.Chat.Completions.New(
			ctx,
			params,
		)
		// If there is an error we are going to see if we can retry the call
		if err != nil {
			retry, after, retryErr := o.shouldRetry(attempts, err)
			if retryErr != nil {
				return nil, retryErr
			}
			if retry {
				logging.WarnPersist(fmt.Sprintf("Retrying due to rate limit... attempt %d of %d", attempts, o.providerOptions.retryLimit()), logging.PersistTimeArg, time.Millisecond*time.Duration(after+100))
				notify.Warn(notify.SourceLLMProvider, fmt.Sprintf("Retrying due to rate limit... attempt %d of %d", attempts, o.providerOptions.retryLimit()), 10*time.Second)
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(time.Duration(after) * time.Millisecond):
					continue
				}
			}
			return nil, retryErr
		}

		// Guard against HTTP 200 responses with an empty choices array.
		if len(openaiResponse.Choices) == 0 {
			if attempts <= o.providerOptions.retryLimit() {
				logging.Warn("OpenAI returned no choices, retrying", "model", o.providerOptions.model.APIModel, "attempt", attempts)
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(emptyChoicesBackoff(attempts)):
					continue
				}
			}
			return nil, fmt.Errorf("openai: empty response (no choices) from model %s", o.providerOptions.model.APIModel)
		}

		content := ""
		if openaiResponse.Choices[0].Message.Content != "" {
			content = openaiResponse.Choices[0].Message.Content
		}
		if o.options.parseThinkTags {
			_, content = extractThinkTags(content)
			content = filterImageTags(content)
		}

		toolCalls := o.toolCalls(*openaiResponse)
		finishReason := o.finishReason(string(openaiResponse.Choices[0].FinishReason))

		if len(toolCalls) > 0 {
			finishReason = message.FinishReasonToolUse
		}

		if cfg := config.Get(); cfg != nil && cfg.Debug {
			logging.Debug("OpenAI send completed", "model", o.providerOptions.model.APIModel, "content_length", len(content))
		}
		return &ProviderResponse{
			Content:      content,
			ToolCalls:    toolCalls,
			Usage:        o.usage(*openaiResponse),
			FinishReason: finishReason,
		}, nil
	}
}

func (o *openaiClient) streamChat(ctx context.Context, messages []message.Message, tools []tools.BaseTool) <-chan ProviderEvent {
	params := o.preparedParams(o.convertMessages(messages), o.convertTools(tools))
	applyChatResponseFormat(ctx, &params)
	params.StreamOptions = openai.ChatCompletionStreamOptionsParam{
		IncludeUsage: openai.Bool(true),
	}

	cfg := config.Get()
	if cfg.Debug {
		jsonData, _ := json.Marshal(params)
		logging.Debug("Prepared messages", "messages", string(jsonData))
	}

	attempts := 0
	eventChan := make(chan ProviderEvent)

	go func() {
		defer func() {
			if r := recover(); r != nil {
				logging.Error("OpenAI stream goroutine panic", fmt.Errorf("%v", r))
				select {
				case eventChan <- ProviderEvent{Type: EventError, Error: fmt.Errorf("stream panic: %v", r)}:
				default:
				}
				close(eventChan)
			}
		}()
		for {
			attempts++
			if cfg.Debug {
				logging.Debug("OpenAI stream started", "model", o.providerOptions.model.APIModel, "attempt", attempts)
			}
			openaiStream := o.client.Chat.Completions.NewStreaming(
				ctx,
				params,
			)

			acc := openai.ChatCompletionAccumulator{}
			currentContent := ""
			toolCalls := make([]message.ToolCall, 0)

			var thinkParser *thinkTagParser
			if o.options.parseThinkTags {
				thinkParser = &thinkTagParser{}
			}

			for openaiStream.Next() {
				chunk := openaiStream.Current()
				acc.AddChunk(chunk)

				for _, choice := range chunk.Choices {
					if choice.Delta.Content != "" {
						if thinkParser != nil {
							thinking, regular := thinkParser.feed(choice.Delta.Content)
							if thinking != "" {
								eventChan <- ProviderEvent{
									Type:     EventThinkingDelta,
									Thinking: thinking,
								}
							}
							regular = filterImageTags(regular)
							if regular != "" {
								eventChan <- ProviderEvent{
									Type:    EventContentDelta,
									Content: regular,
								}
								currentContent += regular
							}
						} else {
							eventChan <- ProviderEvent{
								Type:    EventContentDelta,
								Content: choice.Delta.Content,
							}
							currentContent += choice.Delta.Content
						}
					}
					// Capture "reasoning" (Ollama) and "reasoning_content" (SiliconFlow/OpenRouter)
					// from the raw delta JSON. Both providers route thinking tokens to a
					// dedicated field rather than embedding <think> tags in content.
					// Parsing RawJSON() directly is more reliable than ExtraFields because
					// it doesn't depend on the SDK's reflection-based unmarshalling.
					if rawDelta := choice.Delta.RawJSON(); rawDelta != "" {
						var deltaMap map[string]json.RawMessage
						if err := json.Unmarshal([]byte(rawDelta), &deltaMap); err == nil {
							for _, fieldName := range []string{"reasoning", "reasoning_content"} {
								if rcRaw, ok := deltaMap[fieldName]; ok {
									var rcStr string
									if err := json.Unmarshal(rcRaw, &rcStr); err == nil && rcStr != "" {
										logging.Debug("Thinking token received", "field", fieldName, "len", len(rcStr))
										eventChan <- ProviderEvent{
											Type:     EventThinkingDelta,
											Thinking: rcStr,
										}
									}
								}
							}
						}
					}
				}
			}

			// Flush any partial tag buffered at the end of the stream.
			if thinkParser != nil {
				thinking, regular := thinkParser.flush()
				if thinking != "" {
					eventChan <- ProviderEvent{Type: EventThinkingDelta, Thinking: thinking}
				}
				regular = filterImageTags(regular)
				if regular != "" {
					eventChan <- ProviderEvent{Type: EventContentDelta, Content: regular}
					currentContent += regular
				}
			}

			err := openaiStream.Err()
			if err == nil || errors.Is(err, io.EOF) {
				// Stream completed successfully.
				// Guard against empty choices (e.g. Ollama returning zero tokens when
				// the model is overloaded or cannot handle the request).
				if len(acc.ChatCompletion.Choices) == 0 {
					logging.Warn("OpenAI stream completed with no choices", "model", o.providerOptions.model.APIModel)
					eventChan <- ProviderEvent{Type: EventComplete, Response: &ProviderResponse{
						Content:      currentContent,
						ToolCalls:    toolCalls,
						Usage:        o.usage(acc.ChatCompletion),
						FinishReason: message.FinishReasonUnknown,
					}}
					close(eventChan)
					return
				}
				finishReason := o.finishReason(string(acc.ChatCompletion.Choices[0].FinishReason))
				if len(acc.ChatCompletion.Choices[0].Message.ToolCalls) > 0 {
					toolCalls = append(toolCalls, o.toolCalls(acc.ChatCompletion)...)
				}
				if len(toolCalls) > 0 {
					finishReason = message.FinishReasonToolUse
				}

				if cfg.Debug {
					logging.Debug("OpenAI stream completed", "model", o.providerOptions.model.APIModel, "finishReason", finishReason, "toolCallCount", len(toolCalls))
				}
				eventChan <- ProviderEvent{
					Type: EventComplete,
					Response: &ProviderResponse{
						Content:      currentContent,
						ToolCalls:    toolCalls,
						Usage:        o.usage(acc.ChatCompletion),
						FinishReason: finishReason,
					},
				}
				close(eventChan)
				return
			}

			// If there is an error we are going to see if we can retry the call
			retry, after, retryErr := o.shouldRetry(attempts, err)
			if retryErr != nil {
				eventChan <- ProviderEvent{Type: EventError, Error: retryErr}
				close(eventChan)
				return
			}
			if retry {
				logging.WarnPersist(fmt.Sprintf("Retrying due to rate limit... attempt %d of %d", attempts, o.providerOptions.retryLimit()), logging.PersistTimeArg, time.Millisecond*time.Duration(after+100))
				notify.Warn(notify.SourceLLMProvider, fmt.Sprintf("Retrying due to rate limit... attempt %d of %d", attempts, o.providerOptions.retryLimit()), 10*time.Second)
				select {
				case <-ctx.Done():
					// context cancelled
					if ctx.Err() == nil {
						eventChan <- ProviderEvent{Type: EventError, Error: ctx.Err()}
					}
					close(eventChan)
					return
				case <-time.After(time.Duration(after) * time.Millisecond):
					continue
				}
			}
			if retryErr != nil {
				notify.Error(notify.SourceLLMProvider, retryErr.Error())
			}
			eventChan <- ProviderEvent{Type: EventError, Error: retryErr}
			close(eventChan)
			return
		}
	}()

	return eventChan
}

func (o *openaiClient) shouldRetry(attempts int, err error) (bool, int64, error) {
	var apierr *openai.Error
	if !errors.As(err, &apierr) {
		return false, 0, err
	}

	if apierr.StatusCode == 413 {
		return false, 0, fmt.Errorf("request too large: the conversation context exceeds the model's token limit. Try starting a new session or switching to a model with a larger context window. Details: %s", apierr.Message)
	}

	if apierr.StatusCode != 429 && apierr.StatusCode != 500 {
		return false, 0, err
	}

	if cfg := config.Get(); cfg != nil && cfg.Debug {
		logging.Debug("OpenAI retry evaluation", "attempts", attempts, "statusCode", apierr.StatusCode)
	}

	if attempts > o.providerOptions.retryLimit() {
		return false, 0, fmt.Errorf("maximum retry attempts reached for rate limit: %d retries", o.providerOptions.retryLimit())
	}

	retryMs := 0
	retryAfterValues := apierr.Response.Header.Values("Retry-After")

	backoffMs := 2000 * (1 << (attempts - 1))
	jitterMs := int(float64(backoffMs) * 0.2)
	retryMs = backoffMs + jitterMs
	if len(retryAfterValues) > 0 {
		if _, err := fmt.Sscanf(retryAfterValues[0], "%d", &retryMs); err == nil {
			retryMs = retryMs * 1000
		}
	}
	return true, int64(retryMs), nil
}

func (o *openaiClient) toolCalls(completion openai.ChatCompletion) []message.ToolCall {
	var toolCalls []message.ToolCall

	if len(completion.Choices) > 0 && len(completion.Choices[0].Message.ToolCalls) > 0 {
		for _, call := range completion.Choices[0].Message.ToolCalls {
			toolCall := message.ToolCall{
				ID:       call.ID,
				Name:     call.Function.Name,
				Input:    call.Function.Arguments,
				Type:     "function",
				Finished: true,
			}
			toolCalls = append(toolCalls, toolCall)
		}
	}

	return toolCalls
}

func (o *openaiClient) usage(completion openai.ChatCompletion) TokenUsage {
	cachedTokens := completion.Usage.PromptTokensDetails.CachedTokens
	inputTokens := completion.Usage.PromptTokens - cachedTokens

	return TokenUsage{
		InputTokens:         inputTokens,
		OutputTokens:        completion.Usage.CompletionTokens,
		CacheCreationTokens: 0, // OpenAI doesn't provide this directly
		CacheReadTokens:     cachedTokens,
		ReasoningTokens:     completion.Usage.CompletionTokensDetails.ReasoningTokens,
	}
}

func WithOpenAIBaseURL(baseURL string) OpenAIOption {
	return func(options *openaiOptions) {
		options.baseURL = baseURL
	}
}

// WithOpenAIResponsesAPI forces the Responses API on or off for the client,
// overriding the automatic choice (on only for official OpenAI reasoning/GPT-5+
// models on api.openai.com).
func WithOpenAIResponsesAPI(enabled bool) OpenAIOption {
	return func(options *openaiOptions) {
		options.responsesAPI = &enabled
	}
}

// WithOpenAIVerbosity sets the Responses API `text.verbosity` for gpt-5/gpt-6
// models: "low" (default), "medium", "high", or "off" to omit it.
func WithOpenAIVerbosity(verbosity string) OpenAIOption {
	return func(options *openaiOptions) {
		options.verbosity = strings.ToLower(strings.TrimSpace(verbosity))
	}
}

func WithOpenAIExtraHeaders(headers map[string]string) OpenAIOption {
	return func(options *openaiOptions) {
		options.extraHeaders = headers
	}
}

// WithOpenAIDisableCache sets the disableCache flag for OpenAI providers.
// NOTE: OpenAI uses automatic server-side caching that cannot be disabled via API.
// This option has no effect today but is kept for future compatibility.
func WithOpenAIDisableCache() OpenAIOption {
	return func(options *openaiOptions) {
		options.disableCache = true
	}
}

// WithThinkTagParsing enables extraction of <think>...</think> content from
// the response stream. Thinking tokens are routed as EventThinkingDelta events
// and stripped from the regular content. Intended for Ollama and other
// OpenAI-compat providers that embed reasoning in the content field.
func WithThinkTagParsing() OpenAIOption {
	return func(options *openaiOptions) {
		options.parseThinkTags = true
	}
}

func WithReasoningEffort(effort string) OpenAIOption {
	return func(options *openaiOptions) {
		options.reasoningEffort = clampReasoningEffort(effort)
	}
}

// clampReasoningEffort accepts the union of effort values OpenAI-style models
// expose (none/minimal/low/medium/high/xhigh/max; GPT-6 adds "max") and falls
// back to "medium" only for a value outside that set. The agent layer has
// already resolved a valid, model-specific value, so this is a last-resort
// safety net, not a per-model filter.
func clampReasoningEffort(effort string) string {
	switch effort {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max":
		return effort
	case "":
		return "medium"
	default:
		logging.Warn("Invalid reasoning effort, using default: medium")
		return "medium"
	}
}
