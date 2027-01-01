package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/message"
	"github.com/google/uuid"
	"google.golang.org/genai"
)

type geminiOptions struct {
	// disableCache is wired to the global LLMCache config but has no real effect
	// on implicit server-side caching: Gemini 2.5+ caches automatically and there
	// is no public API to opt out. Explicit Context Caching (a separate paid feature)
	// is not currently used in Pando. This field is kept for future compatibility.
	disableCache bool
	// reasoningEffort is Pando's effort value (minimal..max), already validated
	// against the model by the agent layer. Empty means the per-model default.
	reasoningEffort string
	// vertexProject / vertexLocation select the Vertex AI project and region
	// (provider account settings); empty falls back to the environment.
	vertexProject  string
	vertexLocation string
	// baseURL overrides the API endpoint (proxy, Private Service Connect).
	baseURL string
	// headers are sent on every request.
	headers map[string]string
}

type GeminiOption func(*geminiOptions)

// WithGeminiReasoningEffort sets the effort that buildThinkingConfig maps to a
// Gemini 3 thinking level or a Gemini 2.5 thinking budget.
func WithGeminiReasoningEffort(effort string) GeminiOption {
	return func(options *geminiOptions) {
		options.reasoningEffort = strings.ToLower(strings.TrimSpace(effort))
	}
}

// WithVertexProject sets the Vertex AI project, overriding the environment.
func WithVertexProject(project string) GeminiOption {
	return func(options *geminiOptions) {
		options.vertexProject = strings.TrimSpace(project)
	}
}

// WithVertexLocation sets the Vertex AI location ("global", "us-central1"...),
// overriding the environment.
func WithVertexLocation(location string) GeminiOption {
	return func(options *geminiOptions) {
		options.vertexLocation = strings.TrimSpace(location)
	}
}

// WithGeminiBaseURL overrides the Gemini / Vertex AI endpoint.
func WithGeminiBaseURL(baseURL string) GeminiOption {
	return func(options *geminiOptions) {
		options.baseURL = strings.TrimSpace(baseURL)
	}
}

// WithGeminiHeaders adds HTTP headers to every Gemini / Vertex AI request.
func WithGeminiHeaders(headers map[string]string) GeminiOption {
	return func(options *geminiOptions) {
		if len(headers) == 0 {
			return
		}
		if options.headers == nil {
			options.headers = map[string]string{}
		}
		for k, v := range headers {
			options.headers[k] = v
		}
	}
}

type geminiClient struct {
	providerOptions providerClientOptions
	options         geminiOptions
	client          *genai.Client
}

type GeminiClient ProviderClient

// defaultGeminiAPIVersion keeps API-key clients on v1beta. genai v1.78.0 moved
// the SDK default to v1, which does not serve the "*-latest" model aliases.
const defaultGeminiAPIVersion = "v1beta"

// geminiAPIVersion returns the Gemini API version for API-key clients. The
// GOOGLE_GENAI_API_VERSION environment variable overrides the default; when it
// is set the SDK reads it itself, so an empty string is returned.
func geminiAPIVersion() string {
	if strings.TrimSpace(os.Getenv("GOOGLE_GENAI_API_VERSION")) != "" {
		return ""
	}
	return defaultGeminiAPIVersion
}

func newGeminiClient(opts providerClientOptions) GeminiClient {
	geminiOpts := geminiOptions{}
	for _, o := range opts.geminiOptions {
		o(&geminiOpts)
	}

	genaiConfig := &genai.ClientConfig{APIKey: opts.apiKey, Backend: genai.BackendGeminiAPI}
	if v := geminiAPIVersion(); v != "" {
		genaiConfig.HTTPOptions = genai.HTTPOptions{APIVersion: v}
	}
	genaiConfig.HTTPOptions.BaseURL = geminiOpts.baseURL
	genaiConfig.HTTPOptions.Headers = geminiHTTPHeaders(geminiOpts.headers)
	if cfg := config.Get(); cfg != nil && cfg.Debug {
		// Inject the debug HTTP transport so every API call is logged to disk.
		genaiConfig.HTTPClient = &http.Client{Transport: newDebugRoundTripper(nil)}
	}

	client, err := genai.NewClient(context.Background(), genaiConfig)
	if err != nil {
		logging.Error("Failed to create Gemini client", "error", err)
		return nil
	}

	if cfg := config.Get(); cfg != nil && cfg.Debug {
		logging.Debug("Creating Gemini client", "model", opts.model.APIModel)
	}
	decorateGenaiClient(client, opts)
	return &geminiClient{
		providerOptions: opts,
		options:         geminiOpts,
		client:          client,
	}
}

func (g *geminiClient) convertMessages(messages []message.Message) []*genai.Content {
	var history []*genai.Content
	serverIDs := serverToolCallIDs(messages)
	var callNames map[string]string // built lazily on the first tool result
	for _, msg := range messages {
		switch msg.Role {
		case message.User:
			var parts []*genai.Part
			parts = append(parts, &genai.Part{Text: msg.Content().String()})
			for _, binaryContent := range msg.BinaryContent() {
				parts = append(parts, &genai.Part{InlineData: &genai.Blob{
					MIMEType: binaryContent.MIMEType,
					Data:     binaryContent.Data,
				}})
			}
			history = append(history, &genai.Content{
				Parts: parts,
				Role:  "user",
			})
		case message.Assistant:
			var assistantParts []*genai.Part

			if msg.Content().String() != "" {
				assistantParts = append(assistantParts, &genai.Part{Text: msg.Content().String()})
			}

			if clientCalls := ClientToolCalls(msg.ToolCalls()); len(clientCalls) > 0 {
				for _, call := range clientCalls {
					args, _ := parseJsonToMap(call.Input)
					assistantParts = append(assistantParts, &genai.Part{
						FunctionCall: &genai.FunctionCall{
							Name: call.Name,
							Args: args,
							ID:   call.ID,
						},
						ThoughtSignature: call.ThoughtSignature,
					})
				}
			}

			if len(assistantParts) > 0 {
				history = append(history, &genai.Content{
					Role:  "model",
					Parts: assistantParts,
				})
			}

		case message.Tool:
			// All function responses of one turn go in a single user Content,
			// each carrying the id of the call it answers: Gemini matches
			// parallel calls to responses by id (falling back to order), and
			// one Content per response breaks that pairing.
			var responseParts, imageParts []*genai.Part
			for _, result := range msg.ToolResults() {
				if serverIDs[result.ToolCallID] {
					continue
				}
				response := map[string]interface{}{"result": result.Content}
				parsed, err := parseJsonToMap(result.Content)
				if err == nil {
					response = parsed
				}

				name := result.Name
				if callNames == nil {
					callNames = geminiToolCallNames(messages)
				}
				if n, ok := callNames[result.ToolCallID]; ok && n != "" {
					name = n
				}

				responseParts = append(responseParts, &genai.Part{
					FunctionResponse: &genai.FunctionResponse{
						ID:       result.ToolCallID,
						Name:     name,
						Response: response,
					},
				})

				// FunctionResponse cannot carry images; inject them as a separate
				// user content so vision models can see tool-result images.
				if g.providerOptions.model.SupportsAttachments && len(result.Images) > 0 {
					imageParts = append(imageParts, &genai.Part{Text: fmt.Sprintf("Image(s) returned by tool call %s (%s):", result.ToolCallID, name)})
					for _, img := range result.Images {
						imageParts = append(imageParts, &genai.Part{InlineData: &genai.Blob{
							MIMEType: img.MIMEType,
							Data:     img.Data,
						}})
					}
				}
			}
			if len(responseParts) > 0 {
				history = append(history, &genai.Content{Parts: responseParts, Role: "user"})
			}
			if len(imageParts) > 0 {
				history = append(history, &genai.Content{Parts: imageParts, Role: "user"})
			}
		}
	}

	return history
}

// geminiToolCallNames maps every assistant tool-call id to its function name.
func geminiToolCallNames(messages []message.Message) map[string]string {
	names := map[string]string{}
	for _, m := range messages {
		if m.Role != message.Assistant {
			continue
		}
		for _, call := range m.ToolCalls() {
			names[call.ID] = call.Name
		}
	}
	return names
}

func (g *geminiClient) convertTools(tools []tools.BaseTool) []*genai.Tool {
	geminiTool := &genai.Tool{}
	geminiTool.FunctionDeclarations = make([]*genai.FunctionDeclaration, 0, len(tools))

	for _, tool := range tools {
		info := tool.Info()
		// parametersJsonSchema takes the tool's JSON Schema as is (anyOf,
		// nullable types, numeric enums, $defs/$ref...), where the OpenAPI
		// Schema conversion was lossy. Only keywords Gemini rejects are dropped.
		declaration := &genai.FunctionDeclaration{
			Name:                 info.Name,
			Description:          info.Description,
			ParametersJsonSchema: geminiParametersJSONSchema(info.Parameters, info.Required),
		}

		geminiTool.FunctionDeclarations = append(geminiTool.FunctionDeclarations, declaration)
	}

	return []*genai.Tool{geminiTool}
}

// geminiSchemaKeywords are the JSON Schema keywords forwarded in
// parametersJsonSchema. Anything else (such as "$schema" or vendor
// extensions found in MCP tool schemas) is dropped so the request is not
// rejected for an unknown field.
var geminiSchemaKeywords = map[string]bool{
	"$id": true, "$defs": true, "$ref": true, "$anchor": true,
	"type": true, "format": true, "title": true, "description": true,
	"enum": true, "default": true, "nullable": true,
	"items": true, "prefixItems": true, "minItems": true, "maxItems": true,
	"minimum": true, "maximum": true,
	"minLength": true, "maxLength": true, "pattern": true,
	"anyOf": true, "oneOf": true, "allOf": true,
	"properties": true, "additionalProperties": true, "required": true,
	"minProperties": true, "maxProperties": true, "propertyOrdering": true,
}

// geminiParametersJSONSchema builds the object schema of a tool's parameters.
func geminiParametersJSONSchema(properties map[string]interface{}, required []string) map[string]interface{} {
	props := make(map[string]interface{}, len(properties))
	for name, p := range properties {
		props[name] = cleanGeminiJSONSchema(p)
	}
	schema := map[string]interface{}{
		"type":       "object",
		"properties": props,
	}
	if req := filterRequired(required, props); len(req) > 0 {
		schema["required"] = req
	}
	return schema
}

// cleanGeminiJSONSchema copies a JSON Schema node keeping only the keywords
// Gemini accepts, recursing into sub-schemas. Property names under
// "properties" and "$defs" are kept verbatim.
func cleanGeminiJSONSchema(node interface{}) interface{} {
	switch typed := node.(type) {
	case map[string]interface{}:
		out := make(map[string]interface{}, len(typed))
		for key, value := range typed {
			if !geminiSchemaKeywords[key] {
				continue
			}
			switch key {
			case "properties", "$defs":
				if m, ok := value.(map[string]interface{}); ok {
					sub := make(map[string]interface{}, len(m))
					for name, s := range m {
						sub[name] = cleanGeminiJSONSchema(s)
					}
					out[key] = sub
				}
			case "items", "additionalProperties", "anyOf", "oneOf", "allOf", "prefixItems":
				out[key] = cleanGeminiJSONSchema(value)
			default:
				out[key] = value
			}
		}
		// An array without item schema is rejected; default to strings as the
		// OpenAPI conversion did.
		if isGeminiArrayType(out["type"]) {
			if items, ok := out["items"].(map[string]interface{}); !ok || len(items) == 0 {
				if _, isBool := out["items"].(bool); !isBool {
					out["items"] = map[string]interface{}{"type": "string"}
				}
			}
		}
		if req, ok := out["required"]; ok {
			props, _ := out["properties"].(map[string]interface{})
			if filtered := filterRequired(readStringSlice(req), props); len(filtered) > 0 {
				out["required"] = filtered
			} else {
				delete(out, "required")
			}
		}
		return out
	case []interface{}:
		arr := make([]interface{}, 0, len(typed))
		for _, item := range typed {
			arr = append(arr, cleanGeminiJSONSchema(item))
		}
		return arr
	default:
		return node
	}
}

func isGeminiArrayType(t interface{}) bool {
	switch v := t.(type) {
	case string:
		return v == "array"
	case []interface{}:
		for _, s := range v {
			if s == "array" {
				return true
			}
		}
	}
	return false
}

// filterRequired keeps the required names that exist in props.
func filterRequired(required []string, props map[string]interface{}) []string {
	if len(required) == 0 || len(props) == 0 {
		return nil
	}
	out := make([]string, 0, len(required))
	for _, name := range required {
		if _, ok := props[name]; ok {
			out = append(out, name)
		}
	}
	return out
}

// geminiFinishReason maps a candidate finish reason onto Pando's, with an
// explanation for stops the user must see (blocked or malformed output).
func geminiFinishReason(reason genai.FinishReason, finishMessage string) (message.FinishReason, string) {
	detail := func(what string) string {
		d := fmt.Sprintf("Gemini stopped: %s (%s)", what, reason)
		if finishMessage != "" {
			d += ": " + finishMessage
		}
		return d
	}
	switch reason {
	case "", genai.FinishReasonUnspecified, genai.FinishReasonStop:
		return message.FinishReasonEndTurn, ""
	case genai.FinishReasonMaxTokens:
		return message.FinishReasonMaxTokens, ""
	case genai.FinishReasonSafety, genai.FinishReasonRecitation,
		genai.FinishReasonProhibitedContent, genai.FinishReasonBlocklist,
		genai.FinishReasonSPII, genai.FinishReasonLanguage,
		genai.FinishReasonImageSafety, genai.FinishReasonImageProhibitedContent,
		genai.FinishReasonImageRecitation, genai.FinishReasonModelArmor,
		genai.FinishReasonPupLimitedDisabled:
		return message.FinishReasonRefusal, detail("the response was blocked")
	case genai.FinishReasonMalformedFunctionCall, genai.FinishReasonUnexpectedToolCall,
		genai.FinishReasonTooManyToolCalls, genai.FinishReasonMissingThoughtSignature,
		genai.FinishReasonMalformedResponse:
		return message.FinishReasonError, detail("the model produced an invalid tool call or response")
	default:
		return message.FinishReasonUnknown, ""
	}
}

// geminiResponseFinish reads the finish reason of a (final) response. A
// prompt blocked before generation has no candidates, only promptFeedback.
func geminiResponseFinish(resp *genai.GenerateContentResponse) (message.FinishReason, string) {
	if resp == nil {
		return message.FinishReasonEndTurn, ""
	}
	if len(resp.Candidates) == 0 {
		if pf := resp.PromptFeedback; pf != nil && pf.BlockReason != "" {
			d := fmt.Sprintf("Gemini blocked the prompt (%s)", pf.BlockReason)
			if pf.BlockReasonMessage != "" {
				d += ": " + pf.BlockReasonMessage
			}
			return message.FinishReasonRefusal, d
		}
		return message.FinishReasonEndTurn, ""
	}
	c := resp.Candidates[0]
	return geminiFinishReason(c.FinishReason, c.FinishMessage)
}

// geminiMalformedRetries is how many times a MALFORMED_FUNCTION_CALL answer
// is regenerated before the stop is surfaced: the failure is usually
// transient and a second sample succeeds.
const geminiMalformedRetries = 1

func isGeminiMalformedCall(resp *genai.GenerateContentResponse) bool {
	return resp != nil && len(resp.Candidates) > 0 &&
		resp.Candidates[0].FinishReason == genai.FinishReasonMalformedFunctionCall
}

func (g *geminiClient) buildThinkingConfig() *genai.ThinkingConfig {
	cfg := geminiThinkingConfig(g.providerOptions.model.APIModel, g.options.reasoningEffort)
	clampGeminiThinkingBudget(cfg, g.providerOptions.model.APIModel, g.providerOptions.maxTokens)
	return cfg
}

// clampGeminiThinkingBudget keeps a fixed thinking budget under half of
// maxOutputTokens: thought tokens count against that limit, so a budget at or
// above it can consume the whole output and leave an empty, MAX_TOKENS answer.
func clampGeminiThinkingBudget(cfg *genai.ThinkingConfig, apiModel string, maxTokens int64) {
	if cfg == nil || cfg.ThinkingBudget == nil || maxTokens <= 0 {
		return
	}
	budget := int64(*cfg.ThinkingBudget)
	if budget <= 0 || budget < maxTokens/2 {
		return
	}
	minBudget, _, _ := geminiThinkingBudgetRange(apiModel)
	clamped := maxTokens / 2
	if clamped < int64(minBudget) {
		clamped = int64(minBudget)
	}
	cfg.ThinkingBudget = int32Ptr(int32(clamped))
}

// geminiEffortRank orders Pando effort values, weakest first.
var geminiEffortRank = map[string]int{
	"none": 0, "minimal": 1, "low": 2, "medium": 3, "high": 4, "xhigh": 5, "max": 6,
}

// geminiThinkingConfig maps a Pando effort onto the model's thinking control.
//
//   - Gemini 3+: thinking_level, the only control Google documents for these
//     models (a thinking budget "may result in unexpected performance"). The
//     effort is clamped to the levels the model accepts: the strongest level
//     not above it, else the weakest. Empty effort means "high", the previous
//     fixed value and the API default for Gemini 3 Pro / Flash.
//   - Gemini 2.5 Pro / Flash: a thinking budget. No effort means dynamic
//     thinking (-1, the API default: the model sizes it per request). Explicit
//     efforts map to fixed budgets: minimal 1024, low 4096, medium 8192 (the
//     ceiling of the dynamic default), high and above the model maximum
//     (Pro 32768, Flash 24576); "none" turns thinking off where the model
//     allows it (Flash) and uses the minimum otherwise (Pro 128).
//   - Others: no thinking config.
func geminiThinkingConfig(apiModel, effort string) *genai.ThinkingConfig {
	model := strings.ToLower(strings.TrimPrefix(apiModel, "models/"))
	if levels := models.GeminiThinkingLevels(model); len(levels) > 0 {
		level := clampGeminiLevel(levels, effort)
		return &genai.ThinkingConfig{
			IncludeThoughts: true,
			ThinkingLevel:   genai.ThinkingLevel(strings.ToUpper(level)),
		}
	}
	if models.GeminiUsesThinkingBudget(model) {
		minBudget, maxBudget, canDisable := geminiThinkingBudgetRange(model)
		budget := int32(geminiDynamicThinkingBudget)
		switch rank, ok := geminiEffortRank[effort]; {
		case !ok:
		case rank == geminiEffortRank["none"]:
			if canDisable {
				return &genai.ThinkingConfig{ThinkingBudget: int32Ptr(0)}
			}
			budget = minBudget
		case rank == geminiEffortRank["minimal"]:
			budget = 1024
		case rank == geminiEffortRank["low"]:
			budget = 4096
		case rank == geminiEffortRank["medium"]:
			budget = 8192
		default:
			budget = maxBudget
		}
		if budget > 0 {
			budget = max(minBudget, min(budget, maxBudget))
		}
		return &genai.ThinkingConfig{
			IncludeThoughts: true,
			ThinkingBudget:  int32Ptr(budget),
		}
	}
	return nil
}

// geminiDynamicThinkingBudget lets a Gemini 2.5 model pick its own budget.
const geminiDynamicThinkingBudget = -1

// geminiThinkingBudgetRange is the accepted thinking budget of a Gemini 2.5
// model (Vertex AI / Gemini API thinking docs): Pro 128..32768 and cannot
// turn thinking off; Flash and Flash-Lite up to 24576 and can (budget 0).
func geminiThinkingBudgetRange(apiModel string) (minBudget, maxBudget int32, canDisable bool) {
	model := strings.ToLower(strings.TrimPrefix(apiModel, "models/"))
	switch {
	case strings.Contains(model, "flash-lite"):
		return 512, 24576, true
	case strings.Contains(model, "flash"):
		return 1, 24576, true
	default:
		return 128, 32768, false
	}
}

func clampGeminiLevel(levels []string, effort string) string {
	want, ok := geminiEffortRank[effort]
	if !ok {
		want = geminiEffortRank["high"]
	}
	best := ""
	for _, l := range levels {
		if geminiEffortRank[l] <= want {
			best = l
		}
	}
	if best == "" {
		best = levels[0]
	}
	return best
}

// systemInstruction is nil without a system prompt (clean mode): the API rejects
// empty text parts.
func (g *geminiClient) systemInstruction() *genai.Content {
	if g.providerOptions.systemMessage == "" {
		return nil
	}
	return &genai.Content{Parts: []*genai.Part{{Text: g.providerOptions.systemMessage}}}
}

// generateConfig builds the request config shared by send and stream.
func (g *geminiClient) generateConfig(ctx context.Context, tools []tools.BaseTool) *genai.GenerateContentConfig {
	cfg := &genai.GenerateContentConfig{
		MaxOutputTokens:   int32(g.providerOptions.maxTokens),
		SystemInstruction: g.systemInstruction(),
		ThinkingConfig:    g.buildThinkingConfig(),
	}
	if len(tools) > 0 {
		cfg.Tools = g.convertTools(tools)
	}
	applyGeminiResponseSchema(ctx, cfg)
	return cfg
}

// waitRetry sleeps for the backoff, logging the retry. It returns false when
// the context ends first.
func (g *geminiClient) waitRetry(ctx context.Context, attempts int, after int64, reason string) bool {
	logging.WarnPersist(fmt.Sprintf("Gemini: retrying after %s... attempt %d of %d", reason, attempts, g.providerOptions.retryLimit()), logging.PersistTimeArg, time.Millisecond*time.Duration(after+100))
	select {
	case <-ctx.Done():
		return false
	case <-time.After(time.Duration(after) * time.Millisecond):
		return true
	}
}

func (g *geminiClient) send(ctx context.Context, messages []message.Message, tools []tools.BaseTool) (*ProviderResponse, error) {
	contents := g.convertMessages(messages)
	if len(contents) == 0 {
		return nil, errors.New("no messages to send to Gemini")
	}

	cfg := config.Get()
	if cfg != nil && cfg.Debug {
		jsonData, _ := json.Marshal(contents)
		logging.Debug("Prepared messages", "messages", string(jsonData))
	}
	genCfg := g.generateConfig(ctx, tools)

	attempts := 0
	malformed := 0
	for {
		attempts++
		resp, err := g.client.Models.GenerateContent(ctx, g.providerOptions.model.APIModel, contents, genCfg)
		if err != nil {
			retry, after, retryErr := g.shouldRetry(attempts, err)
			if !retry {
				return nil, retryErr
			}
			if !g.waitRetry(ctx, attempts, after, "a transient error") {
				return nil, ctx.Err()
			}
			continue
		}

		if isGeminiMalformedCall(resp) && malformed < geminiMalformedRetries {
			malformed++
			logging.Warn("Gemini returned MALFORMED_FUNCTION_CALL; regenerating", "model", g.providerOptions.model.APIModel)
			continue
		}

		content := ""
		var toolCalls []message.ToolCall
		if len(resp.Candidates) > 0 && resp.Candidates[0].Content != nil {
			content = joinVisibleTextParts(resp.Candidates[0].Content.Parts)
			toolCalls = g.toolCalls(resp)
		}
		finishReason, details := geminiResponseFinish(resp)
		if len(toolCalls) > 0 {
			finishReason = message.FinishReasonToolUse
			details = ""
		}

		if cfg != nil && cfg.Debug {
			logging.Debug("Gemini send completed", "model", g.providerOptions.model.APIModel, "content_length", len(content))
		}
		return &ProviderResponse{
			Content:      content,
			ToolCalls:    toolCalls,
			Usage:        g.usage(resp),
			FinishReason: finishReason,
			StopDetails:  details,
		}, nil
	}
}

func (g *geminiClient) stream(ctx context.Context, messages []message.Message, tools []tools.BaseTool) <-chan ProviderEvent {
	eventChan := make(chan ProviderEvent)

	contents := g.convertMessages(messages)
	if len(contents) == 0 {
		go func() {
			defer close(eventChan)
			eventChan <- ProviderEvent{Type: EventError, Error: errors.New("no messages to send to Gemini")}
		}()
		return eventChan
	}

	cfg := config.Get()
	if cfg != nil && cfg.Debug {
		jsonData, _ := json.Marshal(contents)
		logging.Debug("Prepared messages", "messages", string(jsonData))
	}
	genCfg := g.generateConfig(ctx, tools)

	go func() {
		defer close(eventChan)
		eventChan <- ProviderEvent{Type: EventContentStart}

		attempts := 0
		malformed := 0
		for {
			attempts++
			if cfg != nil && cfg.Debug {
				logging.Debug("Gemini stream started", "model", g.providerOptions.model.APIModel, "attempt", attempts)
			}

			currentContent := ""
			toolCalls := []message.ToolCall{}
			seenCallIDs := map[string]bool{}
			var lastUsage *genai.GenerateContentResponseUsageMetadata
			var finishResp *genai.GenerateContentResponse
			var lastResp *genai.GenerateContentResponse
			// emitted is set once a text delta reached the caller: from then on
			// a retry would duplicate text, so errors end the stream instead.
			emitted := false
			var streamErr error

			for resp, err := range g.client.Models.GenerateContentStream(ctx, g.providerOptions.model.APIModel, contents, genCfg) {
				if err != nil {
					streamErr = err
					break
				}
				if resp == nil {
					continue
				}
				lastResp = resp
				if resp.UsageMetadata != nil {
					lastUsage = resp.UsageMetadata
				}
				if len(resp.Candidates) > 0 && resp.Candidates[0].FinishReason != "" {
					finishResp = resp
				}
				if len(resp.Candidates) == 0 || resp.Candidates[0].Content == nil {
					continue
				}
				for _, delta := range visibleTextParts(resp.Candidates[0].Content.Parts) {
					eventChan <- ProviderEvent{Type: EventContentDelta, Content: delta}
					currentContent += delta
					emitted = true
				}
				for _, call := range geminiPartToolCalls(resp.Candidates[0].Content.Parts) {
					// Dedupe only by a server-assigned id: identical parallel
					// calls (same name and input) are legitimate and distinct.
					if serverID := call.serverID; serverID != "" {
						if seenCallIDs[serverID] {
							continue
						}
						seenCallIDs[serverID] = true
					}
					toolCalls = append(toolCalls, call.ToolCall)
				}
			}

			if streamErr != nil {
				if emitted || len(toolCalls) > 0 {
					eventChan <- ProviderEvent{Type: EventError, Error: streamErr}
					return
				}
				retry, after, retryErr := g.shouldRetry(attempts, streamErr)
				if !retry {
					eventChan <- ProviderEvent{Type: EventError, Error: retryErr}
					return
				}
				if !g.waitRetry(ctx, attempts, after, "a transient error") {
					eventChan <- ProviderEvent{Type: EventError, Error: ctx.Err()}
					return
				}
				continue
			}

			if !emitted && isGeminiMalformedCall(finishResp) && malformed < geminiMalformedRetries {
				malformed++
				logging.Warn("Gemini returned MALFORMED_FUNCTION_CALL; regenerating", "model", g.providerOptions.model.APIModel)
				continue
			}

			if lastResp == nil && finishResp == nil {
				eventChan <- ProviderEvent{Type: EventError, Error: errors.New("gemini stream ended without a response")}
				return
			}

			eventChan <- ProviderEvent{Type: EventContentStop}

			if finishResp == nil {
				finishResp = lastResp
			}
			finishReason, details := geminiResponseFinish(finishResp)
			if len(toolCalls) > 0 {
				finishReason = message.FinishReasonToolUse
				details = ""
			}
			if cfg != nil && cfg.Debug {
				logging.Debug("Gemini stream completed", "model", g.providerOptions.model.APIModel)
			}
			eventChan <- ProviderEvent{
				Type: EventComplete,
				Response: &ProviderResponse{
					Content:      currentContent,
					ToolCalls:    toolCalls,
					Usage:        geminiUsage(lastUsage),
					FinishReason: finishReason,
					StopDetails:  details,
				},
			}
			return
		}
	}()

	return eventChan
}

// geminiRetryableStatus lists the gRPC statuses Gemini returns for transient
// failures (rate limit / quota, overload, server error, timeout).
var geminiRetryableStatus = map[string]bool{
	"RESOURCE_EXHAUSTED": true,
	"UNAVAILABLE":        true,
	"INTERNAL":           true,
	"DEADLINE_EXCEEDED":  true,
}

// geminiMaxServerRetryDelay caps the RetryInfo delay honoured by a retry; a
// longer delay (such as a daily quota reset) is not worth waiting for.
const (
	geminiMaxServerRetryDelay = 60 * time.Second
	geminiGiveUpRetryDelay    = 5 * time.Minute
)

// geminiAPIError extracts the SDK's APIError (returned by value).
func geminiAPIError(err error) (genai.APIError, bool) {
	var apiErr genai.APIError
	if errors.As(err, &apiErr) {
		return apiErr, true
	}
	var apiErrPtr *genai.APIError
	if errors.As(err, &apiErrPtr) && apiErrPtr != nil {
		return *apiErrPtr, true
	}
	return genai.APIError{}, false
}

// isGeminiRetryable reports whether err is transient: HTTP 429/500/502/503/504
// or the matching gRPC status, falling back to message text for errors that
// do not come from the API (transport failures).
func isGeminiRetryable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) {
		return false
	}
	if apiErr, ok := geminiAPIError(err); ok {
		switch apiErr.Code {
		case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway,
			http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
		return geminiRetryableStatus[strings.ToUpper(apiErr.Status)]
	}
	return contains(err.Error(), "rate limit", "quota exceeded", "too many requests",
		"resource has been exhausted", "resource_exhausted", "unavailable", "overloaded",
		"connection reset", "unexpected eof")
}

// geminiServerRetryDelay reads google.rpc.RetryInfo.retryDelay ("37s") from
// the error details; zero when absent.
func geminiServerRetryDelay(err error) time.Duration {
	apiErr, ok := geminiAPIError(err)
	if !ok {
		return 0
	}
	for _, d := range apiErr.Details {
		t, _ := d["@type"].(string)
		if !strings.HasSuffix(t, "google.rpc.RetryInfo") {
			continue
		}
		switch v := d["retryDelay"].(type) {
		case string:
			if dur, err := time.ParseDuration(v); err == nil && dur > 0 {
				return dur
			}
		case map[string]any:
			// Protobuf JSON may also render Duration as {seconds, nanos}.
			secs, _ := v["seconds"].(float64)
			nanos, _ := v["nanos"].(float64)
			if dur := time.Duration(secs*float64(time.Second) + nanos); dur > 0 {
				return dur
			}
		}
	}
	return 0
}

func (g *geminiClient) shouldRetry(attempts int, err error) (bool, int64, error) {
	if !isGeminiRetryable(err) {
		return false, 0, err
	}
	if attempts > g.providerOptions.retryLimit() {
		return false, 0, fmt.Errorf("maximum retry attempts reached (%d): %w", g.providerOptions.retryLimit(), err)
	}

	if serverDelay := geminiServerRetryDelay(err); serverDelay > 0 {
		if serverDelay > geminiGiveUpRetryDelay {
			return false, 0, err
		}
		if serverDelay > geminiMaxServerRetryDelay {
			serverDelay = geminiMaxServerRetryDelay
		}
		return true, serverDelay.Milliseconds(), nil
	}

	// Exponential backoff with jitter.
	backoffMs := 2000 * (1 << (attempts - 1))
	jitterMs := int(float64(backoffMs) * 0.2)
	return true, int64(backoffMs + jitterMs), nil
}

// geminiToolCall is a parsed function call plus the id the server assigned
// (empty when Pando generated one).
type geminiToolCall struct {
	message.ToolCall
	serverID string
}

func geminiPartToolCalls(parts []*genai.Part) []geminiToolCall {
	var calls []geminiToolCall
	for _, part := range parts {
		if part == nil || part.FunctionCall == nil {
			continue
		}
		args, _ := json.Marshal(part.FunctionCall.Args)
		calls = append(calls, geminiToolCall{
			ToolCall: message.ToolCall{
				ID:               coalesceString(part.FunctionCall.ID, "call_"+uuid.New().String()),
				Name:             part.FunctionCall.Name,
				Input:            string(args),
				Type:             "function",
				Finished:         true,
				ThoughtSignature: cloneBytes(part.ThoughtSignature),
			},
			serverID: part.FunctionCall.ID,
		})
	}
	return calls
}

func (g *geminiClient) toolCalls(resp *genai.GenerateContentResponse) []message.ToolCall {
	if resp == nil || len(resp.Candidates) == 0 || resp.Candidates[0].Content == nil {
		return nil
	}
	var toolCalls []message.ToolCall
	for _, c := range geminiPartToolCalls(resp.Candidates[0].Content.Parts) {
		toolCalls = append(toolCalls, c.ToolCall)
	}
	return toolCalls
}

func (g *geminiClient) usage(resp *genai.GenerateContentResponse) TokenUsage {
	if resp == nil {
		return TokenUsage{}
	}
	return geminiUsage(resp.UsageMetadata)
}

// geminiUsage maps Gemini usage metadata onto Pando's split. Gemini's
// promptTokenCount already includes cachedContentTokenCount, so the cached
// part is moved out of InputTokens (it is billed at the cached rate and the
// context counter adds it back). candidatesTokenCount excludes thoughts, which
// are billed as output, so OutputTokens is their sum; ReasoningTokens repeats
// the thought count for display only (TrackUsage does not bill it).
func geminiUsage(u *genai.GenerateContentResponseUsageMetadata) TokenUsage {
	if u == nil {
		return TokenUsage{}
	}
	cached := int64(u.CachedContentTokenCount)
	input := int64(u.PromptTokenCount) - cached
	if input < 0 {
		input = 0
	}
	return TokenUsage{
		InputTokens:     input,
		OutputTokens:    int64(u.CandidatesTokenCount) + int64(u.ThoughtsTokenCount),
		CacheReadTokens: cached,
		ReasoningTokens: int64(u.ThoughtsTokenCount),
	}
}

// WithGeminiDisableCache sets the disableCache flag for Gemini providers.
// NOTE: Gemini uses implicit server-side caching with no public API to disable it.
// Explicit Context Caching (a separate feature) is not used by Pando.
// This option is kept for future compatibility when Gemini adds an opt-out mechanism.
func WithGeminiDisableCache() GeminiOption {
	return func(options *geminiOptions) {
		options.disableCache = true
	}
}

// Helper functions
func parseJsonToMap(jsonStr string) (map[string]interface{}, error) {
	normalized, err := tools.NormalizeJSONInput(jsonStr)
	if err != nil {
		return nil, err
	}
	var result map[string]interface{}
	if err := json.Unmarshal([]byte(normalized), &result); err != nil {
		return nil, err
	}
	return result, nil
}

func readStringSlice(value interface{}) []string {
	if value == nil {
		return nil
	}

	switch v := value.(type) {
	case []string:
		return v
	case []interface{}:
		result := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				result = append(result, s)
			}
		}
		return result
	default:
		return nil
	}
}

func contains(s string, substrs ...string) bool {
	for _, substr := range substrs {
		if strings.Contains(strings.ToLower(s), strings.ToLower(substr)) {
			return true
		}
	}
	return false
}

func visibleTextParts(parts []*genai.Part) []string {
	visible := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != nil && part.Text != "" && !part.Thought {
			visible = append(visible, part.Text)
		}
	}
	return visible
}

func joinVisibleTextParts(parts []*genai.Part) string {
	return strings.Join(visibleTextParts(parts), "")
}

func cloneBytes(src []byte) []byte {
	if len(src) == 0 {
		return nil
	}
	cloned := make([]byte, len(src))
	copy(cloned, src)
	return cloned
}

func coalesceString(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}

func int32Ptr(v int32) *int32 {
	return &v
}
