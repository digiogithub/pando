package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/document"
	brtypes "github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/aws/smithy-go"
	smithymiddleware "github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/message"
)

// bedrockRuntimeAPI is the part of bedrock-runtime the Converse client uses.
// The stream is returned behind bedrockEventStream so tests can fake it.
type bedrockRuntimeAPI interface {
	Converse(ctx context.Context, in *bedrockruntime.ConverseInput) (*bedrockruntime.ConverseOutput, error)
	ConverseStream(ctx context.Context, in *bedrockruntime.ConverseStreamInput) (bedrockEventStream, error)
}

// bedrockEventStream is the reader side of a ConverseStream response.
type bedrockEventStream interface {
	Events() <-chan brtypes.ConverseStreamOutput
	Close() error
	Err() error
}

// bedrockSDKRuntime adapts the SDK client to bedrockRuntimeAPI.
type bedrockSDKRuntime struct{ client *bedrockruntime.Client }

func (r bedrockSDKRuntime) Converse(ctx context.Context, in *bedrockruntime.ConverseInput) (*bedrockruntime.ConverseOutput, error) {
	return r.client.Converse(ctx, in)
}

func (r bedrockSDKRuntime) ConverseStream(ctx context.Context, in *bedrockruntime.ConverseStreamInput) (bedrockEventStream, error) {
	out, err := r.client.ConverseStream(ctx, in)
	if err != nil {
		return nil, err
	}
	return out.GetStream(), nil
}

// bedrockConverseClient drives every non-Claude Bedrock model (Amazon Nova,
// Meta Llama, DeepSeek, Mistral, OpenAI gpt-oss, Qwen, …) through the
// model-agnostic Converse / ConverseStream API.
type bedrockConverseClient struct {
	providerOptions providerClientOptions
	options         bedrockOptions
	region          string
	api             bedrockRuntimeAPI

	// mu guards the adaptations learnt from ValidationExceptions, which hold
	// for the lifetime of the client (one model).
	mu sync.Mutex
	// modelID is the ID sent; it gains an inference profile prefix when the
	// model cannot run on demand in the region.
	modelID string
	// noTools / noSystem / noStreamTools record model limitations: no tool
	// use at all, no system prompt, or no tool use while streaming.
	noTools       bool
	noSystem      bool
	noStreamTools bool
}

func newBedrockConverseClient(opts providerClientOptions, bopts bedrockOptions, region string) (*bedrockConverseClient, error) {
	c := &bedrockConverseClient{
		providerOptions: opts,
		options:         bopts,
		region:          region,
		modelID:         opts.model.APIModel,
		api:             bopts.runtime,
	}
	if c.api != nil {
		return c, nil
	}
	cfg, err := models.LoadBedrockAWSConfig(context.Background(), region)
	if err != nil {
		return nil, fmt.Errorf("bedrock: load AWS config: %w", err)
	}
	client := bedrockruntime.NewFromConfig(cfg, func(o *bedrockruntime.Options) {
		if key := models.BedrockAPIKey(opts.apiKey); key != "" {
			o.BearerAuthTokenProvider = models.BedrockStaticToken(key)
			o.AuthSchemePreference = []string{"httpBearerAuth"}
		}
		if bopts.baseURL != "" {
			o.BaseEndpoint = aws.String(bopts.baseURL)
		}
		if bopts.httpClient != nil {
			o.HTTPClient = bopts.httpClient
		}
		o.APIOptions = append(o.APIOptions, decorateBedrockStack(opts.requestInfo()))
		// Retries are ours (shouldRetry): they honour the client's retry
		// budget and never replay a stream that already emitted deltas.
		o.Retryer = aws.NopRetryer{}
	})
	c.api = bedrockSDKRuntime{client: client}
	return c, nil
}

// decorateBedrockStack applies the request decorator in the build step, so the
// added headers are part of what SigV4 signs.
func decorateBedrockStack(info RequestInfo) func(*smithymiddleware.Stack) error {
	return func(stack *smithymiddleware.Stack) error {
		return stack.Build.Add(smithymiddleware.BuildMiddlewareFunc("PandoRequestDecorator",
			func(ctx context.Context, in smithymiddleware.BuildInput, next smithymiddleware.BuildHandler) (smithymiddleware.BuildOutput, smithymiddleware.Metadata, error) {
				if req, ok := in.Request.(*smithyhttp.Request); ok {
					applyDecoratedHeaders(req.Request.WithContext(ctx), info)
				}
				return next.HandleBuild(ctx, in)
			}), smithymiddleware.After)
	}
}

// ---------------------------------------------------------------------------
// Model capabilities

// bedrockConverseSupportsCache reports whether the model accepts Converse
// cachePoint blocks (explicit prompt caching). AWS "Supported models" table,
// 2026-12-26: Nova Micro / Lite / Pro and Nova 2 Lite, in system and messages
// only (not tools), 5-minute TTL only (no ttl field), up to 4 checkpoints.
// Other non-Claude models either cache implicitly or not at all and reject
// the block.
func bedrockConverseSupportsCache(apiModel string) bool {
	id := models.BedrockBaseModelID(apiModel)
	for _, p := range []string{"amazon.nova-micro", "amazon.nova-lite", "amazon.nova-pro", "amazon.nova-2-lite"} {
		if strings.HasPrefix(id, p) {
			return true
		}
	}
	return false
}

// bedrockEffortLevel maps a Pando effort onto the low/medium/high scale the
// Bedrock models use; "" means "leave the model default", "off" disables.
func bedrockEffortLevel(effort string) string {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "":
		return ""
	case "none", "off", "disabled", "false":
		return "off"
	case "minimal", "low":
		return "low"
	case "medium":
		return "medium"
	default: // high, xhigh, max, and anything stronger
		return "high"
	}
}

// bedrockReasoningFields returns the additionalModelRequestFields that set
// the reasoning effort, and whether inference parameters must be omitted.
//
//   - OpenAI gpt-oss: Converse forwards extra Chat Completions fields, so
//     {"reasoning_effort": "low|medium|high"} (AWS OpenAI model parameters).
//   - Amazon Nova 2: {"reasoningConfig": {"type": "enabled",
//     "maxReasoningEffort": …}}; with "high", maxTokens/temperature/topP must
//     be unset (Nova 2 extended thinking guide).
//
// DeepSeek R1 and other always-reasoning models need nothing: their
// reasoning arrives as reasoningContent blocks.
func bedrockReasoningFields(apiModel, effort string) (map[string]any, bool) {
	level := bedrockEffortLevel(effort)
	if level == "" {
		return nil, false
	}
	id := models.BedrockBaseModelID(apiModel)
	switch {
	case strings.HasPrefix(id, "openai.gpt-oss"):
		if level == "off" {
			level = "low" // gpt-oss cannot turn reasoning off
		}
		return map[string]any{"reasoning_effort": level}, false
	case strings.HasPrefix(id, "amazon.nova-2-"):
		if level == "off" {
			return map[string]any{"reasoningConfig": map[string]any{"type": "disabled"}}, false
		}
		return map[string]any{"reasoningConfig": map[string]any{
			"type":               "enabled",
			"maxReasoningEffort": level,
		}}, level == "high"
	}
	return nil, false
}

// ---------------------------------------------------------------------------
// Request building

// bedrockRequest is the model-independent part of a Converse request.
type bedrockRequest struct {
	modelID    string
	system     []brtypes.SystemContentBlock
	messages   []brtypes.Message
	toolConfig *brtypes.ToolConfiguration
	inference  *brtypes.InferenceConfiguration
	additional document.Interface
}

func (c *bedrockConverseClient) snapshot() (modelID string, noTools, noSystem, noStreamTools bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.modelID, c.noTools, c.noSystem, c.noStreamTools
}

func (c *bedrockConverseClient) buildRequest(messages []message.Message, toolList []tools.BaseTool, streaming bool) bedrockRequest {
	modelID, noTools, noSystem, noStreamTools := c.snapshot()
	useTools := len(toolList) > 0 && !noTools && !(streaming && noStreamTools)
	cache := !c.options.disableCache && bedrockConverseSupportsCache(modelID)
	attachments := c.providerOptions.model.SupportsAttachments

	msgs := bedrockConvertMessages(messages, useTools, attachments)

	req := bedrockRequest{modelID: modelID}
	sys := strings.TrimSpace(c.providerOptions.systemMessage)
	if sys != "" {
		if noSystem {
			msgs = bedrockPrependUserText(msgs, c.providerOptions.systemMessage)
		} else {
			req.system = []brtypes.SystemContentBlock{&brtypes.SystemContentBlockMemberText{Value: c.providerOptions.systemMessage}}
			if cache {
				req.system = append(req.system, &brtypes.SystemContentBlockMemberCachePoint{
					Value: brtypes.CachePointBlock{Type: brtypes.CachePointTypeDefault},
				})
			}
		}
	}
	if cache {
		bedrockAddMessageCachePoint(msgs)
	}
	req.messages = msgs

	if useTools {
		req.toolConfig = bedrockToolConfig(toolList)
	}

	fields, omitInference := bedrockReasoningFields(modelID, c.options.reasoningEffort)
	if fields != nil {
		req.additional = document.NewLazyDocument(fields)
	}
	if !omitInference && c.providerOptions.maxTokens > 0 {
		req.inference = &brtypes.InferenceConfiguration{MaxTokens: aws.Int32(clampInt32(c.providerOptions.maxTokens))}
	}
	return req
}

func clampInt32(v int64) int32 {
	if v > math.MaxInt32 {
		return math.MaxInt32
	}
	if v < 0 {
		return 0
	}
	return int32(v)
}

func (r bedrockRequest) converseInput() *bedrockruntime.ConverseInput {
	return &bedrockruntime.ConverseInput{
		ModelId:                      aws.String(r.modelID),
		System:                       r.system,
		Messages:                     r.messages,
		ToolConfig:                   r.toolConfig,
		InferenceConfig:              r.inference,
		AdditionalModelRequestFields: r.additional,
	}
}

func (r bedrockRequest) converseStreamInput() *bedrockruntime.ConverseStreamInput {
	return &bedrockruntime.ConverseStreamInput{
		ModelId:                      aws.String(r.modelID),
		System:                       r.system,
		Messages:                     r.messages,
		ToolConfig:                   r.toolConfig,
		InferenceConfig:              r.inference,
		AdditionalModelRequestFields: r.additional,
	}
}

// bedrockToolConfig turns Pando tools into Converse tool specs.
func bedrockToolConfig(toolList []tools.BaseTool) *brtypes.ToolConfiguration {
	specs := make([]brtypes.Tool, 0, len(toolList))
	for _, t := range toolList {
		info := t.Info()
		required := info.Required
		if required == nil {
			required = []string{}
		}
		properties := info.Parameters
		if properties == nil {
			properties = map[string]any{}
		}
		schema := map[string]any{
			"type":       "object",
			"properties": properties,
			"required":   required,
		}
		spec := brtypes.ToolSpecification{
			Name:        aws.String(info.Name),
			InputSchema: &brtypes.ToolInputSchemaMemberJson{Value: document.NewLazyDocument(schema)},
		}
		if d := strings.TrimSpace(info.Description); d != "" {
			spec.Description = aws.String(info.Description)
		}
		specs = append(specs, &brtypes.ToolMemberToolSpec{Value: spec})
	}
	return &brtypes.ToolConfiguration{Tools: specs}
}

// bedrockImageFormat maps a MIME type onto a Converse image format.
func bedrockImageFormat(mime string) (brtypes.ImageFormat, bool) {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/png":
		return brtypes.ImageFormatPng, true
	case "image/jpeg", "image/jpg":
		return brtypes.ImageFormatJpeg, true
	case "image/gif":
		return brtypes.ImageFormatGif, true
	case "image/webp":
		return brtypes.ImageFormatWebp, true
	}
	return "", false
}

func bedrockImageBlock(bc message.BinaryContent) (brtypes.ImageBlock, bool) {
	format, ok := bedrockImageFormat(bc.MIMEType)
	if !ok || len(bc.Data) == 0 {
		return brtypes.ImageBlock{}, false
	}
	return brtypes.ImageBlock{Format: format, Source: &brtypes.ImageSourceMemberBytes{Value: bc.Data}}, true
}

// bedrockConvertMessages converts Pando history into Converse messages.
//
// Converse requires alternating user/assistant turns starting with a user
// turn, rejects blank text blocks, and refuses toolUse/toolResult blocks when
// the request has no toolConfig. With useTools false, past tool calls and
// results are therefore rendered as text so a tool-free request (summaries,
// models without tool use) still sees what happened.
func bedrockConvertMessages(messages []message.Message, useTools, attachments bool) []brtypes.Message {
	replayable := replayableToolCallIDs(messages)
	var out []brtypes.Message
	add := func(role brtypes.ConversationRole, blocks []brtypes.ContentBlock) {
		if len(blocks) == 0 {
			return
		}
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Content = append(out[n-1].Content, blocks...)
			return
		}
		out = append(out, brtypes.Message{Role: role, Content: blocks})
	}

	for _, msg := range messages {
		switch msg.Role {
		case message.User:
			var blocks []brtypes.ContentBlock
			if text := msg.Content().String(); strings.TrimSpace(text) != "" {
				blocks = append(blocks, &brtypes.ContentBlockMemberText{Value: text})
			}
			if attachments {
				for _, bc := range msg.BinaryContent() {
					if img, ok := bedrockImageBlock(bc); ok {
						blocks = append(blocks, &brtypes.ContentBlockMemberImage{Value: img})
					}
				}
			}
			add(brtypes.ConversationRoleUser, blocks)

		case message.Assistant:
			var blocks []brtypes.ContentBlock
			if text := msg.Content().String(); strings.TrimSpace(text) != "" {
				blocks = append(blocks, &brtypes.ContentBlockMemberText{Value: text})
			}
			for _, call := range msg.ToolCalls() {
				if !replayable[call.ID] {
					continue
				}
				if useTools {
					blocks = append(blocks, &brtypes.ContentBlockMemberToolUse{Value: brtypes.ToolUseBlock{
						ToolUseId: aws.String(call.ID),
						Name:      aws.String(call.Name),
						Input:     document.NewLazyDocument(sanitizeToolCallArgumentsMap(call.Name, call.Input)),
					}})
				} else {
					blocks = append(blocks, &brtypes.ContentBlockMemberText{
						Value: fmt.Sprintf("[called tool %s with %s]", call.Name, sanitizeToolCallArguments(call.Name, call.Input)),
					})
				}
			}
			add(brtypes.ConversationRoleAssistant, blocks)

		case message.Tool:
			var blocks []brtypes.ContentBlock
			for _, result := range msg.ToolResults() {
				if !replayable[result.ToolCallID] {
					continue
				}
				text := result.Content
				if result.IsError {
					// The toolResult status field is Claude-only on Bedrock.
					text = "Error: " + text
				}
				if strings.TrimSpace(text) == "" {
					text = "(no output)"
				}
				if !useTools {
					blocks = append(blocks, &brtypes.ContentBlockMemberText{
						Value: fmt.Sprintf("[result of tool %s]\n%s", result.Name, text),
					})
					continue
				}
				content := []brtypes.ToolResultContentBlock{&brtypes.ToolResultContentBlockMemberText{Value: text}}
				if attachments {
					for _, img := range result.Images {
						if block, ok := bedrockImageBlock(img); ok {
							content = append(content, &brtypes.ToolResultContentBlockMemberImage{Value: block})
						}
					}
				}
				blocks = append(blocks, &brtypes.ContentBlockMemberToolResult{Value: brtypes.ToolResultBlock{
					ToolUseId: aws.String(result.ToolCallID),
					Content:   content,
				}})
			}
			add(brtypes.ConversationRoleUser, blocks)
		}
	}

	if len(out) > 0 && out[0].Role != brtypes.ConversationRoleUser {
		out = append([]brtypes.Message{{
			Role:    brtypes.ConversationRoleUser,
			Content: []brtypes.ContentBlock{&brtypes.ContentBlockMemberText{Value: "(conversation continues)"}},
		}}, out...)
	}
	return out
}

// bedrockPrependUserText puts text (a system prompt the model cannot take as
// such) at the start of the first user turn.
func bedrockPrependUserText(msgs []brtypes.Message, text string) []brtypes.Message {
	block := &brtypes.ContentBlockMemberText{Value: text}
	if len(msgs) == 0 || msgs[0].Role != brtypes.ConversationRoleUser {
		return append([]brtypes.Message{{Role: brtypes.ConversationRoleUser, Content: []brtypes.ContentBlock{block}}}, msgs...)
	}
	first := msgs[0]
	first.Content = append([]brtypes.ContentBlock{block}, first.Content...)
	msgs[0] = first
	return msgs
}

// bedrockAddMessageCachePoint ends the last user turn with a cache
// checkpoint, so the whole conversation so far is cached for the next turn
// (the system checkpoint covers the prefix on its own). Two checkpoints in
// total stays well under the limit of four.
func bedrockAddMessageCachePoint(msgs []brtypes.Message) {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role != brtypes.ConversationRoleUser {
			continue
		}
		msgs[i].Content = append(msgs[i].Content, &brtypes.ContentBlockMemberCachePoint{
			Value: brtypes.CachePointBlock{Type: brtypes.CachePointTypeDefault},
		})
		return
	}
}

// ---------------------------------------------------------------------------
// Responses

// bedrockStopReason maps a Converse stop reason onto Pando's, with details
// the user must see for blocked or malformed output.
func bedrockStopReason(reason brtypes.StopReason) (message.FinishReason, string) {
	switch reason {
	case "", brtypes.StopReasonEndTurn, brtypes.StopReasonStopSequence:
		return message.FinishReasonEndTurn, ""
	case brtypes.StopReasonToolUse:
		return message.FinishReasonToolUse, ""
	case brtypes.StopReasonMaxTokens:
		return message.FinishReasonMaxTokens, ""
	case brtypes.StopReasonModelContextWindowExceeded:
		return message.FinishReasonContextExceeded, ""
	case brtypes.StopReasonGuardrailIntervened:
		return message.FinishReasonRefusal, "Bedrock stopped: a guardrail intervened (guardrail_intervened)"
	case brtypes.StopReasonContentFiltered:
		return message.FinishReasonRefusal, "Bedrock stopped: the response was blocked by content filters (content_filtered)"
	case brtypes.StopReasonMalformedModelOutput, brtypes.StopReasonMalformedToolUse:
		return message.FinishReasonError, fmt.Sprintf("Bedrock stopped: the model produced an invalid response or tool call (%s)", reason)
	}
	return message.FinishReasonUnknown, ""
}

func bedrockUsage(u *brtypes.TokenUsage) TokenUsage {
	if u == nil {
		return TokenUsage{}
	}
	usage := TokenUsage{
		// With caching, inputTokens counts only the uncached input.
		InputTokens:         int64(aws.ToInt32(u.InputTokens)),
		OutputTokens:        int64(aws.ToInt32(u.OutputTokens)),
		CacheReadTokens:     int64(aws.ToInt32(u.CacheReadInputTokens)),
		CacheCreationTokens: int64(aws.ToInt32(u.CacheWriteInputTokens)),
	}
	for _, d := range u.CacheDetails {
		if d.Ttl == brtypes.CacheTTLOneHour {
			usage.CacheCreation1hTokens += int64(aws.ToInt32(d.InputTokens))
		}
	}
	return usage
}

// bedrockRedacted is the placeholder Nova 2 returns instead of its reasoning.
const bedrockRedacted = "[REDACTED]"

// bedrockDocumentJSON renders a tool input document as JSON.
func bedrockDocumentJSON(d document.Interface) string {
	if d == nil {
		return "{}"
	}
	var v any
	if err := d.UnmarshalSmithyDocument(&v); err != nil {
		return "{}"
	}
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return "{}"
	}
	return string(b)
}

// bedrockParseOutput reads a non-streaming Converse response.
func bedrockParseOutput(out *bedrockruntime.ConverseOutput) (*ProviderResponse, string) {
	var text, thinking strings.Builder
	var calls []message.ToolCall
	if msg, ok := out.Output.(*brtypes.ConverseOutputMemberMessage); ok {
		for _, block := range msg.Value.Content {
			switch b := block.(type) {
			case *brtypes.ContentBlockMemberText:
				text.WriteString(b.Value)
			case *brtypes.ContentBlockMemberReasoningContent:
				if r, ok := b.Value.(*brtypes.ReasoningContentBlockMemberReasoningText); ok {
					if t := aws.ToString(r.Value.Text); t != bedrockRedacted {
						thinking.WriteString(t)
					}
				}
			case *brtypes.ContentBlockMemberToolUse:
				calls = append(calls, message.ToolCall{
					ID:       aws.ToString(b.Value.ToolUseId),
					Name:     aws.ToString(b.Value.Name),
					Input:    bedrockDocumentJSON(b.Value.Input),
					Type:     "function",
					Finished: true,
				})
			}
		}
	}
	t, content := extractThinkTags(text.String())
	thinkingText := thinking.String() + t
	finish, details := bedrockStopReason(out.StopReason)
	calls = dropIncompleteToolCalls(calls)
	if finish == message.FinishReasonMaxTokens {
		calls = dropTruncatedToolCalls(calls)
	}
	if len(calls) > 0 {
		finish, details = message.FinishReasonToolUse, ""
	}
	return &ProviderResponse{
		Content:      content,
		ToolCalls:    calls,
		Usage:        bedrockUsage(out.Usage),
		FinishReason: finish,
		StopDetails:  details,
	}, thinkingText
}

// ---------------------------------------------------------------------------
// Errors, adaptation and retries

func bedrockErrorCode(err error) (code, msg string) {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		return apiErr.ErrorCode(), apiErr.ErrorMessage()
	}
	return "", ""
}

// bedrockRetryableCodes are transient failures: throttling, overload, a model
// still loading, server errors and timeouts.
var bedrockRetryableCodes = map[string]bool{
	"ThrottlingException":         true,
	"ServiceUnavailableException": true,
	"ModelNotReadyException":      true,
	"InternalServerException":     true,
	"ModelTimeoutException":       true,
	"ModelStreamErrorException":   true,
	"TooManyRequestsException":    true,
}

func isBedrockRetryable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if code, _ := bedrockErrorCode(err); code != "" {
		return bedrockRetryableCodes[code]
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	return contains(err.Error(), "connection reset", "unexpected eof", "too many requests", "throttl")
}

// bedrockMaxBackoff caps one retry wait.
const bedrockMaxBackoff = time.Duration(maxDelayMs) * time.Millisecond

func (c *bedrockConverseClient) shouldRetry(attempts int, err error) (bool, time.Duration, error) {
	if !isBedrockRetryable(err) {
		return false, 0, err
	}
	if attempts > c.providerOptions.retryLimit() {
		return false, 0, fmt.Errorf("maximum retry attempts reached (%d): %w", c.providerOptions.retryLimit(), err)
	}
	backoff := time.Duration(baseDelayMs) * time.Millisecond * time.Duration(1<<min(attempts-1, 10))
	if code, _ := bedrockErrorCode(err); code == "ModelNotReadyException" && backoff < 5*time.Second {
		// A cold model takes seconds to load; short waits only burn retries.
		backoff = 5 * time.Second
	}
	backoff += backoff / 5 // jitter-free 20% margin, like the other clients
	if backoff > bedrockMaxBackoff {
		backoff = bedrockMaxBackoff
	}
	return true, backoff, nil
}

func (c *bedrockConverseClient) waitRetry(ctx context.Context, attempts int, after time.Duration, err error) bool {
	logging.WarnPersist(fmt.Sprintf("Bedrock: retrying after %s... attempt %d of %d", err, attempts, c.providerOptions.retryLimit()),
		logging.PersistTimeArg, after+100*time.Millisecond)
	select {
	case <-ctx.Done():
		return false
	case <-time.After(after):
		return true
	}
}

// bedrockProfilePrefixFor picks the inference profile prefix used when a
// model cannot run on demand: PANDO_BEDROCK_INFERENCE_PROFILE when set, else
// the region's geography, else "us".
func bedrockProfilePrefixFor(region string) string {
	switch o := strings.ToLower(strings.TrimSpace(os.Getenv(bedrockInferenceProfileEnv))); o {
	case "", "none", "off", "false", "0":
	default:
		return o
	}
	if geo := bedrockGeoPrefix(region); geo != "" {
		return geo
	}
	return "us"
}

// adapt inspects a ValidationException for a limitation the client can work
// around (profile-only model, no tool use, no system prompt, no tool use in
// streaming mode) and records it. It reports whether the request should be
// rebuilt and sent again.
func (c *bedrockConverseClient) adapt(err error, streaming, hadTools, hadSystem bool) bool {
	code, msg := bedrockErrorCode(err)
	if code != "ValidationException" {
		return false
	}
	m := strings.ToLower(msg)
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case strings.Contains(m, "inference profile") && strings.Contains(m, "on-demand"):
		if models.BedrockHasProfilePrefix(c.modelID) {
			return false
		}
		c.modelID = bedrockProfilePrefixFor(c.region) + "." + c.modelID
		logging.Info("Bedrock model needs an inference profile; retrying", "model", c.modelID)
		return true
	case hadTools && streaming && strings.Contains(m, "tool") && strings.Contains(m, "stream"):
		if c.noStreamTools {
			return false
		}
		c.noStreamTools = true
		logging.Info("Bedrock model has no tool use while streaming; using Converse", "model", c.modelID)
		return true
	case hadTools && strings.Contains(m, "tool") && (strings.Contains(m, "support") || strings.Contains(m, "toolconfig")):
		if c.noTools {
			return false
		}
		c.noTools = true
		logging.Warn("Bedrock model does not support tool use; tools disabled", "model", c.modelID)
		return true
	case hadSystem && strings.Contains(m, "system") && strings.Contains(m, "support"):
		if c.noSystem {
			return false
		}
		c.noSystem = true
		logging.Info("Bedrock model takes no system prompt; sending it as user text", "model", c.modelID)
		return true
	}
	return false
}

// ---------------------------------------------------------------------------
// ProviderClient

func (c *bedrockConverseClient) send(ctx context.Context, messages []message.Message, toolList []tools.BaseTool) (*ProviderResponse, error) {
	resp, _, err := c.converse(ctx, messages, toolList)
	return resp, err
}

// converse runs a non-streaming request with retries and adaptations,
// returning the response and its reasoning text.
func (c *bedrockConverseClient) converse(ctx context.Context, messages []message.Message, toolList []tools.BaseTool) (*ProviderResponse, string, error) {
	attempts := 0
	adaptations := 0
	for {
		attempts++
		req := c.buildRequest(messages, toolList, false)
		if len(req.messages) == 0 {
			return nil, "", errors.New("no messages to send to Bedrock")
		}
		out, err := c.api.Converse(ctx, req.converseInput())
		if err != nil {
			if adaptations < 3 && c.adapt(err, false, req.toolConfig != nil, len(req.system) > 0) {
				adaptations++
				attempts--
				continue
			}
			retry, after, retryErr := c.shouldRetry(attempts, err)
			if !retry {
				return nil, "", retryErr
			}
			if !c.waitRetry(ctx, attempts, after, err) {
				return nil, "", ctx.Err()
			}
			continue
		}
		resp, thinking := bedrockParseOutput(out)
		return resp, thinking, nil
	}
}

// bedrockToolState accumulates one streamed tool call.
type bedrockToolState struct {
	call    message.ToolCall
	input   strings.Builder
	stopped bool
}

func (c *bedrockConverseClient) stream(ctx context.Context, messages []message.Message, toolList []tools.BaseTool) <-chan ProviderEvent {
	eventChan := make(chan ProviderEvent)
	debug := false
	if cfg := config.Get(); cfg != nil && cfg.Debug {
		debug = true
	}

	go func() {
		defer close(eventChan)
		eventChan <- ProviderEvent{Type: EventContentStart}

		attempts := 0
		adaptations := 0
		for {
			attempts++
			_, _, _, noStreamTools := c.snapshot()
			if noStreamTools && len(toolList) > 0 {
				c.streamViaConverse(ctx, eventChan, messages, toolList)
				return
			}
			req := c.buildRequest(messages, toolList, true)
			if len(req.messages) == 0 {
				eventChan <- ProviderEvent{Type: EventError, Error: errors.New("no messages to send to Bedrock")}
				return
			}
			if debug {
				logging.Debug("Bedrock ConverseStream started", "model", req.modelID, "attempt", attempts)
			}

			es, err := c.api.ConverseStream(ctx, req.converseStreamInput())
			if err == nil {
				var emitted bool
				var done bool
				emitted, done, err = c.consumeStream(ctx, es, eventChan)
				if done {
					return
				}
				if emitted {
					// A retry would duplicate what the caller already has.
					eventChan <- ProviderEvent{Type: EventError, Error: err}
					return
				}
			}

			if adaptations < 3 && c.adapt(err, true, req.toolConfig != nil, len(req.system) > 0) {
				adaptations++
				attempts--
				continue
			}
			retry, after, retryErr := c.shouldRetry(attempts, err)
			if !retry {
				eventChan <- ProviderEvent{Type: EventError, Error: retryErr}
				return
			}
			if !c.waitRetry(ctx, attempts, after, err) {
				eventChan <- ProviderEvent{Type: EventError, Error: ctx.Err()}
				return
			}
		}
	}()
	return eventChan
}

// streamViaConverse serves a stream request with a non-streaming call, for
// models that only support tool use in Converse.
func (c *bedrockConverseClient) streamViaConverse(ctx context.Context, eventChan chan<- ProviderEvent, messages []message.Message, toolList []tools.BaseTool) {
	resp, thinking, err := c.converse(ctx, messages, toolList)
	if err != nil {
		eventChan <- ProviderEvent{Type: EventError, Error: err}
		return
	}
	if thinking != "" {
		eventChan <- ProviderEvent{Type: EventThinkingDelta, Thinking: thinking}
	}
	if resp.Content != "" {
		eventChan <- ProviderEvent{Type: EventContentDelta, Content: resp.Content}
	}
	for i := range resp.ToolCalls {
		call := resp.ToolCalls[i]
		eventChan <- ProviderEvent{Type: EventToolUseStart, ToolCall: &message.ToolCall{ID: call.ID, Name: call.Name, Type: call.Type}}
		eventChan <- ProviderEvent{Type: EventToolUseDelta, ToolCall: &message.ToolCall{ID: call.ID, Input: call.Input}}
		eventChan <- ProviderEvent{Type: EventToolUseStop, ToolCall: &message.ToolCall{ID: call.ID}}
	}
	eventChan <- ProviderEvent{Type: EventContentStop}
	eventChan <- ProviderEvent{Type: EventComplete, Response: resp}
}

// consumeStream reads one ConverseStream. done means the stream reached a
// final event (complete or error already sent); otherwise err holds the
// failure and emitted tells whether deltas reached the caller.
func (c *bedrockConverseClient) consumeStream(ctx context.Context, es bedrockEventStream, eventChan chan<- ProviderEvent) (emitted, done bool, err error) {
	defer es.Close()

	var content strings.Builder
	parser := &thinkTagParser{}
	toolsByIndex := map[int32]*bedrockToolState{}
	var order []*bedrockToolState
	var stopReason brtypes.StopReason
	var usage *brtypes.TokenUsage
	sawStop := false

	emitText := func(delta string) {
		thinking, regular := parser.feed(delta)
		if thinking != "" {
			eventChan <- ProviderEvent{Type: EventThinkingDelta, Thinking: thinking}
			emitted = true
		}
		if regular != "" {
			eventChan <- ProviderEvent{Type: EventContentDelta, Content: regular}
			content.WriteString(regular)
			emitted = true
		}
	}

	stopTool := func(st *bedrockToolState) {
		if st == nil || st.stopped {
			return
		}
		st.stopped = true
		eventChan <- ProviderEvent{Type: EventToolUseStop, ToolCall: &message.ToolCall{ID: st.call.ID}}
	}

	events := es.Events()
loop:
	for {
		select {
		case <-ctx.Done():
			return emitted, false, ctx.Err()
		case ev, ok := <-events:
			if !ok {
				break loop
			}
			switch e := ev.(type) {
			case *brtypes.ConverseStreamOutputMemberContentBlockStart:
				if start, ok := e.Value.Start.(*brtypes.ContentBlockStartMemberToolUse); ok {
					st := &bedrockToolState{call: message.ToolCall{
						ID:   aws.ToString(start.Value.ToolUseId),
						Name: aws.ToString(start.Value.Name),
						Type: "function",
					}}
					toolsByIndex[aws.ToInt32(e.Value.ContentBlockIndex)] = st
					order = append(order, st)
					eventChan <- ProviderEvent{Type: EventToolUseStart, ToolCall: &message.ToolCall{ID: st.call.ID, Name: st.call.Name, Type: st.call.Type}}
					emitted = true
				}
			case *brtypes.ConverseStreamOutputMemberContentBlockDelta:
				switch d := e.Value.Delta.(type) {
				case *brtypes.ContentBlockDeltaMemberText:
					emitText(d.Value)
				case *brtypes.ContentBlockDeltaMemberReasoningContent:
					if t, ok := d.Value.(*brtypes.ReasoningContentBlockDeltaMemberText); ok && t.Value != "" && t.Value != bedrockRedacted {
						eventChan <- ProviderEvent{Type: EventThinkingDelta, Thinking: t.Value}
						emitted = true
					}
				case *brtypes.ContentBlockDeltaMemberToolUse:
					st := toolsByIndex[aws.ToInt32(e.Value.ContentBlockIndex)]
					if st == nil {
						continue
					}
					if in := aws.ToString(d.Value.Input); in != "" {
						st.input.WriteString(in)
						eventChan <- ProviderEvent{Type: EventToolUseDelta, ToolCall: &message.ToolCall{ID: st.call.ID, Input: in}}
						emitted = true
					}
				}
			case *brtypes.ConverseStreamOutputMemberContentBlockStop:
				stopTool(toolsByIndex[aws.ToInt32(e.Value.ContentBlockIndex)])
			case *brtypes.ConverseStreamOutputMemberMessageStop:
				stopReason = e.Value.StopReason
				sawStop = true
			case *brtypes.ConverseStreamOutputMemberMetadata:
				usage = e.Value.Usage
			}
		}
	}

	if err := es.Err(); err != nil {
		return emitted, false, err
	}
	if !sawStop && !emitted {
		return false, false, errors.New("bedrock stream ended without a response")
	}

	thinking, regular := parser.flush()
	if thinking != "" {
		eventChan <- ProviderEvent{Type: EventThinkingDelta, Thinking: thinking}
	}
	if regular != "" {
		eventChan <- ProviderEvent{Type: EventContentDelta, Content: regular}
		content.WriteString(regular)
	}

	calls := make([]message.ToolCall, 0, len(order))
	for _, st := range order {
		stopTool(st)
		call := st.call
		call.Input = st.input.String()
		if strings.TrimSpace(call.Input) == "" {
			call.Input = "{}"
		}
		call.Finished = true
		calls = append(calls, call)
	}
	finish, details := bedrockStopReason(stopReason)
	calls = dropIncompleteToolCalls(calls)
	if finish == message.FinishReasonMaxTokens {
		calls = dropTruncatedToolCalls(calls)
	}
	if len(calls) > 0 {
		finish, details = message.FinishReasonToolUse, ""
	}

	eventChan <- ProviderEvent{Type: EventContentStop}
	eventChan <- ProviderEvent{
		Type: EventComplete,
		Response: &ProviderResponse{
			Content:      content.String(),
			ToolCalls:    calls,
			Usage:        bedrockUsage(usage),
			FinishReason: finish,
			StopDetails:  details,
		},
	}
	return emitted, true, nil
}
