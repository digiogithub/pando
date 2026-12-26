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
	// No default effort: reasoning_effort is only sent when the caller chose
	// one and the model accepts it (see reasoningEffortParam).
	openaiOpts := openaiOptions{}
	for _, o := range opts.openaiOptions {
		o(&openaiOpts)
	}

	// Pando's retry loop (retry.go) is the only retry layer; the SDK's own
	// retries would multiply every attempt by three.
	openaiClientOptions := []option.RequestOption{option.WithMaxRetries(0)}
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
	responsesEligible := openaiResponsesEligible(opts, openaiOpts)
	if responsesEligible && opts.model.CanReason && openaiOpts.reasoningEffort == "" {
		// The Responses API request always names an effort for reasoning
		// models; use the model's own default when the caller set none.
		openaiOpts.reasoningEffort = models.DefaultReasoningEffort(opts.model)
	}
	return &openaiClient{
		providerOptions:   opts,
		options:           openaiOpts,
		client:            client,
		responsesEligible: responsesEligible,
	}
}

func (o *openaiClient) convertMessages(messages []message.Message) (openaiMessages []openai.ChatCompletionMessageParamUnion) {
	serverIDs := serverToolCallIDs(messages)
	cacheControl := o.openRouterCacheControl()
	// Add system message first
	if o.providerOptions.systemMessage != "" {
		if cacheControl {
			part := openai.ChatCompletionContentPartTextParam{Text: o.providerOptions.systemMessage}
			part.WithExtraFields(ephemeralCacheControl())
			openaiMessages = append(openaiMessages, openai.SystemMessage([]openai.ChatCompletionContentPartTextParam{part}))
		} else {
			openaiMessages = append(openaiMessages, openai.SystemMessage(o.providerOptions.systemMessage))
		}
	}

	lastUser := -1
	if cacheControl {
		for i := len(messages) - 1; i >= 0; i-- {
			if messages[i].Role == message.User {
				lastUser = i
				break
			}
		}
	}

	for i, msg := range messages {
		switch msg.Role {
		case message.User:
			var content []openai.ChatCompletionContentPartUnionParam
			textBlock := openai.ChatCompletionContentPartTextParam{Text: msg.Content().String()}
			if i == lastUser {
				// Second breakpoint: everything up to the newest user turn
				// is reused by the next request of the agent loop.
				textBlock.WithExtraFields(ephemeralCacheControl())
			}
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

			if extra := o.reasoningReplayFields(msg); len(extra) > 0 {
				assistantMsg.WithExtraFields(extra)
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
		if effort := o.reasoningEffortParam(); effort != "" {
			// clampReasoningEffort has already validated the value, so pass
			// it through verbatim (including none/minimal/xhigh/default,
			// which the SDK models as a plain string enum).
			params.ReasoningEffort = shared.ReasoningEffort(effort)
		}
	} else {
		params.MaxTokens = openai.Int(o.providerOptions.maxTokens)
	}

	extra := map[string]any{}
	if o.providerOptions.model.Provider == models.ProviderOpenRouter {
		// Report the request cost in usage (usage.cost).
		extra["usage"] = map[string]any{"include": true}
		if len(tools) > 0 {
			// Route only to upstream providers that honour every request
			// parameter, tools included; otherwise OpenRouter may pick one
			// that silently drops them.
			extra["provider"] = map[string]any{"require_parameters": true}
		}
	}
	if len(extra) > 0 {
		params.WithExtraFields(extra)
	}

	return params
}

// reasoningEffortParam is the reasoning_effort value to send, or "" to omit
// the parameter: when no effort was chosen, or when the model does not take
// one (xAI grok-4 family, most Groq models), where sending it is a 400.
func (o *openaiClient) reasoningEffortParam() string {
	effort := o.options.reasoningEffort
	if effort == "" {
		return ""
	}
	model := o.providerOptions.model
	if !models.ReasoningEffortParamSupported(model) {
		return ""
	}
	if efforts := models.ReasoningEffortsFor(model); len(efforts) > 0 {
		if normalized := models.NormalizeReasoningEffort(model, effort); normalized != "" {
			return normalized
		}
		// A value the model does not list (an account-wide setting applied
		// to a different model): fall back to the model's own default.
		return models.DefaultReasoningEffort(model)
	}
	return effort
}

// requestOptions returns per-request options: xAI routes requests that share
// x-grok-conv-id to the same server, which keeps its prompt cache warm.
func (o *openaiClient) requestOptions(ctx context.Context) []option.RequestOption {
	if o.providerOptions.model.Provider != models.ProviderXAI {
		return nil
	}
	sid, _ := ctx.Value(tools.SessionIDContextKey).(string)
	if sid = strings.TrimSpace(sid); sid == "" {
		return nil
	}
	return []option.RequestOption{option.WithHeader("x-grok-conv-id", sid)}
}

// resolveToolCalls applies the finish-reason rules shared with Copilot: a
// response cut by max_tokens loses the tool calls whose JSON arguments were
// truncated (repairing and executing them would write truncated files), calls
// without ID or name are dropped, and the turn only becomes ToolUse when
// complete calls remain. Otherwise the max_tokens finish is kept so the agent
// can continue the answer.
func resolveToolCalls(toolCalls []message.ToolCall, finishReason message.FinishReason) ([]message.ToolCall, message.FinishReason) {
	if finishReason == message.FinishReasonMaxTokens {
		toolCalls = dropTruncatedToolCalls(toolCalls)
	}
	toolCalls = dropIncompleteToolCalls(toolCalls)
	if len(toolCalls) > 0 {
		finishReason = message.FinishReasonToolUse
	}
	return toolCalls, finishReason
}

func (o *openaiClient) sendChat(ctx context.Context, messages []message.Message, tools []tools.BaseTool) (response *ProviderResponse, err error) {
	params := o.preparedParams(o.convertMessages(messages), o.convertTools(tools))
	applyChatResponseFormat(ctx, &params)
	reqOpts := o.requestOptions(ctx)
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
			reqOpts...,
		)
		// If there is an error we are going to see if we can retry the call
		if err != nil {
			retry, after, retryErr := o.retryDecision(attempts, err, true)
			if retry {
				o.warnRetry(attempts, after)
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

		toolCalls, finishReason := resolveToolCalls(o.toolCalls(*openaiResponse),
			o.finishReason(string(openaiResponse.Choices[0].FinishReason)))
		if o.providerOptions.model.Provider == models.ProviderOpenRouter {
			details := reasoningDetailsFromMessage(openaiResponse.Choices[0].Message.RawJSON())
			attachReasoningDetails(toolCalls, o.providerOptions.model.APIModel, details)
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

func (o *openaiClient) warnRetry(attempts int, afterMs int64) {
	msg := fmt.Sprintf("Retrying after a transient provider error... attempt %d of %d", attempts, o.providerOptions.retryLimit())
	logging.WarnPersist(msg, logging.PersistTimeArg, time.Millisecond*time.Duration(afterMs+100))
	notify.Warn(notify.SourceLLMProvider, msg, 10*time.Second)
}

func (o *openaiClient) streamChat(ctx context.Context, messages []message.Message, tools []tools.BaseTool) <-chan ProviderEvent {
	params := o.preparedParams(o.convertMessages(messages), o.convertTools(tools))
	applyChatResponseFormat(ctx, &params)
	params.StreamOptions = openai.ChatCompletionStreamOptionsParam{
		IncludeUsage: openai.Bool(true),
	}
	reqOpts := o.requestOptions(ctx)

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
		// emitted turns true once any delta reached the caller. From then on
		// the request is never retried: a new request would stream the same
		// text again and the UI would show it twice.
		emitted := false
		emit := func(ev ProviderEvent) {
			emitted = true
			eventChan <- ev
		}
		for {
			attempts++
			if cfg.Debug {
				logging.Debug("OpenAI stream started", "model", o.providerOptions.model.APIModel, "attempt", attempts)
			}
			openaiStream := o.client.Chat.Completions.NewStreaming(
				ctx,
				params,
				reqOpts...,
			)

			acc := openai.ChatCompletionAccumulator{}
			currentContent := ""
			toolCalls := make([]message.ToolCall, 0)
			var details reasoningDetailsAccumulator
			usageRaw := ""

			var thinkParser *thinkTagParser
			if o.options.parseThinkTags {
				thinkParser = &thinkTagParser{}
			}

			for openaiStream.Next() {
				chunk := openaiStream.Current()
				acc.AddChunk(chunk)
				if raw := chunk.Usage.RawJSON(); raw != "" {
					usageRaw = raw
				}

				for _, choice := range chunk.Choices {
					if choice.Delta.Content != "" {
						if thinkParser != nil {
							thinking, regular := thinkParser.feed(choice.Delta.Content)
							if thinking != "" {
								emit(ProviderEvent{
									Type:     EventThinkingDelta,
									Thinking: thinking,
								})
							}
							regular = filterImageTags(regular)
							if regular != "" {
								emit(ProviderEvent{
									Type:    EventContentDelta,
									Content: regular,
								})
								currentContent += regular
							}
						} else {
							emit(ProviderEvent{
								Type:    EventContentDelta,
								Content: choice.Delta.Content,
							})
							currentContent += choice.Delta.Content
						}
					}
					// Capture "reasoning" (Ollama, Groq, OpenRouter) and
					// "reasoning_content" (DeepSeek, SiliconFlow, xAI) from
					// the raw delta JSON, plus OpenRouter's structured
					// reasoning_details. Parsing RawJSON() directly is more
					// reliable than ExtraFields because it doesn't depend on
					// the SDK's reflection-based unmarshalling.
					if rawDelta := choice.Delta.RawJSON(); rawDelta != "" {
						var deltaMap map[string]json.RawMessage
						if err := json.Unmarshal([]byte(rawDelta), &deltaMap); err == nil {
							for _, fieldName := range []string{"reasoning", "reasoning_content"} {
								if rcRaw, ok := deltaMap[fieldName]; ok {
									var rcStr string
									if err := json.Unmarshal(rcRaw, &rcStr); err == nil && rcStr != "" {
										emit(ProviderEvent{
											Type:     EventThinkingDelta,
											Thinking: rcStr,
										})
									}
								}
							}
							if rd, ok := deltaMap["reasoning_details"]; ok {
								details.add(rd)
							}
						}
					}
				}
			}

			// Flush any partial tag buffered at the end of the stream.
			if thinkParser != nil {
				thinking, regular := thinkParser.flush()
				if thinking != "" {
					emit(ProviderEvent{Type: EventThinkingDelta, Thinking: thinking})
				}
				regular = filterImageTags(regular)
				if regular != "" {
					emit(ProviderEvent{Type: EventContentDelta, Content: regular})
					currentContent += regular
				}
			}

			err := openaiStream.Err()
			if err == nil || errors.Is(err, io.EOF) {
				usage := o.usage(acc.ChatCompletion)
				if cost, ok := usageCost(usageRaw); ok {
					usage.CostUSD = cost
				}
				// Stream completed successfully.
				// Guard against empty choices (e.g. Ollama returning zero tokens when
				// the model is overloaded or cannot handle the request).
				if len(acc.ChatCompletion.Choices) == 0 {
					logging.Warn("OpenAI stream completed with no choices", "model", o.providerOptions.model.APIModel)
					eventChan <- ProviderEvent{Type: EventComplete, Response: &ProviderResponse{
						Content:      currentContent,
						ToolCalls:    toolCalls,
						Usage:        usage,
						FinishReason: message.FinishReasonUnknown,
					}}
					close(eventChan)
					return
				}
				if len(acc.ChatCompletion.Choices[0].Message.ToolCalls) > 0 {
					toolCalls = append(toolCalls, o.toolCalls(acc.ChatCompletion)...)
				}
				toolCalls, finishReason := resolveToolCalls(toolCalls,
					o.finishReason(string(acc.ChatCompletion.Choices[0].FinishReason)))
				if o.providerOptions.model.Provider == models.ProviderOpenRouter {
					attachReasoningDetails(toolCalls, o.providerOptions.model.APIModel, details.json())
				}

				if cfg.Debug {
					logging.Debug("OpenAI stream completed", "model", o.providerOptions.model.APIModel, "finishReason", finishReason, "toolCallCount", len(toolCalls))
				}
				eventChan <- ProviderEvent{
					Type: EventComplete,
					Response: &ProviderResponse{
						Content:      currentContent,
						ToolCalls:    toolCalls,
						Usage:        usage,
						FinishReason: finishReason,
					},
				}
				close(eventChan)
				return
			}

			// If there is an error we are going to see if we can retry the
			// call; only while nothing was emitted (see emitted above).
			retry, after, retryErr := o.retryDecision(attempts, err, !emitted)
			if retry {
				o.warnRetry(attempts, after)
				select {
				case <-ctx.Done():
					eventChan <- ProviderEvent{Type: EventError, Error: ctx.Err()}
					close(eventChan)
					return
				case <-time.After(time.Duration(after) * time.Millisecond):
					continue
				}
			}
			if retryErr == nil {
				retryErr = err
			}
			if ctx.Err() == nil {
				notify.Error(notify.SourceLLMProvider, retryErr.Error())
			}
			eventChan <- ProviderEvent{Type: EventError, Error: retryErr}
			close(eventChan)
			return
		}
	}()

	return eventChan
}

// shouldRetry is the retry decision for requests whose failure cannot have
// emitted anything (HTTP status errors, connection set-up). It is shared with
// the Responses API path, which tracks emission itself.
func (o *openaiClient) shouldRetry(attempts int, err error) (bool, int64, error) {
	return o.retryDecision(attempts, err, false)
}

// retryDecision applies the shared retry policy (retry.go). streamSafe is
// true when nothing reached the caller yet, so mid-stream failures (reset
// connections, SSE error events) may be retried as well.
func (o *openaiClient) retryDecision(attempts int, err error, streamSafe bool) (bool, int64, error) {
	r := retryRequest{
		attempts:   attempts,
		limit:      o.providerOptions.retryLimit(),
		err:        err,
		streamSafe: streamSafe,
	}
	var apierr *openai.Error
	if errors.As(err, &apierr) && apierr != nil {
		if apierr.StatusCode == 413 {
			return false, 0, fmt.Errorf("request too large: the conversation context exceeds the model's token limit. Try starting a new session or switching to a model with a larger context window. Details: %s", apierr.Message)
		}
		r.status = apierr.StatusCode
		if apierr.Response != nil {
			r.header = apierr.Response.Header
		}
	}
	if cfg := config.Get(); cfg != nil && cfg.Debug {
		logging.Debug("OpenAI retry evaluation", "attempts", attempts, "statusCode", r.status, "streamSafe", streamSafe)
	}
	retry, wait, rerr := decideRetry(r, retryExhaustedError(r.limit))
	return retry, wait.Milliseconds(), rerr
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

	usage := TokenUsage{
		InputTokens:         inputTokens,
		OutputTokens:        completion.Usage.CompletionTokens,
		CacheCreationTokens: 0, // OpenAI doesn't provide this directly
		CacheReadTokens:     cachedTokens,
		ReasoningTokens:     completion.Usage.CompletionTokensDetails.ReasoningTokens,
	}
	if cost, ok := usageCost(completion.Usage.RawJSON()); ok {
		usage.CostUSD = cost
	}
	return usage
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
		options.reasoningEffort = clampOpenAIReasoningEffort(effort)
	}
}

// clampReasoningEffort accepts the union of effort values OpenAI-style models
// expose (none/minimal/low/medium/high/xhigh/max; GPT-6 adds "max") and falls
// back to "medium" only for a value outside that set. The agent layer has
// already resolved a valid, model-specific value, so this is a last-resort
// safety net, not a per-model filter. Copilot uses it as is.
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

// clampOpenAIReasoningEffort is the OpenAI-client variant: it also accepts
// "default" (Groq qwen3), and an empty or unknown value yields "", which
// omits reasoning_effort so the provider applies its own default.
func clampOpenAIReasoningEffort(effort string) string {
	effort = strings.ToLower(strings.TrimSpace(effort))
	switch effort {
	case "":
		return ""
	case "default":
		return effort
	}
	if clampReasoningEffort(effort) == effort {
		return effort
	}
	return ""
}
