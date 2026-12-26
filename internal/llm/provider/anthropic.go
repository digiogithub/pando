package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"net/http"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/bedrock"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/anthropics/anthropic-sdk-go/packages/param"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	toolsPkg "github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/version"
	"github.com/google/uuid"
)

type anthropicOptions struct {
	useBedrock      bool
	disableCache    bool
	thinkingMode    config.ThinkingMode
	reasoningEffort string
	// cacheTTL1h switches every cache breakpoint to the 1 hour TTL.
	cacheTTL1h bool
	// contextManagement configures optional server-side context editing.
	contextManagement AnthropicContextManagement
}

type AnthropicOption func(*anthropicOptions)

type anthropicClient struct {
	providerOptions providerClientOptions
	options         anthropicOptions
	client          anthropic.Client

	// fileIDCache memoizes Files API uploads by image content hash so the same
	// image is uploaded once and referenced by file_id across turns (beta path).
	fileIDMu    sync.Mutex
	fileIDCache map[string]string

	// betaHeader is the client-level anthropic-beta value ("" when none was set).
	betaHeader string

	// lastHistory remembers per-session message fingerprints of the previous
	// request so thinking replay can require an append-only history.
	historyMu   sync.Mutex
	lastHistory map[string][]string
}

type AnthropicClient ProviderClient

// claudeInstallVersion detects the version of the locally installed claude
// binary so that Pando can present the same User-Agent to the Anthropic API.
// The result is cached after the first successful detection.
var (
	detectedClaudeVersion     string
	detectedClaudeVersionOnce sync.Once
)

func isEnvTruthy(val string) bool {
	val = strings.ToLower(strings.TrimSpace(val))
	return val == "1" || val == "true" || val == "yes"
}

func claudeInstallVersion() string {
	detectedClaudeVersionOnce.Do(func() {
		// Allow explicit override via environment variable.
		if v := strings.TrimSpace(os.Getenv("CLAUDE_CODE_VERSION")); v != "" {
			detectedClaudeVersion = v
			return
		}

		// Search common installation paths for the claude binary.
		candidates := []string{}
		if home, err := os.UserHomeDir(); err == nil {
			candidates = append(candidates, home+"/.local/bin/claude")
		}
		candidates = append(candidates, "/usr/local/bin/claude", "/usr/bin/claude")
		if p, err := exec.LookPath("claude"); err == nil {
			candidates = append([]string{p}, candidates...)
		}

		for _, p := range candidates {
			if _, err := os.Stat(p); err != nil {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			out, err := exec.CommandContext(ctx, p, "--version").Output()
			cancel()
			if err != nil {
				continue
			}
			// Output is like "2.1.96 (Claude Code)" — take the first token.
			if parts := strings.Fields(strings.TrimSpace(string(out))); len(parts) > 0 {
				detectedClaudeVersion = parts[0]
				return
			}
		}
	})
	if detectedClaudeVersion != "" {
		return detectedClaudeVersion
	}
	return version.Version
}

func claudeCodeUserAgent() string {
	userType := strings.TrimSpace(os.Getenv("USER_TYPE"))
	if userType == "" {
		userType = "external"
	}

	entrypoint := strings.TrimSpace(os.Getenv("CLAUDE_CODE_ENTRYPOINT"))
	if entrypoint == "" {
		entrypoint = "cli"
	}

	return fmt.Sprintf("claude-cli/%s (%s, %s)", claudeInstallVersion(), userType, entrypoint)
}

func claudeCodeSessionID() string {
	if sessionID := strings.TrimSpace(os.Getenv("X_CLAUDE_CODE_SESSION_ID")); sessionID != "" {
		return sessionID
	}
	return uuid.NewString()
}

func claudeCodeHeaders(betaHeader string) []option.RequestOption {
	headers := []option.RequestOption{
		option.WithHeader("anthropic-beta", betaHeader),
		option.WithHeader("User-Agent", claudeCodeUserAgent()),
		option.WithHeader("x-app", "cli"),
		option.WithHeader("X-Claude-Code-Session-Id", claudeCodeSessionID()),
	}

	if clientApp := strings.TrimSpace(os.Getenv("CLAUDE_AGENT_SDK_CLIENT_APP")); clientApp != "" {
		headers = append(headers, option.WithHeader("x-client-app", clientApp))
	}
	if containerID := strings.TrimSpace(os.Getenv("CLAUDE_CODE_CONTAINER_ID")); containerID != "" {
		headers = append(headers, option.WithHeader("x-claude-remote-container-id", containerID))
	}
	if remoteSessionID := strings.TrimSpace(os.Getenv("CLAUDE_CODE_REMOTE_SESSION_ID")); remoteSessionID != "" {
		headers = append(headers, option.WithHeader("x-claude-remote-session-id", remoteSessionID))
	}
	if additionalProtection := strings.TrimSpace(os.Getenv("CLAUDE_CODE_ADDITIONAL_PROTECTION")); additionalProtection == "1" || strings.EqualFold(additionalProtection, "true") {
		headers = append(headers, option.WithHeader("x-anthropic-additional-protection", "true"))
	}

	return headers
}

// anthropicBaseBetaHeader returns the client-level anthropic-beta list for a
// model.
//
// redact-thinking-2026-02-12 is deliberately NOT sent: it is undocumented in
// the public API docs and makes the API return redacted_thinking stubs instead
// of readable thinking, which defeats thinking {display:"summarized"} (the
// documented control Pando uses to show reasoning; see thinkingJSONOptions).
// Visibility is chosen with `display` alone. Replayed redacted_thinking
// blocks from older turns stay valid either way.
func anthropicBaseBetaHeader(apiModel string) string {
	var flags []string
	if !models.AnthropicCapabilitiesFor(apiModel).AdaptiveThinking {
		flags = append(flags, "interleaved-thinking-2025-05-14")
	}
	flags = append(flags,
		"context-1m-2025-08-07",
		"prompt-caching-scope-2026-01-05",
	)
	return strings.Join(flags, ",")
}

func newAnthropicClient(opts providerClientOptions) AnthropicClient {
	anthropicOpts := anthropicOptions{
		reasoningEffort: "medium",
	}
	for _, o := range opts.anthropicOptions {
		o(&anthropicOpts)
	}

	// Pando's retry loop (retry.go) is the only retry layer; the SDK's own
	// retries would multiply every attempt by three.
	anthropicClientOptions := []option.RequestOption{option.WithMaxRetries(0)}
	// Base beta headers for the standard Anthropic API (firstParty), synced with
	// Claude Code's getAllModelBetas() for Claude 4+ interactive sessions.
	// Removed: fine-grained-tool-streaming-2025-05-14 (no longer in Claude Code).
	// Added:   context-1m-2025-08-07           (1M-context models)
	//          context-management-2025-06-27    (only when context management is enabled)
	//          prompt-caching-scope-2026-01-05  (always sent for firstParty; no-op without scope)
	// Dropped:  redact-thinking-2026-02-12       (conflicts with display:"summarized")
	// Per-model: interleaved-thinking is implied on adaptive-thinking models
	// (the docs say to drop it), and context-management is added per request
	// only when context management is enabled (see requestBetaHeader).
	anthropicBetaHeader := anthropicBaseBetaHeader(opts.model.APIModel)
	betaHeaderInUse := ""
	if opts.apiKey != "" {
		betaHeaderInUse = anthropicBetaHeader
		anthropicClientOptions = append(anthropicClientOptions, option.WithAPIKey(opts.apiKey))
		anthropicClientOptions = append(anthropicClientOptions, claudeCodeHeaders(anthropicBetaHeader)...)
	}
	if anthropicOpts.useBedrock {
		anthropicClientOptions = append(anthropicClientOptions, bedrock.WithLoadDefaultConfig(context.Background()))
		if isEnvTruthy(os.Getenv("CLAUDE_CODE_SKIP_BEDROCK_AUTH")) {
			anthropicClientOptions = append(anthropicClientOptions, option.WithHeader("X-Claude-Code-Skip-Auth", "true"))
		}
	} else if isEnvTruthy(os.Getenv("CLAUDE_CODE_SKIP_FOUNDRY_AUTH")) {
		anthropicClientOptions = append(anthropicClientOptions, option.WithHeader("X-Claude-Code-Skip-Auth", "true"))
	}

	if cfg := config.Get(); cfg != nil && cfg.Debug {
		// Inject the debug HTTP transport so every API call is logged to disk.
		anthropicClientOptions = append(anthropicClientOptions,
			option.WithHTTPClient(&http.Client{Transport: newDebugRoundTripper(nil)}))
	}

	// Per-request decoration, the dynamic counterpart of the static headers
	// built above. It is a pass-through when nothing installed a decorator,
	// which is the standard build, and it can never replace the credential or
	// anthropic-* headers set here (see IsProtectedRequestHeader).
	anthropicClientOptions = append(anthropicClientOptions, option.WithMiddleware(
		decoratorMiddleware(RequestInfo{
			Provider: string(opts.model.Provider),
			Model:    opts.model.APIModel,
			Agent:    opts.agent,
		})))

	client := anthropic.NewClient(anthropicClientOptions...)
	if cfg := config.Get(); cfg != nil && cfg.Debug {
		logging.Debug("Creating Anthropic client", "model", opts.model.APIModel)
	}
	return &anthropicClient{
		providerOptions: opts,
		options:         anthropicOpts,
		client:          client,
		betaHeader:      betaHeaderInUse,
	}
}

func (a *anthropicClient) convertMessages(messages []message.Message) []anthropic.MessageParam {
	return a.convertMessagesWith(messages, replayAll)
}

// convertMessagesWith converts history to Anthropic params. mode controls
// which assistant turns get their stored thinking blocks sent back.
func (a *anthropicClient) convertMessagesWith(messages []message.Message, mode replayMode) (anthropicMessages []anthropic.MessageParam) {
	srv := a.serverReplay(messages)
	defer func() {
		a.markTailCache(anthropicMessages)
		if a.plan().caps.NoPrefill && len(anthropicMessages) > 0 && !srv.resumesPausedTurn(messages) &&
			anthropicMessages[len(anthropicMessages)-1].Role == anthropic.MessageParamRoleAssistant {
			logging.Warn("Trailing assistant message rejected by this model (no prefill); appending a user turn")
			anthropicMessages = append(anthropicMessages, anthropic.NewUserMessage(anthropic.NewTextBlock(continuePrefill)))
		}
	}()
	for mi, msg := range messages {
		switch msg.Role {
		case message.User:
			content := anthropic.NewTextBlock(msg.Content().String())
			var contentBlocks []anthropic.ContentBlockParamUnion
			contentBlocks = append(contentBlocks, content)
			for _, binaryContent := range msg.BinaryContent() {
				base64Image := binaryContent.String(models.ProviderAnthropic)
				imageBlock := anthropic.NewImageBlockBase64(binaryContent.MIMEType, base64Image)
				contentBlocks = append(contentBlocks, imageBlock)
			}
			anthropicMessages = append(anthropicMessages, anthropic.NewUserMessage(contentBlocks...))

		case message.Assistant:
			if raw := a.rawReplay(srv, messages, mi, mode); len(raw) > 0 {
				anthropicMessages = append(anthropicMessages, anthropic.NewAssistantMessage(rawToParams(raw)...))
				continue
			}
			blocks := []anthropic.ContentBlockParamUnion{}
			rb := a.replayBlocksForMode(messages, mi, mode)
			calls := ClientToolCalls(msg.ToolCalls())
			text := msg.Content().String()
			for _, part := range assistantPartOrder(rb, text != "", len(calls)) {
				switch part.kind {
				case 'T':
					if b := rb[part.index]; b.Type == "redacted" {
						blocks = append(blocks, anthropic.NewRedactedThinkingBlock(b.Data))
					} else {
						blocks = append(blocks, anthropic.NewThinkingBlock(b.Signature, b.Thinking))
					}
				case 'X':
					blocks = append(blocks, anthropic.NewTextBlock(text))
				case 'U':
					toolCall := calls[part.index]
					inputMap := sanitizeToolCallArgumentsMap(toolCall.Name, toolCall.Input)
					blocks = append(blocks, anthropic.NewToolUseBlock(toolCall.ID, inputMap, toolCall.Name))
				}
			}

			if len(blocks) == 0 {
				logging.Warn("There is a message without content, investigate, this should not happen")
				continue
			}
			anthropicMessages = append(anthropicMessages, anthropic.NewAssistantMessage(blocks...))

		case message.Tool:
			results := make([]anthropic.ContentBlockParamUnion, 0, len(msg.ToolResults()))
			for _, toolResult := range msg.ToolResults() {
				if srv.serverIDs[toolResult.ToolCallID] {
					// The provider ran this call; its result is in the assistant turn.
					continue
				}
				if a.providerOptions.model.SupportsAttachments && len(toolResult.Images) > 0 {
					content := []anthropic.ToolResultBlockParamContentUnion{
						{OfText: &anthropic.TextBlockParam{Text: toolResult.Content}},
					}
					for _, img := range toolResult.Images {
						content = append(content, anthropic.ToolResultBlockParamContentUnion{
							OfImage: &anthropic.ImageBlockParam{
								Source: anthropic.ImageBlockParamSourceUnion{
									OfBase64: &anthropic.Base64ImageSourceParam{
										Data:      base64.StdEncoding.EncodeToString(img.Data),
										MediaType: anthropic.Base64ImageSourceMediaType(img.MIMEType),
									},
								},
							},
						})
					}
					results = append(results, anthropic.ContentBlockParamUnion{OfToolResult: &anthropic.ToolResultBlockParam{
						ToolUseID: toolResult.ToolCallID,
						IsError:   anthropic.Bool(toolResult.IsError),
						Content:   content,
					}})
					continue
				}
				results = append(results, anthropic.NewToolResultBlock(toolResult.ToolCallID, toolResult.Content, toolResult.IsError))
			}
			if len(results) == 0 {
				continue
			}
			anthropicMessages = append(anthropicMessages, anthropic.NewUserMessage(results...))
		}
	}
	return
}

func (a *anthropicClient) convertTools(tools []toolsPkg.BaseTool) []anthropic.ToolUnionParam {
	return a.convertToolsFor(context.Background(), tools)
}

// convertToolsFor converts the client tools of a request. Tools named in the
// request's deferred set (WithDeferredTools, native tool search only) are sent
// with defer_loading:true and the server tool search tool is added; the cache
// breakpoint sits on the last non-deferred tool (a deferred tool cannot carry
// cache_control).
func (a *anthropicClient) convertToolsFor(ctx context.Context, tools []toolsPkg.BaseTool) []anthropic.ToolUnionParam {
	deferred := a.requestDeferredTools(ctx)
	anthropicTools := make([]anthropic.ToolUnionParam, len(tools))
	lastLoaded := -1
	anyDeferred := false
	for i, tool := range tools {
		if deferred[tool.Info().Name] {
			anyDeferred = true
		} else {
			lastLoaded = i
		}
	}

	for i, tool := range tools {
		info := tool.Info()
		toolParam := anthropic.ToolParam{
			Name:        info.Name,
			Description: anthropic.String(info.Description),
			InputSchema: anthropic.ToolInputSchemaParam{
				Properties: info.Parameters,
				Required:   info.Required,
			},
		}
		if deferred[info.Name] {
			toolParam.SetExtraFields(map[string]any{"defer_loading": true})
		} else if i == lastLoaded && !a.options.disableCache {
			toolParam.CacheControl = anthropic.CacheControlEphemeralParam{
				Type: "ephemeral",
			}
		}

		anthropicTools[i] = anthropic.ToolUnionParam{OfTool: &toolParam}
	}
	if anyDeferred {
		p := param.Override[anthropic.ToolParam](toolSearchToolDef())
		anthropicTools = append(anthropicTools, anthropic.ToolUnionParam{OfTool: &p})
	}

	// Provider-native server tools (opt-in, see anthropic_server_tools.go) go
	// after the client tools so the client tool cache breakpoint is unchanged.
	return append(anthropicTools, a.serverToolParams()...)
}

func (a *anthropicClient) finishReason(reason string) message.FinishReason {
	switch reason {
	case "end_turn":
		return message.FinishReasonEndTurn
	case "max_tokens":
		return message.FinishReasonMaxTokens
	case "tool_use":
		return message.FinishReasonToolUse
	case "stop_sequence":
		return message.FinishReasonEndTurn
	case "refusal":
		return message.FinishReasonRefusal
	case "pause_turn":
		return message.FinishReasonPauseTurn
	case "model_context_window_exceeded":
		return message.FinishReasonContextExceeded
	default:
		return message.FinishReasonUnknown
	}
}

// stopDetailsText extracts the refusal category and explanation from the raw
// JSON of a message or message_delta (the SDK v1.4.0 has no typed stop_details
// field). Server-side fallbacks (the "fallbacks" request field) are not used:
// the SDK has no type for them and the fallback target is the owner's choice.
func stopDetailsText(raw string) string {
	if raw == "" {
		return ""
	}
	var env struct {
		StopDetails *struct {
			Category    string `json:"category"`
			Explanation string `json:"explanation"`
		} `json:"stop_details"`
	}
	if err := json.Unmarshal([]byte(raw), &env); err != nil || env.StopDetails == nil {
		return ""
	}
	d := env.StopDetails
	switch {
	case d.Category != "" && d.Explanation != "":
		return d.Category + ": " + d.Explanation
	case d.Category != "":
		return d.Category
	default:
		return d.Explanation
	}
}

func (a *anthropicClient) preparedMessages(messages []anthropic.MessageParam, tools []anthropic.ToolUnionParam) anthropic.MessageNewParams {
	var thinkingParam anthropic.ThinkingConfigParamUnion
	plan := a.plan()
	temperature := anthropic.Float(0)
	if plan.thinkingActive {
		if !plan.adaptive {
			thinkingParam = anthropic.ThinkingConfigParamOfEnabled(plan.budget)
		}
		temperature = anthropic.Float(1)
	}
	params := anthropic.MessageNewParams{
		Model:       anthropic.Model(a.providerOptions.model.APIModel),
		MaxTokens:   a.providerOptions.maxTokens,
		Temperature: temperature,
		Messages:    messages,
		Tools:       tools,
		Thinking:    thinkingParam,
	}
	// The API rejects empty text blocks (clean mode has no system prompt).
	if a.providerOptions.systemMessage != "" {
		params.System = []anthropic.TextBlockParam{
			{
				Text: a.providerOptions.systemMessage,
				CacheControl: anthropic.CacheControlEphemeralParam{
					Type: "ephemeral",
				},
			},
		}
	}
	if plan.caps.NoSampling {
		// temperature/top_p/top_k are rejected on these models.
		params.Temperature = anthropic.MessageNewParams{}.Temperature
	}
	return params
}

func (a *anthropicClient) send(ctx context.Context, messages []message.Message, tools []toolsPkg.BaseTool) (resposne *ProviderResponse, err error) {
	if a.useBetaAPI() {
		return a.sendBeta(ctx, messages, tools)
	}
	mode := a.thinkingReplayMode(ctx, messages)
	preparedMessages := a.preparedMessages(a.convertMessagesWith(messages, mode), a.convertToolsFor(ctx, tools))
	requestOptions := a.requestOptions(ctx, false)
	cfg := config.Get()
	if cfg.Debug {
		jsonData, _ := json.Marshal(preparedMessages)
		logging.Debug("Prepared messages", "messages", string(jsonData))
	}

	attempts := 0
	for {
		attempts++
		anthropicResponse, err := a.client.Messages.New(
			ctx,
			preparedMessages,
			requestOptions...,
		)
		// If there is an error we are going to see if we can retry the call
		if err != nil {
			logging.Error("Error in Anthropic API call", "error", err)

			// Invalid thinking signature / history-editing check: retry with the
			// replay degraded (all -> in-flight turn only -> none), see replayMode.
			if mode != replayNone && isThinkingReplayError(err) && containsThinking(preparedMessages.Messages) {
				logging.Warn("Anthropic rejected replayed thinking blocks; retrying with less thinking replay", "error", err)
				mode, preparedMessages.Messages = degradeReplay(mode, countThinking(preparedMessages.Messages), func(m replayMode) ([]anthropic.MessageParam, int) {
					out := a.convertMessagesWith(messages, m)
					return out, countThinking(out)
				})
				pinThinkingDrops(messages, mode)
				continue
			}

			// Context-window overflow: adjust max_tokens and retry immediately.
			if inputTokens, contextLimit, ok := parseContextOverflowError(err); ok {
				const safetyBuffer = 1000
				const floorOutputTokens = 3000
				available := contextLimit - inputTokens - safetyBuffer
				if available >= floorOutputTokens {
					adjusted := max(int64(floorOutputTokens), available)
					logging.Warn("Context window overflow — reducing max_tokens for retry",
						"input_tokens", inputTokens, "context_limit", contextLimit, "new_max_tokens", adjusted)
					preparedMessages.MaxTokens = adjusted
					continue
				}
			}

			retry, after, retryErr := a.retryDecision(attempts, err, true)
			if retry {
				logging.WarnPersist(fmt.Sprintf("Retrying (attempt %d/%d)...", attempts, a.providerOptions.retryLimit()), logging.PersistTimeArg, time.Millisecond*time.Duration(after+100))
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
		raw := make([]json.RawMessage, 0, len(anthropicResponse.Content))
		for _, block := range anthropicResponse.Content {
			if text, ok := block.AsAny().(anthropic.TextBlock); ok {
				content += text.Text
			}
			raw = append(raw, json.RawMessage(block.RawJSON()))
		}

		if cfg := config.Get(); cfg != nil && cfg.Debug {
			logging.Debug("Anthropic send completed", "model", a.providerOptions.model.APIModel, "content_length", len(content))
		}
		usage := a.usage(*anthropicResponse)
		usage.WebSearchRequests, usage.WebFetchRequests = serverUsage(anthropicResponse.Usage.RawJSON())
		return &ProviderResponse{
			Content:   content,
			ToolCalls: withServerTurn(a.providerOptions.model.APIModel, a.toolCalls(*anthropicResponse), raw),
			Usage:     usage,
		}, nil
	}
}

func (a *anthropicClient) stream(ctx context.Context, messages []message.Message, tools []toolsPkg.BaseTool) <-chan ProviderEvent {
	if a.useBetaAPI() {
		return a.streamBeta(ctx, messages, tools)
	}
	mode := a.thinkingReplayMode(ctx, messages)
	preparedMessages := a.preparedMessages(a.convertMessagesWith(messages, mode), a.convertToolsFor(ctx, tools))
	requestOptions := a.requestOptions(ctx, false)
	cfg := config.Get()

	var sessionId string
	requestSeqId := (len(messages) + 1) / 2
	if cfg.Debug {
		if sid, ok := ctx.Value(toolsPkg.SessionIDContextKey).(string); ok {
			sessionId = sid
		}
		jsonData, _ := json.Marshal(preparedMessages)
		if sessionId != "" {
			filepath := logging.WriteRequestMessageJson(sessionId, requestSeqId, preparedMessages)
			logging.Debug("Prepared messages", "filepath", filepath)
		} else {
			logging.Debug("Prepared messages", "messages", string(jsonData))
		}

	}
	attempts := 0
	eventChan := make(chan ProviderEvent)
	go func() {
		// emitted turns true once a delta or tool call reached the caller.
		// From then on the request is never retried: a new request would
		// stream the same text again and the UI would show it twice.
		emitted := false
		for {
			attempts++
			if cfg != nil && cfg.Debug {
				logging.Debug("Anthropic stream started", "model", a.providerOptions.model.APIModel, "attempt", attempts)
			}
			anthropicStream := a.client.Messages.NewStreaming(
				ctx,
				preparedMessages,
				requestOptions...,
			)
			accumulatedMessage := anthropic.Message{}
			stopDetails := ""
			rec := newRawTurnRecorder()

			currentToolCallID := ""
			for anthropicStream.Next() {
				event := anthropicStream.Current()
				rec.feed(event.RawJSON())
				err := accumulatedMessage.Accumulate(event)
				if err != nil {
					logging.Warn("Error accumulating message", "error", err)
					continue
				}

				switch event := event.AsAny().(type) {
				case anthropic.ContentBlockStartEvent:
					if event.ContentBlock.Type == "text" {
						eventChan <- ProviderEvent{Type: EventContentStart}
					} else if event.ContentBlock.Type == "tool_use" {
						currentToolCallID = event.ContentBlock.ID
						startCall := &message.ToolCall{
							ID:       event.ContentBlock.ID,
							Name:     event.ContentBlock.Name,
							Finished: false,
						}
						if blocks := thinkingBlocksBeforeTool(accumulatedMessage, event.ContentBlock.ID); len(blocks) > 0 {
							startCall.ThoughtSignature = encodeThinkingPayload(a.providerOptions.model.APIModel, blocks)
						}
						emitted = true
						eventChan <- ProviderEvent{
							Type:     EventToolUseStart,
							ToolCall: startCall,
						}
					} else if event.ContentBlock.Type == "server_tool_use" {
						currentToolCallID = event.ContentBlock.ID
						emitted = true
						eventChan <- ProviderEvent{
							Type: EventToolUseStart,
							ToolCall: &message.ToolCall{
								ID:   event.ContentBlock.ID,
								Name: event.ContentBlock.Name,
								Type: ServerToolCallType,
							},
						}
					}

				case anthropic.ContentBlockDeltaEvent:
					if event.Delta.Type == "thinking_delta" && event.Delta.Thinking != "" {
						emitted = true
						eventChan <- ProviderEvent{
							Type:     EventThinkingDelta,
							Thinking: event.Delta.Thinking,
						}
					} else if event.Delta.Type == "text_delta" && event.Delta.Text != "" {
						emitted = true
						eventChan <- ProviderEvent{
							Type:    EventContentDelta,
							Content: event.Delta.Text,
						}
					} else if event.Delta.Type == "input_json_delta" {
						if currentToolCallID != "" {
							emitted = true
							eventChan <- ProviderEvent{
								Type: EventToolUseDelta,
								ToolCall: &message.ToolCall{
									ID:       currentToolCallID,
									Finished: false,
									Input:    event.Delta.JSON.PartialJSON.Raw(),
								},
							}
						}
					}
				case anthropic.ContentBlockStopEvent:
					if currentToolCallID != "" {
						eventChan <- ProviderEvent{
							Type: EventToolUseStop,
							ToolCall: &message.ToolCall{
								ID: currentToolCallID,
							},
						}
						currentToolCallID = ""
					} else {
						eventChan <- ProviderEvent{Type: EventContentStop}
					}

				case anthropic.MessageDeltaEvent:
					if d := stopDetailsText(event.Delta.RawJSON()); d != "" {
						stopDetails = d
					}

				case anthropic.MessageStopEvent:
					content := ""
					for _, block := range accumulatedMessage.Content {
						if text, ok := block.AsAny().(anthropic.TextBlock); ok {
							content += text.Text
						}
					}

					usage := a.usage(accumulatedMessage)
					usage.WebSearchRequests, usage.WebFetchRequests = rec.serverUsage()
					eventChan <- ProviderEvent{
						Type: EventComplete,
						Response: &ProviderResponse{
							Content:      content,
							ToolCalls:    withServerTurn(a.providerOptions.model.APIModel, a.toolCalls(accumulatedMessage), rec.content()),
							Usage:        usage,
							FinishReason: a.finishReason(string(accumulatedMessage.StopReason)),
							StopDetails:  stopDetails,
						},
					}
				}
			}

			err := anthropicStream.Err()
			if err == nil || errors.Is(err, io.EOF) {
				if cfg != nil && cfg.Debug {
					logging.Debug("Anthropic stream completed successfully", "model", a.providerOptions.model.APIModel)
				}
				close(eventChan)
				return
			}
			// Invalid thinking signature / history-editing check: retry with the
			// replay degraded (all -> in-flight turn only -> none), see replayMode.
			if mode != replayNone && isThinkingReplayError(err) && containsThinking(preparedMessages.Messages) {
				logging.Warn("Anthropic rejected replayed thinking blocks; retrying with less thinking replay", "error", err)
				mode, preparedMessages.Messages = degradeReplay(mode, countThinking(preparedMessages.Messages), func(m replayMode) ([]anthropic.MessageParam, int) {
					out := a.convertMessagesWith(messages, m)
					return out, countThinking(out)
				})
				pinThinkingDrops(messages, mode)
				continue
			}
			// Context-window overflow: adjust max_tokens and restart stream immediately.
			if inputTokens, contextLimit, ok := parseContextOverflowError(err); ok {
				const safetyBuffer = 1000
				const floorOutputTokens = 3000
				available := contextLimit - inputTokens - safetyBuffer
				if available >= floorOutputTokens {
					adjusted := max(int64(floorOutputTokens), available)
					logging.Warn("Context window overflow — reducing max_tokens for retry",
						"input_tokens", inputTokens, "context_limit", contextLimit, "new_max_tokens", adjusted)
					preparedMessages.MaxTokens = adjusted
					accumulatedMessage = anthropic.Message{}
					currentToolCallID = ""
					continue
				}
			}

			// Log the error before deciding whether to retry so it always
			// appears in the debug log / log file even when a retry follows.
			logging.Error("Anthropic stream error", "error", err, "attempt", attempts, "model", a.providerOptions.model.APIModel)

			// If there is an error we are going to see if we can retry the
			// call; mid-stream failures (SSE overloaded_error, reset
			// connections) only while nothing was emitted.
			retry, after, retryErr := a.retryDecision(attempts, err, !emitted)
			if !retry && retryErr != nil {
				eventChan <- ProviderEvent{Type: EventError, Error: retryErr}
				close(eventChan)
				return
			}
			if retry {
				logging.WarnPersist(fmt.Sprintf("Retrying (attempt %d/%d)...", attempts, a.providerOptions.retryLimit()), logging.PersistTimeArg, time.Millisecond*time.Duration(after+100))
				select {
				case <-ctx.Done():
					// context cancelled
					if ctx.Err() != nil {
						eventChan <- ProviderEvent{Type: EventError, Error: ctx.Err()}
					}
					close(eventChan)
					return
				case <-time.After(time.Duration(after) * time.Millisecond):
					continue
				}
			}
			if ctx.Err() != nil {
				eventChan <- ProviderEvent{Type: EventError, Error: ctx.Err()}
			}

			close(eventChan)
			return
		}
	}()
	return eventChan
}

// rateLimitClaimNames maps anthropic-ratelimit-unified-representative-claim header values to human-readable descriptions.
var rateLimitClaimNames = map[string]string{
	"five_hour":        "5-hour session limit",
	"seven_day":        "weekly limit",
	"seven_day_sonnet": "Sonnet weekly limit",
	"seven_day_opus":   "Opus weekly limit",
	"overage":          "extra usage limit",
}

// contextOverflowRe matches the API error: "input length and `max_tokens` exceed context limit: X + Y > Z"
var contextOverflowRe = regexp.MustCompile(`input length and .max_tokens. exceed context limit: (\d+) \+ (\d+) > (\d+)`)

// buildRateLimitError constructs a user-friendly error message from a 429/529 response,
// reading unified rate limit headers to identify the limit type and reset time.
func (a *anthropicClient) buildRateLimitError(attempts int, apierr *anthropic.Error) error {
	claim := ""
	resetsMsg := ""
	if apierr.Response != nil {
		claim = apierr.Response.Header.Get("anthropic-ratelimit-unified-representative-claim")
		if resetStr := apierr.Response.Header.Get("anthropic-ratelimit-unified-reset"); resetStr != "" {
			if ts, parseErr := strconv.ParseInt(resetStr, 10, 64); parseErr == nil {
				resetTime := time.Unix(ts, 0).Local()
				resetsMsg = fmt.Sprintf(", resets at %s", resetTime.Format("15:04 on Jan 2"))
			}
		}
	}

	limitDesc := "rate limit"
	if name, ok := rateLimitClaimNames[claim]; ok {
		limitDesc = name
	}

	msg := fmt.Sprintf("%s reached after %d attempts%s", limitDesc, attempts, resetsMsg)
	if claim == "seven_day_sonnet" || claim == "seven_day_opus" {
		msg += ". Consider switching to a different model (e.g. Claude Haiku)"
	}
	return errors.New(msg)
}

// parseContextOverflowError checks if err is a 400 context-window overflow and returns
// (inputTokens, contextLimit, true) so the caller can compute a safe maxTokens.
func parseContextOverflowError(err error) (inputTokens, contextLimit int64, ok bool) {
	var apierr *anthropic.Error
	if !errors.As(err, &apierr) || apierr.StatusCode != 400 {
		return 0, 0, false
	}
	m := contextOverflowRe.FindStringSubmatch(apierr.Error())
	if len(m) != 4 {
		return 0, 0, false
	}
	in, _ := strconv.ParseInt(m[1], 10, 64)
	lim, _ := strconv.ParseInt(m[3], 10, 64)
	if in == 0 || lim == 0 {
		return 0, 0, false
	}
	return in, lim, true
}

// shouldRetry is the retry decision for failures that cannot have emitted
// anything (HTTP status errors, connection set-up). The beta streaming path
// uses it as is; the paths that track emission call retryDecision.
func (a *anthropicClient) shouldRetry(attempts int, err error) (bool, int64, error) {
	return a.retryDecision(attempts, err, false)
}

// retryDecision analyses err after an API call and returns (retry, delayMs,
// surfacedError), on top of the shared policy in retry.go:
//   - x-should-retry is honoured — the API knows best.
//   - Per-model weekly quota 429s (seven_day_sonnet/opus/seven_day) never
//     resolve by retrying; fail immediately with a clear message.
//   - 408, 409, 429, 5xx and 529 are retried with 500ms × 2^attempt backoff
//     (capped at 32s, up to +25% jitter), or the server's Retry-After.
//   - streamSafe (nothing emitted yet) also retries mid-stream failures: an
//     SSE `error` event (overloaded_error/api_error), which anthropic-sdk-go
//     surfaces as a plain error rather than *anthropic.Error, and broken
//     connections.
func (a *anthropicClient) retryDecision(attempts int, err error, streamSafe bool) (bool, int64, error) {
	r := retryRequest{
		attempts:   attempts,
		limit:      a.providerOptions.retryLimit(),
		err:        err,
		streamSafe: streamSafe,
	}
	var exhausted func(error) error
	var apierr *anthropic.Error
	if errors.As(err, &apierr) && apierr != nil {
		r.status = apierr.StatusCode
		if apierr.Response != nil {
			r.header = apierr.Response.Header
		}
		if apierr.StatusCode == 429 && apierr.Response != nil {
			claim := apierr.Response.Header.Get("anthropic-ratelimit-unified-representative-claim")
			if claim == "seven_day_sonnet" || claim == "seven_day_opus" || claim == "seven_day" {
				return false, 0, a.buildRateLimitError(attempts, apierr)
			}
		}
		if apierr.StatusCode == 429 || apierr.StatusCode == 529 {
			exhausted = func(error) error { return a.buildRateLimitError(attempts, apierr) }
		}
	}

	if cfg := config.Get(); cfg != nil && cfg.Debug {
		logging.Debug("Anthropic retry evaluation", "attempts", attempts, "statusCode", r.status, "streamSafe", streamSafe)
	}

	retry, wait, rerr := decideRetry(r, exhausted)
	var tooLong *RetryAfterTooLongError
	if apierr != nil && (apierr.StatusCode == 429 || apierr.StatusCode == 529) && errors.As(rerr, &tooLong) {
		// Keep the unified rate-limit description (which limit, reset time).
		tooLong.Err = a.buildRateLimitError(attempts, apierr)
	}
	return retry, wait.Milliseconds(), rerr
}

func (a *anthropicClient) toolCalls(msg anthropic.Message) []message.ToolCall {
	var toolCalls []message.ToolCall
	defer func() {
		if len(toolCalls) > 0 {
			attachThinking(toolCalls, encodeThinkingPayload(a.providerOptions.model.APIModel,
				thinkingBlocksOfTurn(msg)))
		}
	}()

	for _, block := range msg.Content {
		switch variant := block.AsAny().(type) {
		case anthropic.ToolUseBlock:
			toolCall := message.ToolCall{
				ID:       variant.ID,
				Name:     variant.Name,
				Input:    string(variant.Input),
				Type:     string(variant.Type),
				Finished: true,
			}
			toolCalls = append(toolCalls, toolCall)
		}
	}

	return toolCalls
}

func (a *anthropicClient) usage(msg anthropic.Message) TokenUsage {
	return TokenUsage{
		InputTokens:         msg.Usage.InputTokens,
		OutputTokens:        msg.Usage.OutputTokens,
		CacheCreationTokens: msg.Usage.CacheCreationInputTokens,
		CacheReadTokens:     msg.Usage.CacheReadInputTokens,
	}
}

func WithAnthropicBedrock(useBedrock bool) AnthropicOption {
	return func(options *anthropicOptions) {
		options.useBedrock = useBedrock
	}
}

func WithAnthropicDisableCache() AnthropicOption {
	return func(options *anthropicOptions) {
		options.disableCache = true
	}
}

// thinkingBudgetTokens returns the number of budget tokens for the given thinking mode.
// Returns 0 when thinking is disabled or mode is empty.
func thinkingBudgetTokens(mode config.ThinkingMode, reasoningEffort string, maxTokens int64) int64 {
	if maxTokens > 1 {
		switch strings.ToLower(strings.TrimSpace(reasoningEffort)) {
		case "low":
			budget := int64(float64(maxTokens) * 0.2)
			if budget < 1 {
				budget = 1
			}
			if budget >= maxTokens {
				budget = maxTokens - 1
			}
			return budget
		case "medium":
			budget := int64(float64(maxTokens) * 0.4)
			if budget < 1 {
				budget = 1
			}
			if budget >= maxTokens {
				budget = maxTokens - 1
			}
			return budget
		case "high":
			budget := int64(float64(maxTokens) * 0.8)
			if budget < 1 {
				budget = 1
			}
			if budget >= maxTokens {
				budget = maxTokens - 1
			}
			return budget
		case "xhigh":
			budget := int64(float64(maxTokens) * 0.9)
			if budget < 1 {
				budget = 1
			}
			if budget >= maxTokens {
				budget = maxTokens - 1
			}
			return budget
		case "max":
			return maxTokens - 1
		}
	}

	const minBudget = int64(1024)
	switch mode {
	case config.ThinkingLow:
		budget := int64(float64(maxTokens) * 0.2)
		if budget < minBudget {
			budget = minBudget
		}
		return budget
	case config.ThinkingMedium:
		budget := int64(float64(maxTokens) * 0.5)
		if budget < minBudget*2 {
			budget = minBudget * 2
		}
		return budget
	case config.ThinkingHigh:
		budget := int64(float64(maxTokens) * 0.8)
		if budget < minBudget*4 {
			budget = minBudget * 4
		}
		return budget
	default:
		return 0
	}
}

func WithAnthropicThinkingMode(mode config.ThinkingMode) AnthropicOption {
	return func(options *anthropicOptions) {
		options.thinkingMode = mode
	}
}

func WithAnthropicReasoningEffort(effort string) AnthropicOption {
	return func(options *anthropicOptions) {
		defaultReasoningEffort := "medium"
		switch normalizedEffort := strings.ToLower(strings.TrimSpace(effort)); normalizedEffort {
		case "low", "medium", "high", "xhigh", "max":
			defaultReasoningEffort = normalizedEffort
		case "":
			// Keep default.
		default:
			logging.Warn("Invalid anthropic reasoning effort, using default: medium")
		}
		options.reasoningEffort = defaultReasoningEffort
	}
}

// countThinking counts thinking and redacted_thinking blocks in msgs.
func countThinking(msgs []anthropic.MessageParam) int {
	n := 0
	for _, m := range msgs {
		for _, b := range m.Content {
			if b.OfThinking != nil || b.OfRedactedThinking != nil {
				n++
			}
		}
	}
	return n
}

// containsThinking reports whether any message carries a thinking or
// redacted_thinking block.
func containsThinking(msgs []anthropic.MessageParam) bool {
	for _, m := range msgs {
		for _, b := range m.Content {
			if b.OfThinking != nil || b.OfRedactedThinking != nil {
				return true
			}
		}
	}
	return false
}
