package llmproxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/message"
)

// Anthropic Messages API request/response types.

type anthropicMessagesRequest struct {
	Model       string                  `json:"model"`
	Messages    []anthropicInputMessage `json:"messages"`
	System      json.RawMessage         `json:"system,omitempty"` // string or array of text blocks
	MaxTokens   *int64                  `json:"max_tokens,omitempty"`
	Temperature *float64                `json:"temperature,omitempty"`
	Stream      bool                    `json:"stream,omitempty"`
	Tools       []anthropicToolDef      `json:"tools,omitempty"`
	// Fields honoured on the translated path (passthrough forwards them as is).
	StopSequences []string        `json:"stop_sequences,omitempty"`
	ToolChoice    json.RawMessage `json:"tool_choice,omitempty"`
	Thinking      json.RawMessage `json:"thinking,omitempty"`
	OutputConfig  json.RawMessage `json:"output_config,omitempty"`
}

type anthropicInputMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"` // string or array of content blocks
}

type anthropicToolDef struct {
	Name        string      `json:"name"`
	Description string      `json:"description,omitempty"`
	InputSchema interface{} `json:"input_schema,omitempty"`
}

// anthropicContentBlock is a flattened view of every content-block variant we
// accept on input and emit on output.
type anthropicContentBlock struct {
	Type string `json:"type"`
	// text
	Text string `json:"text,omitempty"`
	// tool_use
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`
	// tool_result
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
	// image / document
	Source *anthropicImageSource `json:"source,omitempty"`
	// thinking
	Thinking  string `json:"thinking,omitempty"`
	Signature string `json:"signature,omitempty"`
}

type anthropicImageSource struct {
	Type      string `json:"type"`       // "base64" | "url" | "text" (documents)
	MediaType string `json:"media_type"` // e.g. "image/png"
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
}

type anthropicUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
}

// usageFromProvider converts provider token usage into the Anthropic shape.
func usageFromProvider(u provider.TokenUsage) anthropicUsage {
	return anthropicUsage{
		InputTokens:              u.InputTokens,
		OutputTokens:             u.OutputTokens,
		CacheCreationInputTokens: u.CacheCreationTokens,
		CacheReadInputTokens:     u.CacheReadTokens,
	}
}

type anthropicMessagesResponse struct {
	ID           string                  `json:"id"`
	Type         string                  `json:"type"`
	Role         string                  `json:"role"`
	Model        string                  `json:"model"`
	Content      []anthropicContentBlock `json:"content"`
	StopReason   string                  `json:"stop_reason"`
	StopSequence *string                 `json:"stop_sequence"`
	Usage        anthropicUsage          `json:"usage"`
}

func writeAnthropicError(w http.ResponseWriter, status int, msg string) {
	writeAnthropicErrorType(w, status, "invalid_request_error", msg)
}

func writeAnthropicErrorType(w http.ResponseWriter, status int, errType, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type": "error",
		"error": map[string]string{
			"type":    errType,
			"message": msg,
		},
	})
}

// anthropicProviderError maps a provider error to the HTTP status and
// Anthropic error type clients such as Claude Code retry on: 429
// rate_limit_error, 529 overloaded_error, 400 for an over-long prompt, 401/403
// for credentials, 500 api_error otherwise.
func anthropicProviderError(err error) (int, string) {
	msg := strings.ToLower(err.Error())
	has := func(subs ...string) bool {
		for _, sub := range subs {
			if strings.Contains(msg, sub) {
				return true
			}
		}
		return false
	}
	switch {
	case has("429", "rate limit", "rate_limit", "too many requests", "quota"):
		return http.StatusTooManyRequests, "rate_limit_error"
	case has("529", "overloaded"):
		return 529, "overloaded_error"
	case has("context length", "context window", "context_length", "prompt is too long", "maximum context", "too many tokens", "input is too long"):
		return http.StatusBadRequest, "invalid_request_error"
	case has("401", "unauthorized", "invalid api key", "invalid x-api-key"):
		return http.StatusUnauthorized, "authentication_error"
	case has("403", "forbidden", "permission"):
		return http.StatusForbidden, "permission_error"
	case has("503", "502", "504", "unavailable", "timeout", "timed out"):
		return 529, "overloaded_error"
	}
	return http.StatusInternalServerError, "api_error"
}

// anthropicStopReason maps an internal finish reason to an Anthropic stop_reason.
func anthropicStopReason(reason message.FinishReason, hasToolCalls bool) string {
	switch reason {
	case message.FinishReasonToolUse:
		return "tool_use"
	case message.FinishReasonMaxTokens:
		return "max_tokens"
	case message.FinishReasonEndTurn:
		return "end_turn"
	case message.FinishReasonRefusal:
		return "refusal"
	}
	if hasToolCalls {
		return "tool_use"
	}
	return "end_turn"
}

// handleAnthropicMessages handles POST /v1/messages (Anthropic Messages API),
// routing the request through any configured Pando provider.
func (s *LLMProxyServer) handleAnthropicMessages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAnthropicError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, maxMessagesBody))
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, fmt.Sprintf("invalid request body: %s", err.Error()))
		return
	}
	var req anthropicMessagesRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeAnthropicError(w, http.StatusBadRequest, fmt.Sprintf("invalid request body: %s", err.Error()))
		return
	}
	if req.Model == "" {
		writeAnthropicError(w, http.StatusBadRequest, "model is required")
		return
	}

	resolved, ok := s.resolve(req.Model)
	if !ok {
		writeAnthropicError(w, http.StatusNotFound, fmt.Sprintf("model '%s' not found or no provider configured for it", req.Model))
		return
	}
	model := resolved.model
	account := resolved.account

	r, meter := startUsage(r, "messages", model, req.Stream)
	defer meter.finish()

	// Providers that speak the Messages API natively get the request as is.
	if !s.config.NoPassthrough {
		if up, ok := provider.NativeAnthropicUpstream(account, model); ok {
			s.forwardAnthropic(w, r, up, body, "/v1/messages")
			return
		}
	}

	maxTokens := model.DefaultMaxTokens
	if maxTokens <= 0 {
		maxTokens = 4096
	}
	if req.MaxTokens != nil {
		maxTokens = *req.MaxTokens
	}

	systemMsg := joinSystem(anthropicSystemString(req.System), anthropicInlineSystem(req.Messages))
	reqTools := anthropicToolsToBaseTools(applyToolChoice(req.Tools, req.ToolChoice))
	internalMsgs := anthropicMessagesToInternal(req.Messages)
	stops := cleanStopSequences(req.StopSequences)

	prov, err := provider.NewProviderFromAccount(account, model, maxTokens, systemMsg,
		reasoningEffortOptions(model, requestedEffort(model, req.Thinking, req.OutputConfig))...)
	if err != nil {
		meter.setStatus(http.StatusInternalServerError)
		writeAnthropicError(w, http.StatusInternalServerError, fmt.Sprintf("failed to create provider: %s", err.Error()))
		return
	}

	msgID := "msg_" + uuid.New().String()
	ctx := r.Context()

	if req.Stream {
		s.streamAnthropicMessages(ctx, w, prov, internalMsgs, reqTools, streamOptions{
			msgID:         msgID,
			modelID:       string(model.ID),
			inputEstimate: estimateTokens(body),
			thinking:      thinkingRequested(req.Thinking),
			stops:         stops,
		})
		return
	}

	resp, err := prov.SendMessages(ctx, internalMsgs, reqTools)
	if err != nil {
		status, errType := anthropicProviderError(err)
		meter.setStatus(status)
		writeAnthropicErrorType(w, status, errType, fmt.Sprintf("provider error: %s", err.Error()))
		return
	}
	meter.setProviderUsage(resp.Usage)

	text, toolCalls := resp.Content, resp.ToolCalls
	stopReason := anthropicStopReason(resp.FinishReason, len(toolCalls) > 0)
	var stopSequence *string
	if i, seq := firstStop(text, stops); i >= 0 {
		text, toolCalls = text[:i], nil
		stopReason, stopSequence = "stop_sequence", &seq
	}

	content := make([]anthropicContentBlock, 0, 1+len(toolCalls))
	if text != "" {
		content = append(content, anthropicContentBlock{Type: "text", Text: text})
	}
	for _, tc := range toolCalls {
		content = append(content, anthropicContentBlock{
			Type:  "tool_use",
			ID:    tc.ID,
			Name:  tc.Name,
			Input: toolInputJSON(tc.Input),
		})
	}

	writeJSON(w, http.StatusOK, anthropicMessagesResponse{
		ID:           msgID,
		Type:         "message",
		Role:         "assistant",
		Model:        string(model.ID),
		Content:      content,
		StopReason:   stopReason,
		StopSequence: stopSequence,
		Usage:        usageFromProvider(resp.Usage),
	})
}
