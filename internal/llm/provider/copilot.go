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

	"github.com/digiogithub/pando/internal/auth"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	toolsPkg "github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/notify"
	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
	"github.com/openai/openai-go/responses"
	"github.com/openai/openai-go/shared"
)

type copilotOptions struct {
	reasoningEffort string
	extraHeaders    map[string]string
	bearerToken     string
	baseURL         string
	// interactionType is sent as X-Interaction-Type; empty means the agent loop.
	interactionType string
	// utilityModel, when set, is tried first for non-streaming requests. It is
	// Copilot's free utility model, used for session titles.
	utilityModel string
	// messagesEndpoint routes Claude models advertising /v1/messages to
	// Copilot's Messages endpoint (copilot_messages.go); nil = env default.
	messagesEndpoint *bool
}

type CopilotOption func(*copilotOptions)

type copilotClient struct {
	providerOptions providerClientOptions
	options         copilotOptions
	client          openai.Client
	baseURL         string
	// sourceToken is the GitHub OAuth token the bearer token was derived from.
	// Exchanged Copilot API tokens are short lived (~30 min), so it is kept to
	// re-run the exchange when the current one is about to expire.
	sourceToken   string
	enterpriseURL string
	// autoSessionToken unlocks the model Copilot's Auto router picked for this
	// request. It is only set on the per-request copy made by forRequest.
	autoSessionToken string
	// messagesClients caches the Anthropic clients used for /v1/messages.
	messagesClients *copilotMessagesClients
}

type CopilotClient ProviderClient

func (c *copilotClient) isAnthropicModel() bool {
	return models.IsCopilotAnthropicModel(c.providerOptions.model.APIModel)
}

func (c *copilotClient) isResponsesAPIModel() bool {
	return models.CopilotModelUsesResponsesAPI(c.providerOptions.model)
}

// copilotCredentials holds everything needed to talk to the Copilot API, plus
// the source OAuth token so the short-lived bearer can be renewed later.
type copilotCredentials struct {
	sourceToken   string
	bearerToken   string
	baseURL       string
	enterpriseURL string
}

func loadCopilotCredentials(savedToken, configuredBaseURL string) (copilotCredentials, error) {
	token := strings.TrimSpace(savedToken)
	enterpriseURL := ""

	if token == "" {
		loaded, err := auth.LoadGitHubOAuthToken()
		if err != nil {
			return copilotCredentials{}, err
		}
		token = loaded
		if session, err := auth.LoadCopilotSession(); err == nil && session != nil {
			enterpriseURL = session.EnterpriseURL
		}
	}

	bearer, baseURL := resolveCopilotAccess(token, enterpriseURL, configuredBaseURL)
	return copilotCredentials{
		sourceToken:   token,
		bearerToken:   bearer,
		baseURL:       baseURL,
		enterpriseURL: enterpriseURL,
	}, nil
}

// resolveCopilotAccess swaps the GitHub OAuth token for a short-lived Copilot
// API token. That exchanged token is what unlocks the seat's organization BYOK
// custom models and the per-seat API host; when the exchange fails it degrades
// to the raw token and the default host, i.e. the previous behaviour.
func resolveCopilotAccess(token, enterpriseURL, configuredBaseURL string) (string, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return auth.ResolveCopilotAPIAccess(ctx, token, enterpriseURL, configuredBaseURL)
}

func newCopilotOpenAIClient(accessToken, baseURL string, headers map[string]string) openai.Client {
	options := []option.RequestOption{
		// Pando's retry loop (retry.go) is the only retry layer.
		option.WithMaxRetries(0),
		option.WithBaseURL(baseURL),
		option.WithAPIKey(accessToken),
		option.WithMiddleware(sseNormalizeMimeMiddleware),
	}
	for key, value := range headers {
		options = append(options, option.WithHeader(key, value))
	}
	if cfg := config.Get(); cfg != nil && cfg.Debug {
		// Inject the debug HTTP transport so every API call is logged to disk.
		options = append(options,
			option.WithHTTPClient(&http.Client{Transport: newDebugRoundTripper(nil)}))
	}
	return openai.NewClient(options...)
}

// Copilot's X-Interaction-Type vocabulary: the agent loop is the default, and
// the other values mark requests the user did not directly ask for.
const (
	CopilotInteractionAgent      = "conversation-agent"
	CopilotInteractionSubagent   = "conversation-subagent"
	CopilotInteractionBackground = "conversation-background"
	CopilotInteractionCompaction = "conversation-compaction"
)

func (c *copilotClient) interactionType() string {
	if c.options.interactionType != "" {
		return c.options.interactionType
	}
	return CopilotInteractionAgent
}

// copilotInteractionID is the session the request belongs to, so Copilot can
// group the turns of one conversation.
func copilotInteractionID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	sessionID, _ := ctx.Value(toolsPkg.SessionIDContextKey).(string)
	return strings.TrimSpace(sessionID)
}

func (c *copilotClient) requestHeaders(ctx context.Context, messages []message.Message) map[string]string {
	headers := auth.CopilotClientHeaders()
	headers["Openai-Intent"] = "conversation-edits"

	interaction := c.interactionType()
	headers["X-Interaction-Type"] = interaction
	if id := copilotInteractionID(ctx); id != "" {
		headers["X-Interaction-Id"] = id
	}
	// Subagent, title and compaction requests are agent-initiated whatever the
	// last message is; the agent loop decides from the conversation.
	if interaction != CopilotInteractionAgent {
		headers["x-initiator"] = "agent"
	} else {
		headers["x-initiator"] = c.initiator(messages)
	}
	if c.autoSessionToken != "" {
		headers["Copilot-Session-Token"] = c.autoSessionToken
	}
	if c.hasVisionInput(messages) {
		headers["Copilot-Vision-Request"] = "true"
	}
	if c.isAnthropicModel() {
		// GitHub Copilot's /v1/messages shim does not support the
		// fine-grained-tool-streaming beta feature. Using only the
		// interleaved-thinking beta matches what the opencode reference
		// implementation sends (see copilot.ts chat.headers hook).
		headers["anthropic-beta"] = "interleaved-thinking-2025-05-14"
	}
	for key, value := range c.options.extraHeaders {
		headers[key] = value
	}
	return headers
}

func (c *copilotClient) requestClient(ctx context.Context, messages []message.Message) openai.Client {
	c.refreshBearerToken()
	return newCopilotOpenAIClient(c.options.bearerToken, c.baseURL, c.requestHeaders(ctx, messages))
}

// refreshBearerToken renews the exchanged Copilot API token when it is close to
// expiring. auth caches the exchange, so this is a no-op lookup for the vast
// majority of calls and never touches the network while the token is valid.
func (c *copilotClient) refreshBearerToken() {
	if c.sourceToken == "" || !auth.IsCopilotAPIToken(c.options.bearerToken) {
		return
	}
	bearer, baseURL := resolveCopilotAccess(c.sourceToken, c.enterpriseURL, c.options.baseURL)
	if strings.TrimSpace(bearer) == "" || bearer == c.options.bearerToken {
		return
	}
	c.options.bearerToken = bearer
	c.baseURL = baseURL
	c.client = newCopilotOpenAIClient(bearer, baseURL, c.requestHeaders(context.Background(), nil))
}

func (c *copilotClient) initiator(messages []message.Message) string {
	for idx := len(messages) - 1; idx >= 0; idx-- {
		switch messages[idx].Role {
		case message.User:
			return "user"
		case message.Assistant, message.Tool:
			return "agent"
		}
	}
	return "user"
}

func (c *copilotClient) hasVisionInput(messages []message.Message) bool {
	for _, msg := range messages {
		if msg.Role == message.User && len(msg.BinaryContent()) > 0 {
			return true
		}
	}
	return false
}

func (c *copilotClient) reloadCredentials() bool {
	creds, err := loadCopilotCredentials("", c.options.baseURL)
	if err != nil || strings.TrimSpace(creds.bearerToken) == "" {
		return false
	}
	if creds.bearerToken == c.options.bearerToken && creds.baseURL == c.baseURL {
		return false
	}
	c.options.bearerToken = creds.bearerToken
	c.baseURL = creds.baseURL
	c.sourceToken = creds.sourceToken
	c.enterpriseURL = creds.enterpriseURL
	c.client = newCopilotOpenAIClient(creds.bearerToken, creds.baseURL, c.requestHeaders(context.Background(), nil))
	if cfg := config.Get(); cfg != nil && cfg.Debug {
		logging.Debug("Copilot credentials reloaded", "baseURL", creds.baseURL)
	}
	return true
}

func newCopilotClient(opts providerClientOptions) CopilotClient {
	copilotOpts := copilotOptions{
		reasoningEffort: "medium",
	}
	// Apply copilot-specific options
	for _, o := range opts.copilotOptions {
		o(&copilotOpts)
	}

	creds, err := loadCopilotCredentials(copilotOpts.bearerToken, copilotOpts.baseURL)
	if err != nil {
		logging.Error("GitHub Copilot login is required. Run `pando auth copilot login` or provide a compatible GitHub token.", "error", err)
		return &copilotClient{providerOptions: opts, options: copilotOpts, baseURL: auth.CopilotAPIBaseURL("")}
	}

	bearerToken := creds.bearerToken
	baseURL := creds.baseURL
	copilotOpts.bearerToken = bearerToken

	// Verify that the Copilot models API is accessible before creating the client
	err = auth.CheckCopilotModelsAPI(bearerToken, baseURL)
	if err != nil && bearerToken != creds.sourceToken {
		// The exchanged Copilot API token (or the host it advertised) was
		// rejected: fall back to the legacy raw OAuth token against the default
		// host rather than disabling the provider.
		legacyBaseURL := strings.TrimSpace(copilotOpts.baseURL)
		if legacyBaseURL == "" {
			legacyBaseURL = auth.CopilotAPIBaseURL(creds.enterpriseURL)
		}
		if legacyErr := auth.CheckCopilotModelsAPI(creds.sourceToken, legacyBaseURL); legacyErr == nil {
			logging.Warn("Copilot API token exchange rejected; falling back to the raw GitHub token", "error", err)
			bearerToken = creds.sourceToken
			baseURL = legacyBaseURL
			copilotOpts.bearerToken = bearerToken
			err = nil
		}
	}
	if err != nil {
		logging.Error("Copilot models API is not accessible. Disabling Copilot provider.", "error", err)
		// Disable the Copilot provider in configuration
		if cfg := config.Get(); cfg != nil {
			if providerCfg, ok := cfg.Providers[models.ProviderCopilot]; ok {
				providerCfg.Disabled = true
				cfg.Providers[models.ProviderCopilot] = providerCfg
			}
		}
		return &copilotClient{providerOptions: opts, options: copilotOpts, baseURL: baseURL}
	}

	built := &copilotClient{
		providerOptions: opts,
		options:         copilotOpts,
		baseURL:         baseURL,
		sourceToken:     creds.sourceToken,
		enterpriseURL:   creds.enterpriseURL,
	}
	built.client = newCopilotOpenAIClient(bearerToken, baseURL, built.requestHeaders(context.Background(), nil))
	if cfg := config.Get(); cfg != nil && cfg.Debug {
		logging.Debug("Copilot client created", "model", opts.model.APIModel, "baseURL", baseURL)
	}
	return built
}

func (c *copilotClient) convertMessages(messages []message.Message) (copilotMessages []openai.ChatCompletionMessageParamUnion) {
	// Add system message first
	if c.providerOptions.systemMessage != "" {
		copilotMessages = append(copilotMessages, openai.SystemMessage(c.providerOptions.systemMessage))
	}
	replayable := replayableToolCallIDs(messages)

	for _, msg := range messages {
		switch msg.Role {
		case message.User:
			var content []openai.ChatCompletionContentPartUnionParam
			textBlock := openai.ChatCompletionContentPartTextParam{Text: msg.Content().String()}
			content = append(content, openai.ChatCompletionContentPartUnionParam{OfText: &textBlock})

			for _, binaryContent := range msg.BinaryContent() {
				imageURL := openai.ChatCompletionContentPartImageImageURLParam{URL: binaryContent.String(models.ProviderCopilot)}
				imageBlock := openai.ChatCompletionContentPartImageParam{ImageURL: imageURL}
				content = append(content, openai.ChatCompletionContentPartUnionParam{OfImageURL: &imageBlock})
			}

			copilotMessages = append(copilotMessages, openai.UserMessage(content))

		case message.Assistant:
			assistantMsg := openai.ChatCompletionAssistantMessageParam{
				Role: "assistant",
			}

			if msg.Content().String() != "" {
				assistantMsg.Content = openai.ChatCompletionAssistantMessageParamContentUnion{
					OfString: openai.String(msg.Content().String()),
				}
			}

			// Pass reasoning_content back for providers that require it (e.g. SiliconFlow via OpenRouter).
			// Without this, multi-turn conversations with thinking models return a 400 error.
			if thinking := msg.ReasoningContent().Thinking; thinking != "" {
				assistantMsg.WithExtraFields(map[string]any{
					"reasoning_content": thinking,
				})
			}

			for _, call := range msg.ToolCalls() {
				if !isReplayableToolCall(call) {
					continue
				}
				assistantMsg.ToolCalls = append(assistantMsg.ToolCalls, openai.ChatCompletionMessageToolCallParam{
					ID:   call.ID,
					Type: "function",
					Function: openai.ChatCompletionMessageToolCallFunctionParam{
						Name:      call.Name,
						Arguments: sanitizeToolCallArguments(call.Name, call.Input),
					},
				})
			}
			if msg.Content().String() == "" && len(assistantMsg.ToolCalls) == 0 {
				continue
			}

			copilotMessages = append(copilotMessages, openai.ChatCompletionMessageParamUnion{
				OfAssistant: &assistantMsg,
			})

		case message.Tool:
			var toolImages []openai.ChatCompletionContentPartUnionParam
			for _, result := range msg.ToolResults() {
				if !replayable[result.ToolCallID] {
					continue
				}
				copilotMessages = append(copilotMessages,
					openai.ToolMessage(result.Content, result.ToolCallID),
				)
				if c.providerOptions.model.SupportsAttachments {
					for _, img := range result.Images {
						imageURL := openai.ChatCompletionContentPartImageImageURLParam{URL: img.String(models.ProviderCopilot)}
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
				copilotMessages = append(copilotMessages, openai.UserMessage(content))
			}
		}
	}

	return
}

func (c *copilotClient) convertTools(tools []toolsPkg.BaseTool) []openai.ChatCompletionToolParam {
	copilotTools := make([]openai.ChatCompletionToolParam, len(tools))

	for i, tool := range tools {
		info := tool.Info()
		required := info.Required
		if required == nil {
			required = []string{}
		}
		copilotTools[i] = openai.ChatCompletionToolParam{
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

	return copilotTools
}

func (c *copilotClient) finishReason(reason string) message.FinishReason {
	switch reason {
	case "stop":
		return message.FinishReasonEndTurn
	case "length":
		return message.FinishReasonMaxTokens
	case "tool_calls":
		return message.FinishReasonToolUse
	default:
		return message.FinishReasonUnknown
	}
}

func (c *copilotClient) preparedParams(messages []openai.ChatCompletionMessageParamUnion, tools []openai.ChatCompletionToolParam) openai.ChatCompletionNewParams {
	params := openai.ChatCompletionNewParams{
		Model:    openai.ChatModel(c.providerOptions.model.APIModel),
		Messages: messages,
		Tools:    tools,
	}

	if c.providerOptions.model.CanReason {
		params.MaxCompletionTokens = openai.Int(c.providerOptions.maxTokens)
		if c.providerOptions.model.SupportsReasoningEffort {
			params.ReasoningEffort = shared.ReasoningEffort(c.options.reasoningEffort)
		}
	} else {
		params.MaxTokens = openai.Int(c.providerOptions.maxTokens)
	}

	return params
}

func (c *copilotClient) send(ctx context.Context, messages []message.Message, tools []toolsPkg.BaseTool) (response *ProviderResponse, err error) {
	if utility, ok := c.sendWithUtilityModel(ctx, messages, tools); ok {
		return utility, nil
	}
	c.ensureMessagesClients()
	c, err = c.forRequest(ctx, messages)
	if err != nil {
		return nil, err
	}
	if c.useMessagesAPI() {
		return c.sendWithMessagesAPI(ctx, messages, tools)
	}
	if c.isResponsesAPIModel() {
		return c.sendWithResponsesAPI(ctx, messages, tools)
	}
	params := c.preparedParams(c.convertMessages(messages), c.convertTools(tools))
	if !c.isAnthropicModel() {
		applyChatResponseFormat(ctx, &params)
	}
	cfg := config.Get()
	var sessionId string
	requestSeqId := (len(messages) + 1) / 2
	if cfg.Debug {
		// jsonData, _ := json.Marshal(params)
		// logging.Debug("Prepared messages", "messages", string(jsonData))
		if sid, ok := ctx.Value(toolsPkg.SessionIDContextKey).(string); ok {
			sessionId = sid
		}
		jsonData, _ := json.Marshal(params)
		if sessionId != "" {
			filepath := logging.WriteRequestMessageJson(sessionId, requestSeqId, params)
			logging.Debug("Prepared messages", "filepath", filepath)
		} else {
			logging.Debug("Prepared messages", "messages", string(jsonData))
		}
	}

	attempts := 0
	for {
		attempts++
		client := c.requestClient(ctx, messages)
		copilotResponse, err := client.Chat.Completions.New(
			ctx,
			params,
		)

		// If there is an error we are going to see if we can retry the call.
		// Nothing was streamed, so transient network failures retry too.
		if err != nil {
			retry, after, retryErr := c.retryDecision(attempts, err, true)
			if retry {
				logging.WarnPersist(fmt.Sprintf("Retrying due to rate limit... attempt %d of %d", attempts, c.providerOptions.retryLimit()), logging.PersistTimeArg, time.Millisecond*time.Duration(after+100))
				notify.Warn(notify.SourceLLMProvider, fmt.Sprintf("Retrying due to rate limit... attempt %d of %d", attempts, c.providerOptions.retryLimit()), 10*time.Second)
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(time.Duration(after) * time.Millisecond):
					continue
				}
			}
			return nil, retryErr
		}

		// Copilot occasionally answers HTTP 200 with an empty choices array.
		// Treat it as transient and never index Choices[0] blindly.
		if len(copilotResponse.Choices) == 0 {
			if attempts <= c.providerOptions.retryLimit() {
				logging.Warn("Copilot returned no choices, retrying", "model", c.providerOptions.model.APIModel, "attempt", attempts)
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(emptyChoicesBackoff(attempts)):
					continue
				}
			}
			return nil, fmt.Errorf("copilot: empty response (no choices) from model %s", c.providerOptions.model.APIModel)
		}

		content := ""
		if copilotResponse.Choices[0].Message.Content != "" {
			content = copilotResponse.Choices[0].Message.Content
		}

		toolCalls := c.toolCalls(*copilotResponse)
		finishReason := c.finishReason(string(copilotResponse.Choices[0].FinishReason))
		if finishReason == message.FinishReasonMaxTokens {
			toolCalls = dropTruncatedToolCalls(toolCalls)
		}
		toolCalls = dropIncompleteToolCalls(toolCalls)

		if len(toolCalls) > 0 {
			finishReason = message.FinishReasonToolUse
		}

		if cfg.Debug {
			logging.Debug("Copilot send completed", "model", c.providerOptions.model.APIModel, "content_length", len(content))
		}
		return &ProviderResponse{
			Content:      content,
			ToolCalls:    toolCalls,
			Usage:        c.usage(*copilotResponse),
			FinishReason: finishReason,
		}, nil
	}
}

func (c *copilotClient) stream(ctx context.Context, messages []message.Message, tools []toolsPkg.BaseTool) <-chan ProviderEvent {
	c.ensureMessagesClients()
	c, routeErr := c.forRequest(ctx, messages)
	if routeErr != nil {
		errChan := make(chan ProviderEvent, 1)
		errChan <- ProviderEvent{Type: EventError, Error: routeErr}
		close(errChan)
		return errChan
	}
	if c.useMessagesAPI() {
		return c.streamWithMessagesAPI(ctx, messages, tools)
	}
	if c.isResponsesAPIModel() {
		return c.streamWithResponsesAPI(ctx, messages, tools)
	}
	params := c.preparedParams(c.convertMessages(messages), c.convertTools(tools))
	if !c.isAnthropicModel() {
		applyChatResponseFormat(ctx, &params)
	}
	params.StreamOptions = openai.ChatCompletionStreamOptionsParam{
		IncludeUsage: openai.Bool(true),
	}

	cfg := config.Get()
	var sessionId string
	requestSeqId := (len(messages) + 1) / 2
	if cfg.Debug {
		if sid, ok := ctx.Value(toolsPkg.SessionIDContextKey).(string); ok {
			sessionId = sid
		}
		jsonData, _ := json.Marshal(params)
		if sessionId != "" {
			filepath := logging.WriteRequestMessageJson(sessionId, requestSeqId, params)
			logging.Debug("Prepared messages", "filepath", filepath)
		} else {
			logging.Debug("Prepared messages", "messages", string(jsonData))
		}

	}

	attempts := 0
	eventChan := make(chan ProviderEvent)

	go func() {
		for {
			attempts++
			if cfg.Debug {
				logging.Debug("Copilot stream started", "model", c.providerOptions.model.APIModel, "attempt", attempts, "isAnthropicModel", c.isAnthropicModel())
			}
			client := c.requestClient(ctx, messages)
			copilotStream := client.Chat.Completions.NewStreaming(
				ctx,
				params,
			)

			acc := openai.ChatCompletionAccumulator{}
			currentContent := ""
			toolCalls := make([]message.ToolCall, 0)

			var currentToolCallId string
			var currentToolCall openai.ChatCompletionMessageToolCall
			var msgToolCalls []openai.ChatCompletionMessageToolCall
			for copilotStream.Next() {
				chunk := copilotStream.Current()
				acc.AddChunk(chunk)

				if cfg.Debug {
					logging.AppendToStreamSessionLogJson(sessionId, requestSeqId, chunk)
				}

				for _, choice := range chunk.Choices {
					if choice.Delta.Content != "" {
						eventChan <- ProviderEvent{
							Type:    EventContentDelta,
							Content: choice.Delta.Content,
						}
						currentContent += choice.Delta.Content
					}
					// Capture reasoning_content from providers like SiliconFlow via OpenRouter.
					if rc, ok := choice.Delta.JSON.ExtraFields["reasoning_content"]; ok {
						if raw := rc.Raw(); raw != "" && raw != "null" {
							var rcStr string
							if err := json.Unmarshal([]byte(raw), &rcStr); err == nil && rcStr != "" {
								eventChan <- ProviderEvent{
									Type:     EventThinkingDelta,
									Thinking: rcStr,
								}
							}
						}
					}
				}

				if c.isAnthropicModel() {
					// Monkeypatch adapter for Sonnet-4 multi-tool use
					for _, choice := range chunk.Choices {
						if choice.Delta.ToolCalls != nil && len(choice.Delta.ToolCalls) > 0 {
							toolCall := choice.Delta.ToolCalls[0]
							// Detect tool use start
							if currentToolCallId == "" {
								if toolCall.ID != "" {
									currentToolCallId = toolCall.ID
									currentToolCall = openai.ChatCompletionMessageToolCall{
										ID:   toolCall.ID,
										Type: "function",
										Function: openai.ChatCompletionMessageToolCallFunction{
											Name:      toolCall.Function.Name,
											Arguments: toolCall.Function.Arguments,
										},
									}
								}
							} else {
								// Delta tool use
								if toolCall.ID == "" || toolCall.ID == currentToolCallId {
									currentToolCall.Function.Arguments += toolCall.Function.Arguments
								} else {
									// Detect new tool use
									if toolCall.ID != currentToolCallId {
										msgToolCalls = append(msgToolCalls, currentToolCall)
										currentToolCallId = toolCall.ID
										currentToolCall = openai.ChatCompletionMessageToolCall{
											ID:   toolCall.ID,
											Type: "function",
											Function: openai.ChatCompletionMessageToolCallFunction{
												Name:      toolCall.Function.Name,
												Arguments: toolCall.Function.Arguments,
											},
										}
									}
								}
							}
						}
						if choice.FinishReason == "tool_calls" {
							msgToolCalls = append(msgToolCalls, currentToolCall)
							if len(acc.ChatCompletion.Choices) > 0 {
								acc.ChatCompletion.Choices[0].Message.ToolCalls = msgToolCalls
							}
						}
					}
				}
			}

			err := copilotStream.Err()
			if err == nil || errors.Is(err, io.EOF) {
				if cfg.Debug {
					respFilepath := logging.WriteChatResponseJson(sessionId, requestSeqId, acc.ChatCompletion)
					logging.Debug("Chat completion response", "filepath", respFilepath)
				}
				// Stream completed successfully. Guard against empty choices.
				if len(acc.ChatCompletion.Choices) == 0 {
					logging.Warn("Copilot stream completed with no choices", "model", c.providerOptions.model.APIModel)
					eventChan <- ProviderEvent{Type: EventComplete, Response: &ProviderResponse{
						Content:      currentContent,
						ToolCalls:    toolCalls,
						Usage:        c.usage(acc.ChatCompletion),
						FinishReason: message.FinishReasonUnknown,
					}}
					close(eventChan)
					return
				}
				finishReason := c.finishReason(string(acc.ChatCompletion.Choices[0].FinishReason))
				if len(acc.ChatCompletion.Choices[0].Message.ToolCalls) > 0 {
					toolCalls = append(toolCalls, c.toolCalls(acc.ChatCompletion)...)
				}
				if finishReason == message.FinishReasonMaxTokens {
					toolCalls = dropTruncatedToolCalls(toolCalls)
				}
				toolCalls = dropIncompleteToolCalls(toolCalls)
				if len(toolCalls) > 0 {
					finishReason = message.FinishReasonToolUse
				}

				if cfg.Debug {
					logging.Debug("Copilot stream completed", "model", c.providerOptions.model.APIModel, "finishReason", finishReason, "toolCallCount", len(toolCalls))
				}
				eventChan <- ProviderEvent{
					Type: EventComplete,
					Response: &ProviderResponse{
						Content:      currentContent,
						ToolCalls:    toolCalls,
						Usage:        c.usage(acc.ChatCompletion),
						FinishReason: finishReason,
					},
				}
				close(eventChan)
				return
			}

			// If there is an error we are going to see if we can retry the call
			retry, after, retryErr := c.shouldRetry(attempts, err)
			if retryErr != nil {
				eventChan <- ProviderEvent{Type: EventError, Error: retryErr}
				close(eventChan)
				return
			}
			if attempts > c.providerOptions.retryLimit() {
				logging.Warn("Maximum retry attempts reached for rate limit", "attempts", attempts, "max_retries", c.providerOptions.retryLimit())
				retry = false
			}
			if retry {
				logging.WarnPersist(fmt.Sprintf("Retrying due to rate limit... attempt %d of %d (paused for %d ms)", attempts, c.providerOptions.retryLimit(), after), logging.PersistTimeArg, time.Millisecond*time.Duration(after+100))
				notify.Warn(notify.SourceLLMProvider, fmt.Sprintf("Retrying due to rate limit... attempt %d of %d (paused for %d ms)", attempts, c.providerOptions.retryLimit(), after), 10*time.Second)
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
			// Max retries exceeded — retryErr may be nil here when the error is a
			// rate-limit (429/500) that exhausted attempts; wrap it to avoid sending
			// a nil error downstream which callers cannot distinguish from success.
			if retryErr == nil {
				retryErr = fmt.Errorf("maximum retry attempts (%d) exceeded for rate limit", c.providerOptions.retryLimit())
			}
			notify.Error(notify.SourceLLMProvider, retryErr.Error())
			eventChan <- ProviderEvent{Type: EventError, Error: retryErr}
			close(eventChan)
			return
		}
	}()

	return eventChan
}

// convertMessagesToResponsesInput converts the internal message format to the
// OpenAI Responses API input format (used by GPT-5+ models).
func (c *copilotClient) convertMessagesToResponsesInput(msgs []message.Message) responses.ResponseInputParam {
	var input responses.ResponseInputParam
	replayable := replayableToolCallIDs(msgs)

	for _, msg := range msgs {
		switch msg.Role {
		case message.User:
			var contentList responses.ResponseInputMessageContentListParam
			textPart := responses.ResponseInputContentParamOfInputText(msg.Content().String())
			contentList = append(contentList, textPart)
			for _, bin := range msg.BinaryContent() {
				imgPart := responses.ResponseInputContentUnionParam{
					OfInputImage: &responses.ResponseInputImageParam{
						ImageURL: openai.String(bin.String(models.ProviderCopilot)),
						Detail:   responses.ResponseInputImageDetailAuto,
					},
				}
				contentList = append(contentList, imgPart)
			}
			item := responses.ResponseInputItemParamOfMessage(contentList, responses.EasyInputMessageRoleUser)
			input = append(input, item)

		case message.Assistant:
			// Emit the assistant's text output first (when present), then any
			// function_call items. Previously the text was dropped whenever the
			// message also carried tool calls, which lost the assistant's prose
			// from history on every turn that made a tool call.
			if msg.Content().String() != "" {
				textContent := responses.ResponseOutputMessageContentUnionParam{
					OfOutputText: &responses.ResponseOutputTextParam{
						Text: msg.Content().String(),
					},
				}
				item := responses.ResponseInputItemParamOfOutputMessage(
					[]responses.ResponseOutputMessageContentUnionParam{textContent},
					copilotOutputMessageID(msg),
					responses.ResponseOutputMessageStatusCompleted,
				)
				input = append(input, item)
			}
			for _, tc := range msg.ToolCalls() {
				if !isReplayableToolCall(tc) {
					continue
				}
				item := responses.ResponseInputItemParamOfFunctionCall(sanitizeToolCallArguments(tc.Name, tc.Input), tc.ID, tc.Name)
				input = append(input, item)
			}

		case message.Tool:
			for _, result := range msg.ToolResults() {
				if !replayable[result.ToolCallID] {
					continue
				}
				item := responses.ResponseInputItemParamOfFunctionCallOutput(result.ToolCallID, result.Content)
				input = append(input, item)

				// Function call outputs cannot carry images; inject them as a
				// separate user message so vision models can see them.
				if c.providerOptions.model.SupportsAttachments && len(result.Images) > 0 {
					var contentList responses.ResponseInputMessageContentListParam
					contentList = append(contentList, responses.ResponseInputContentParamOfInputText("Image(s) returned by the previous tool call:"))
					for _, img := range result.Images {
						contentList = append(contentList, responses.ResponseInputContentUnionParam{
							OfInputImage: &responses.ResponseInputImageParam{
								ImageURL: openai.String(img.String(models.ProviderCopilot)),
								Detail:   responses.ResponseInputImageDetailAuto,
							},
						})
					}
					input = append(input, responses.ResponseInputItemParamOfMessage(contentList, responses.EasyInputMessageRoleUser))
				}
			}
		}
	}

	return input
}

func (c *copilotClient) convertToolsToResponses(tools []toolsPkg.BaseTool) []responses.ToolUnionParam {
	result := make([]responses.ToolUnionParam, len(tools))
	for i, tool := range tools {
		info := tool.Info()
		required := info.Required
		if required == nil {
			required = []string{}
		}
		params := map[string]interface{}{
			"type":       "object",
			"properties": info.Parameters,
			"required":   required,
		}
		result[i] = responses.ToolParamOfFunction(info.Name, params, false)
		if info.Description != "" {
			result[i].OfFunction.Description = openai.String(info.Description)
		}
	}
	return result
}

func (c *copilotClient) responsesFinishReason(status string) message.FinishReason {
	switch status {
	case "completed":
		return message.FinishReasonEndTurn
	case "max_output_tokens":
		return message.FinishReasonMaxTokens
	default:
		return message.FinishReasonUnknown
	}
}

// responsesReasoningParam builds the Reasoning request parameter for the
// OpenAI Responses API when the configured model supports reasoning effort
// (mirrors the Chat Completions path in preparedParams). The reasoning summary
// that lets ACP clients (e.g. Xcode) render agent_thought_chunk events is
// requested separately through responsesReasoningSummaryOpts: the vendored
// openai-go SDK only knows the deprecated "generate_summary" key, while the
// Responses API reads "reasoning.summary".
// ok is false when the model does not support reasoning effort, in which case
// no Reasoning param should be sent at all.
func (c *copilotClient) responsesReasoningParam() (reasoning shared.ReasoningParam, ok bool) {
	if !c.providerOptions.model.SupportsReasoningEffort {
		return shared.ReasoningParam{}, false
	}
	return shared.ReasoningParam{
		Effort: shared.ReasoningEffort(c.options.reasoningEffort),
	}, true
}

// responsesReasoningSummaryOpts asks the Responses API for an automatic
// reasoning summary whenever a Reasoning param is present on the request.
func responsesReasoningSummaryOpts(params responses.ResponseNewParams) []option.RequestOption {
	if !params.Reasoning.IsPresent() {
		return nil
	}
	return []option.RequestOption{option.WithJSONSet("reasoning.summary", "auto")}
}

// isReasoningSummaryRejection reports whether err is a 400 from the Copilot
// API whose body mentions both "reasoning" and "summary", i.e. it looks like
// the backend rejected the reasoning summary request field for this model.
// Callers use this to retry once without Reasoning rather than failing the
// whole request outright.
func isReasoningSummaryRejection(err error) bool {
	var apierr *openai.Error
	if !errors.As(err, &apierr) || apierr.StatusCode != 400 {
		return false
	}
	body := strings.ToLower(apierr.RawJSON())
	return strings.Contains(body, "reasoning") && strings.Contains(body, "summary")
}

func (c *copilotClient) sendWithResponsesAPI(ctx context.Context, msgs []message.Message, tools []toolsPkg.BaseTool) (*ProviderResponse, error) {
	input := c.convertMessagesToResponsesInput(msgs)
	respTools := c.convertToolsToResponses(tools)

	params := responses.ResponseNewParams{
		Model:           shared.ResponsesModel(c.providerOptions.model.APIModel),
		Input:           responses.ResponseNewParamsInputUnion{OfInputItemList: input},
		MaxOutputTokens: openai.Int(c.providerOptions.maxTokens),
	}
	if sys := c.providerOptions.systemMessage; sys != "" {
		params.Instructions = openai.String(sys)
	}
	if len(respTools) > 0 {
		params.Tools = respTools
	}
	if reasoning, ok := c.responsesReasoningParam(); ok {
		params.Reasoning = reasoning
	}
	applyResponsesTextFormat(ctx, &params)

	cfg := config.Get()
	attempts := 0
	reasoningStripped := false
	stateless := c.copilotResponsesStatelessOpts(msgs, true)
	for {
		attempts++
		client := c.requestClient(ctx, msgs)
		resp, err := client.Responses.New(ctx, params, copilotResponsesRequestOpts(params, stateless)...)
		if err != nil {
			if !reasoningStripped && params.Reasoning.IsPresent() && isReasoningSummaryRejection(err) {
				logging.Warn("Copilot Responses API rejected the reasoning summary request; retrying without it", "model", c.providerOptions.model.APIModel, "error", err)
				params.Reasoning = shared.ReasoningParam{}
				reasoningStripped = true
				continue
			}
			if stateless != nil && isCopilotReplayRejection(err) {
				logging.Warn("Copilot Responses API rejected stateless reasoning replay; retrying without it", "model", c.providerOptions.model.APIModel, "error", err)
				openaiReasoningStore.drop(rsStoreKey(sessionIDOf(msgs), c.providerOptions.model.APIModel))
				stateless = nil
				continue
			}
			retry, after, retryErr := c.shouldRetry(attempts, err)
			if retryErr != nil {
				return nil, retryErr
			}
			if retry {
				logging.WarnPersist(fmt.Sprintf("Retrying due to rate limit... attempt %d of %d", attempts, c.providerOptions.retryLimit()), logging.PersistTimeArg, time.Millisecond*time.Duration(after+100))
				notify.Warn(notify.SourceLLMProvider, fmt.Sprintf("Retrying due to rate limit... attempt %d of %d", attempts, c.providerOptions.retryLimit()), 10*time.Second)
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(time.Duration(after) * time.Millisecond):
					continue
				}
			}
			return nil, retryErr
		}

		content := ""
		var toolCalls []message.ToolCall

		for _, item := range resp.Output {
			switch item.Type {
			case "message":
				msg := item.AsMessage()
				for _, part := range msg.Content {
					if part.Type == "output_text" {
						content += part.AsOutputText().Text
					}
				}
			case "function_call":
				fc := item.AsFunctionCall()
				toolCalls = append(toolCalls, message.ToolCall{
					ID:       fc.CallID,
					Name:     fc.Name,
					Input:    fc.Arguments,
					Type:     "function",
					Finished: true,
				})
			}
		}

		c.rememberCopilotResponsesReasoning(msgs, resp.Output, toolCalls)
		finishReason := c.responsesFinishReason(string(resp.Status))
		if len(toolCalls) > 0 {
			finishReason = message.FinishReasonToolUse
		}

		if cfg.Debug {
			logging.Debug("Copilot Responses API send completed", "model", c.providerOptions.model.APIModel, "content_length", len(content))
		}

		return &ProviderResponse{
			Content:   content,
			ToolCalls: toolCalls,
			Usage: TokenUsage{
				InputTokens:     resp.Usage.InputTokens - resp.Usage.InputTokensDetails.CachedTokens,
				OutputTokens:    resp.Usage.OutputTokens,
				CacheReadTokens: resp.Usage.InputTokensDetails.CachedTokens,
				ReasoningTokens: resp.Usage.OutputTokensDetails.ReasoningTokens,
			},
			FinishReason: finishReason,
		}, nil
	}
}

func (c *copilotClient) streamWithResponsesAPI(ctx context.Context, msgs []message.Message, tools []toolsPkg.BaseTool) <-chan ProviderEvent {
	input := c.convertMessagesToResponsesInput(msgs)
	respTools := c.convertToolsToResponses(tools)

	params := responses.ResponseNewParams{
		Model:           shared.ResponsesModel(c.providerOptions.model.APIModel),
		Input:           responses.ResponseNewParamsInputUnion{OfInputItemList: input},
		MaxOutputTokens: openai.Int(c.providerOptions.maxTokens),
	}
	if sys := c.providerOptions.systemMessage; sys != "" {
		params.Instructions = openai.String(sys)
	}
	if len(respTools) > 0 {
		params.Tools = respTools
	}
	if reasoning, ok := c.responsesReasoningParam(); ok {
		params.Reasoning = reasoning
	}
	applyResponsesTextFormat(ctx, &params)

	cfg := config.Get()
	attempts := 0
	reasoningStripped := false
	stateless := c.copilotResponsesStatelessOpts(msgs, true)
	eventChan := make(chan ProviderEvent)

	go func() {
		for {
			attempts++
			if cfg.Debug {
				logging.Debug("Copilot Responses API stream started", "model", c.providerOptions.model.APIModel, "attempt", attempts)
			}
			client := c.requestClient(ctx, msgs)
			stream := client.Responses.NewStreaming(ctx, params, copilotResponsesRequestOpts(params, stateless)...)

			currentContent := ""
			var completedResp responses.Response
			reasoningPartsSeen := 0

			for stream.Next() {
				event := stream.Current()

				switch event.Type {
				case "response.output_text.delta":
					delta := event.AsResponseOutputTextDelta()
					eventChan <- ProviderEvent{Type: EventContentDelta, Content: delta.Delta}
					currentContent += delta.Delta

				case "response.reasoning_summary_part.added":
					// A new reasoning summary part starts; separate it from any
					// previous part with a blank line, matching how multi-paragraph
					// thinking is normally rendered.
					if reasoningPartsSeen > 0 {
						eventChan <- ProviderEvent{Type: EventThinkingDelta, Thinking: "\n\n"}
					}
					reasoningPartsSeen++

				case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
					// The vendored SDK has no typed variant for these reasoning
					// events, but ResponseStreamEventUnion.Delta is a generic field
					// populated from the raw "delta" JSON key for any event type.
					if event.Delta != "" {
						eventChan <- ProviderEvent{Type: EventThinkingDelta, Thinking: event.Delta}
					}

				case "response.completed":
					completedResp = event.AsResponseCompleted().Response
				}
			}

			err := stream.Err()
			if err != nil && !errors.Is(err, io.EOF) && !reasoningStripped && params.Reasoning.IsPresent() && isReasoningSummaryRejection(err) {
				logging.Warn("Copilot Responses API rejected the reasoning summary request; retrying stream without it", "model", c.providerOptions.model.APIModel, "error", err)
				params.Reasoning = shared.ReasoningParam{}
				reasoningStripped = true
				continue
			}
			if err != nil && !errors.Is(err, io.EOF) && stateless != nil && currentContent == "" && isCopilotReplayRejection(err) {
				logging.Warn("Copilot Responses API rejected stateless reasoning replay; retrying stream without it", "model", c.providerOptions.model.APIModel, "error", err)
				openaiReasoningStore.drop(rsStoreKey(sessionIDOf(msgs), c.providerOptions.model.APIModel))
				stateless = nil
				continue
			}
			if err == nil || errors.Is(err, io.EOF) {
				// Extract tool calls from the complete response output
				var toolCalls []message.ToolCall
				for _, item := range completedResp.Output {
					if item.Type == "function_call" {
						toolCalls = append(toolCalls, message.ToolCall{
							ID:       item.CallID,
							Name:     item.Name,
							Input:    item.Arguments,
							Type:     "function",
							Finished: true,
						})
					}
				}

				c.rememberCopilotResponsesReasoning(msgs, completedResp.Output, toolCalls)
				finishReason := c.responsesFinishReason(string(completedResp.Status))
				if len(toolCalls) > 0 {
					finishReason = message.FinishReasonToolUse
				}
				usage := TokenUsage{
					InputTokens:     completedResp.Usage.InputTokens - completedResp.Usage.InputTokensDetails.CachedTokens,
					OutputTokens:    completedResp.Usage.OutputTokens,
					CacheReadTokens: completedResp.Usage.InputTokensDetails.CachedTokens,
					ReasoningTokens: completedResp.Usage.OutputTokensDetails.ReasoningTokens,
				}
				if cfg.Debug {
					logging.Debug("Copilot Responses API stream completed", "model", c.providerOptions.model.APIModel, "finishReason", finishReason, "toolCallCount", len(toolCalls))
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

			retry, after, retryErr := c.shouldRetry(attempts, err)
			if retryErr != nil {
				eventChan <- ProviderEvent{Type: EventError, Error: retryErr}
				close(eventChan)
				return
			}
			if attempts > c.providerOptions.retryLimit() {
				retry = false
			}
			if retry {
				logging.WarnPersist(fmt.Sprintf("Retrying due to rate limit... attempt %d of %d (paused for %d ms)", attempts, c.providerOptions.retryLimit(), after), logging.PersistTimeArg, time.Millisecond*time.Duration(after+100))
				notify.Warn(notify.SourceLLMProvider, fmt.Sprintf("Retrying due to rate limit... attempt %d of %d (paused for %d ms)", attempts, c.providerOptions.retryLimit(), after), 10*time.Second)
				select {
				case <-ctx.Done():
					if ctx.Err() == nil {
						eventChan <- ProviderEvent{Type: EventError, Error: ctx.Err()}
					}
					close(eventChan)
					return
				case <-time.After(time.Duration(after) * time.Millisecond):
					continue
				}
			}
			// Max retries exceeded — retryErr may be nil here when the error is a
			// rate-limit (429/500) that exhausted attempts; wrap it to avoid sending
			// a nil error downstream which callers cannot distinguish from success.
			if retryErr == nil {
				retryErr = fmt.Errorf("maximum retry attempts (%d) exceeded for rate limit", c.providerOptions.retryLimit())
			}
			notify.Error(notify.SourceLLMProvider, retryErr.Error())
			eventChan <- ProviderEvent{Type: EventError, Error: retryErr}
			close(eventChan)
			return
		}
	}()

	return eventChan
}

// shouldRetry is the retry decision for failures that cannot have emitted
// anything (HTTP status errors, connection set-up).
func (c *copilotClient) shouldRetry(attempts int, err error) (bool, int64, error) {
	return c.retryDecision(attempts, err, false)
}

// retryDecision applies the shared retry policy (retry.go) plus Copilot's
// credential reload on 401. streamSafe is true when nothing reached the
// caller yet, so mid-stream failures may be retried as well.
func (c *copilotClient) retryDecision(attempts int, err error, streamSafe bool) (bool, int64, error) {
	r := retryRequest{
		attempts:   attempts,
		limit:      c.providerOptions.retryLimit(),
		err:        err,
		streamSafe: streamSafe,
	}
	var apierr *openai.Error
	if errors.As(err, &apierr) && apierr != nil {
		// Check for token expiration (401 Unauthorized)
		if apierr.StatusCode == 401 {
			if c.reloadCredentials() {
				logging.Info("Reloaded GitHub Copilot credentials from the latest login state")
				return true, 1000, nil
			}
			return false, 0, fmt.Errorf("authentication failed: %w. Run `pando auth copilot login`", err)
		}
		r.status = apierr.StatusCode
		if apierr.Response != nil {
			r.header = apierr.Response.Header
			logging.Debug("Copilot API Error", "status", apierr.StatusCode, "headers", apierr.Response.Header, "body", apierr.RawJSON())
		}
		if apierr.StatusCode >= 500 {
			logging.Warn("Copilot API returned a server error, retrying", "status", apierr.StatusCode, "error", err)
		}
	}

	if cfg := config.Get(); cfg != nil && cfg.Debug {
		logging.Debug("Copilot retry evaluation", "attempts", attempts, "statusCode", r.status, "streamSafe", streamSafe)
	}

	retry, wait, rerr := decideRetry(r, retryExhaustedError(r.limit))
	return retry, wait.Milliseconds(), rerr
}

func (c *copilotClient) toolCalls(completion openai.ChatCompletion) []message.ToolCall {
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

func (c *copilotClient) usage(completion openai.ChatCompletion) TokenUsage {
	cachedTokens := completion.Usage.PromptTokensDetails.CachedTokens
	inputTokens := completion.Usage.PromptTokens - cachedTokens

	return TokenUsage{
		InputTokens:         inputTokens,
		OutputTokens:        completion.Usage.CompletionTokens,
		CacheCreationTokens: 0, // GitHub Copilot doesn't provide this directly
		CacheReadTokens:     cachedTokens,
		ReasoningTokens:     completion.Usage.CompletionTokensDetails.ReasoningTokens,
	}
}

func WithCopilotReasoningEffort(effort string) CopilotOption {
	return func(options *copilotOptions) {
		options.reasoningEffort = clampReasoningEffort(effort)
	}
}

func WithCopilotExtraHeaders(headers map[string]string) CopilotOption {
	return func(options *copilotOptions) {
		options.extraHeaders = headers
	}
}

// WithCopilotInteractionType sets the X-Interaction-Type header, telling Copilot
// which kind of request this client makes (see the CopilotInteraction* values).
func WithCopilotInteractionType(interactionType string) CopilotOption {
	return func(options *copilotOptions) {
		options.interactionType = interactionType
	}
}

// WithCopilotUtilityModel makes non-streaming requests try Copilot's free
// utility model first, falling back to the configured model when it is not
// available. Meant for session titles.
func WithCopilotUtilityModel(model string) CopilotOption {
	return func(options *copilotOptions) {
		options.utilityModel = model
	}
}

func WithCopilotBearerToken(bearerToken string) CopilotOption {
	return func(options *copilotOptions) {
		options.bearerToken = bearerToken
	}
}

func WithCopilotBaseURL(baseURL string) CopilotOption {
	return func(options *copilotOptions) {
		options.baseURL = strings.TrimSpace(baseURL)
	}
}

// emptyChoicesBackoff returns a short, capped delay before retrying a response
// that carried no choices.
func emptyChoicesBackoff(attempt int) time.Duration {
	d := time.Duration(attempt) * 500 * time.Millisecond
	if d > 3*time.Second {
		d = 3 * time.Second
	}
	return d
}
