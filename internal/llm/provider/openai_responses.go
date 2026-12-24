package provider

// openai_responses.go serves official OpenAI models (gpt-5*, gpt-6*, o-series,
// codex) through the Responses API instead of Chat Completions. It adds what
// Chat Completions cannot carry: reasoning summaries, encrypted reasoning
// continuity across tool calls (stateless, store:false), text verbosity and a
// session-scoped prompt cache key.
//
// The request body is built by hand (option.WithRequestBody) because the
// vendored openai-go SDK predates several of these fields.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/notify"
	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
	"github.com/openai/openai-go/responses"
	"github.com/openai/openai-go/shared"
)

// openaiResponsesEligible decides whether a client may use the Responses API:
// an explicit WithOpenAIResponsesAPI wins; otherwise only official OpenAI
// models served from api.openai.com qualify.
func openaiResponsesEligible(opts providerClientOptions, oo openaiOptions) bool {
	if oo.parseThinkTags {
		return false
	}
	if oo.responsesAPI != nil {
		return *oo.responsesAPI
	}
	if opts.model.Provider != models.ProviderOpenAI {
		return false
	}
	if !isNativeOpenAIBaseURL(oo.baseURL) {
		return false
	}
	return models.OpenAIModelUsesResponsesAPI(opts.model.APIModel)
}

func isNativeOpenAIBaseURL(baseURL string) bool {
	if strings.TrimSpace(baseURL) == "" {
		return true
	}
	u, err := url.Parse(baseURL)
	return err == nil && strings.EqualFold(u.Hostname(), "api.openai.com")
}

// responsesUnsupported remembers, for the process lifetime, the (endpoint,
// model) pairs whose Responses request was rejected as unsupported.
var responsesUnsupported sync.Map

func (o *openaiClient) unsupportedKey() string {
	return o.options.baseURL + "|" + o.providerOptions.model.APIModel
}

func (o *openaiClient) useResponses() bool {
	if !o.responsesEligible {
		return false
	}
	_, off := responsesUnsupported.Load(o.unsupportedKey())
	return !off
}

func (o *openaiClient) send(ctx context.Context, msgs []message.Message, tools []tools.BaseTool) (*ProviderResponse, error) {
	if !o.useResponses() {
		return o.sendChat(ctx, msgs, tools)
	}
	var final *ProviderResponse
	for ev := range o.streamResponses(ctx, msgs, tools) {
		switch ev.Type {
		case EventComplete:
			final = ev.Response
		case EventError:
			return nil, ev.Error
		}
	}
	if final == nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, errors.New("openai: responses stream ended without a result")
	}
	return final, nil
}

func (o *openaiClient) stream(ctx context.Context, msgs []message.Message, tools []tools.BaseTool) <-chan ProviderEvent {
	if !o.useResponses() {
		return o.streamChat(ctx, msgs, tools)
	}
	return o.streamResponses(ctx, msgs, tools)
}

// ---- reasoning continuity store ----

// rsTurnState is what must be replayed, verbatim, in front of the function_call
// items of a turn so a stateless (store:false) request keeps its reasoning.
type rsTurnState struct {
	reasoning []json.RawMessage // reasoning items with encrypted_content
	msgID     string            // id of the assistant message item, if any
	fcIDs     map[string]string // call_id -> function_call item id
}

const rsStoreMaxSessions = 64

type rsStore struct {
	mu       sync.Mutex
	turns    map[string]map[string]*rsTurnState // key -> first call_id -> state
	byCallID map[string]map[string]*rsTurnState // key -> any call_id -> state
	order    []string
}

var openaiReasoningStore = &rsStore{
	turns:    map[string]map[string]*rsTurnState{},
	byCallID: map[string]map[string]*rsTurnState{},
}

func rsStoreKey(sessionID, model string) string { return sessionID + "|" + model }

func (s *rsStore) put(key string, firstCallID string, st *rsTurnState, callIDs []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.turns[key]; !ok {
		s.turns[key] = map[string]*rsTurnState{}
		s.byCallID[key] = map[string]*rsTurnState{}
		s.order = append(s.order, key)
		for len(s.order) > rsStoreMaxSessions {
			old := s.order[0]
			s.order = s.order[1:]
			delete(s.turns, old)
			delete(s.byCallID, old)
		}
	}
	s.turns[key][firstCallID] = st
	for _, id := range callIDs {
		s.byCallID[key][id] = st
	}
}

// lookup returns the stored state of the turn that produced callID, if any.
func (s *rsStore) lookup(key, callID string) *rsTurnState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byCallID[key][callID]
}

// ---- request building ----

// rsFeatures tracks optional request fields that may be dropped when the
// server rejects them.
type rsFeatures struct {
	summary, verbosity, include, cacheKey bool
}

func newRSFeatures() rsFeatures { return rsFeatures{true, true, true, true} }

// degrade turns off the optional field a 400 error complains about and
// reports whether anything changed (so the request is worth repeating).
func (f *rsFeatures) degrade(err error) bool {
	var apierr *openai.Error
	if !errors.As(err, &apierr) || apierr.StatusCode != http.StatusBadRequest {
		return false
	}
	body := strings.ToLower(apierr.RawJSON() + " " + apierr.Message)
	changed := false
	switch {
	case f.verbosity && strings.Contains(body, "verbosity"):
		f.verbosity, changed = false, true
	case f.summary && strings.Contains(body, "summary"):
		f.summary, changed = false, true
	case f.cacheKey && strings.Contains(body, "prompt_cache_key"):
		f.cacheKey, changed = false, true
	case f.include && (strings.Contains(body, "include") || strings.Contains(body, "encrypted")):
		f.include, changed = false, true
	}
	return changed
}

// responsesNamesEndpointUnavailable matches a 400 whose message clearly says
// the /responses endpoint or the Responses API is not available (as opposed to
// an unrelated bad request, which must not disable the API for the process).
var responsesNamesEndpointUnavailable = regexp.MustCompile(
	`(?i)((/responses|responses api|responses endpoint)[^"]{0,120}(not supported|unsupported|not available|unavailable|not found|does not exist|not implemented|use the chat)|(not supported|unsupported|not available|unavailable|not found|does not exist|not implemented)[^"]{0,120}(/responses|responses api|responses endpoint))`)

// isResponsesUnsupported reports whether err means the endpoint or model does
// not offer the Responses API at all. Only 404/405 and a 400 that names the
// /responses endpoint or the Responses API as unavailable qualify; any other
// error is not a reason to stop using the API (the caller returns it).
func isResponsesUnsupported(err error) bool {
	var apierr *openai.Error
	if !errors.As(err, &apierr) {
		return false
	}
	switch apierr.StatusCode {
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return true
	case http.StatusBadRequest:
		return responsesNamesEndpointUnavailable.MatchString(apierr.RawJSON() + " " + apierr.Message)
	}
	return false
}

// rsItemNotFoundRe matches the error returned when a replayed item id (a
// stale reasoning/function_call/message id) no longer exists server side.
var rsItemNotFoundRe = regexp.MustCompile(`(?i)item\s+(with\s+id\s+)?['"]?(rs|fc|msg)_[A-Za-z0-9]+['"]?\s+(was\s+)?not\s+found`)

// isResponsesItemNotFound reports whether err complains about a stale replayed
// item ("Item 'rs_...' not found").
func isResponsesItemNotFound(err error) bool {
	var apierr *openai.Error
	if !errors.As(err, &apierr) {
		return false
	}
	if apierr.StatusCode != http.StatusBadRequest && apierr.StatusCode != http.StatusNotFound {
		return false
	}
	return rsItemNotFoundRe.MatchString(apierr.RawJSON() + " " + apierr.Message)
}

// drop forgets the stored reasoning state of a session.
func (s *rsStore) drop(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.turns, key)
	delete(s.byCallID, key)
	for i, k := range s.order {
		if k == key {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
}

func (o *openaiClient) responsesVerbosity() string {
	if !models.OpenAIModelSupportsVerbosity(o.providerOptions.model.APIModel) {
		return ""
	}
	switch o.options.verbosity {
	case "off", "none":
		return ""
	case "low", "medium", "high":
		return o.options.verbosity
	}
	return "low"
}

func sessionIDOf(msgs []message.Message) string {
	for _, m := range msgs {
		if m.SessionID != "" {
			return m.SessionID
		}
	}
	return ""
}

func (o *openaiClient) buildResponsesBody(msgs []message.Message, tls []tools.BaseTool, f rsFeatures) ([]byte, error) {
	return o.buildResponsesBodyFormat(msgs, tls, f, nil)
}

// buildResponsesBodyFormat is buildResponsesBody plus an optional structured
// output format (text.format json_schema).
func (o *openaiClient) buildResponsesBodyFormat(msgs []message.Message, tls []tools.BaseTool, f rsFeatures, format *JSONSchemaFormat) ([]byte, error) {
	model := o.providerOptions.model
	sessionID := sessionIDOf(msgs)
	body := map[string]any{
		"model":             model.APIModel,
		"input":             o.convertMessagesToResponses(msgs, rsStoreKey(sessionID, model.APIModel)),
		"stream":            true,
		"store":             false,
		"max_output_tokens": o.providerOptions.maxTokens,
	}
	if sys := o.providerOptions.systemMessage; sys != "" {
		body["instructions"] = sys
	}
	if len(tls) > 0 {
		body["tools"] = o.convertToolsToResponses(tls)
		body["parallel_tool_calls"] = true
	}
	if ws := o.nativeWebSearchTool(); ws != nil {
		list, _ := body["tools"].([]map[string]any)
		body["tools"] = append(list, ws)
		if n := config.NativeServerToolsForAgent(config.AgentName(o.providerOptions.agent)); n.MaxUses > 0 {
			// max_tool_calls is shared by every built-in tool of the request.
			body["max_tool_calls"] = n.MaxUses
		}
	}
	if model.CanReason {
		reasoning := map[string]any{"effort": o.options.reasoningEffort}
		if f.summary {
			reasoning["summary"] = "auto"
		}
		body["reasoning"] = reasoning
		if f.include {
			body["include"] = []string{"reasoning.encrypted_content"}
		}
	}
	text := map[string]any{}
	if f.verbosity {
		if v := o.responsesVerbosity(); v != "" {
			text["verbosity"] = v
		}
	}
	if tf := responsesTextFormatBody(format); tf != nil {
		text["format"] = tf
	}
	if len(text) > 0 {
		body["text"] = text
	}
	if f.cacheKey && sessionID != "" {
		body["prompt_cache_key"] = sessionID
	}
	return json.Marshal(body)
}

// nativeWebSearchTool returns OpenAI's built-in Responses web_search tool
// when nativeServerTools.webSearch is on for the agent ("web_search", not the
// legacy "web_search_preview", which has no domain filters). Chat Completions
// has no equivalent for regular models, so it is only offered here. web_fetch
// has no OpenAI counterpart.
func (o *openaiClient) nativeWebSearchTool() map[string]any {
	return nativeOpenAIWebSearchTool(config.NativeServerToolsForAgent(config.AgentName(o.providerOptions.agent)))
}

// nativeWebSearchActive reports whether this client's next request carries
// the built-in web search: only through the Responses API, and only when the
// agent enabled it (see nativeWebSearchReporter).
func (o *openaiClient) nativeWebSearchActive() bool {
	return o.useResponses() && o.nativeWebSearchTool() != nil
}

func nativeOpenAIWebSearchTool(n config.NativeServerTools) map[string]any {
	if !n.WebSearch {
		return nil
	}
	tool := map[string]any{"type": "web_search"}
	filters := map[string]any{}
	if len(n.AllowedDomains) > 0 {
		filters["allowed_domains"] = n.AllowedDomains
	} else if len(n.BlockedDomains) > 0 {
		filters["blocked_domains"] = n.BlockedDomains
	}
	if len(filters) > 0 {
		tool["filters"] = filters
	}
	return tool
}

func (o *openaiClient) convertToolsToResponses(tls []tools.BaseTool) []map[string]any {
	out := make([]map[string]any, len(tls))
	for i, tool := range tls {
		info := tool.Info()
		required := info.Required
		if required == nil {
			required = []string{}
		}
		out[i] = map[string]any{
			"type":        "function",
			"name":        info.Name,
			"description": info.Description,
			"strict":      false,
			"parameters": map[string]any{
				"type":       "object",
				"properties": info.Parameters,
				"required":   required,
			},
		}
	}
	return out
}

func (o *openaiClient) convertMessagesToResponses(msgs []message.Message, storeKey string) []any {
	input := []any{}
	replayable := replayableToolCallIDs(msgs)
	attach := o.providerOptions.model.SupportsAttachments

	for _, msg := range msgs {
		switch msg.Role {
		case message.User:
			content := []any{map[string]any{"type": "input_text", "text": msg.Content().String()}}
			for _, bin := range msg.BinaryContent() {
				content = append(content, map[string]any{
					"type": "input_image", "image_url": bin.String(models.ProviderOpenAI), "detail": "auto",
				})
			}
			input = append(input, map[string]any{"type": "message", "role": "user", "content": content})

		case message.Assistant:
			var calls []message.ToolCall
			for _, tc := range msg.ToolCalls() {
				if isReplayableToolCall(tc) {
					calls = append(calls, tc)
				}
			}
			var state *rsTurnState
			if len(calls) > 0 {
				state = openaiReasoningStore.lookup(storeKey, calls[0].ID)
			}
			if state != nil {
				for _, r := range state.reasoning {
					input = append(input, r)
				}
			}
			if text := msg.Content().String(); text != "" {
				item := map[string]any{
					"type": "message", "role": "assistant", "status": "completed",
					"content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}},
				}
				if state != nil && state.msgID != "" {
					item["id"] = state.msgID
				}
				input = append(input, item)
			}
			for _, tc := range calls {
				item := map[string]any{
					"type":      "function_call",
					"call_id":   tc.ID,
					"name":      tc.Name,
					"arguments": sanitizeToolCallArguments(tc.Name, tc.Input),
				}
				if state != nil {
					if id := state.fcIDs[tc.ID]; id != "" {
						item["id"] = id
					}
				}
				input = append(input, item)
			}

		case message.Tool:
			for _, result := range msg.ToolResults() {
				if !replayable[result.ToolCallID] {
					continue
				}
				input = append(input, map[string]any{
					"type": "function_call_output", "call_id": result.ToolCallID, "output": result.Content,
				})
				// function_call_output cannot carry images; send them as a user message.
				if attach && len(result.Images) > 0 {
					content := []any{map[string]any{"type": "input_text", "text": "Image(s) returned by the previous tool call:"}}
					for _, img := range result.Images {
						content = append(content, map[string]any{
							"type": "input_image", "image_url": img.String(models.ProviderOpenAI), "detail": "auto",
						})
					}
					input = append(input, map[string]any{"type": "message", "role": "user", "content": content})
				}
			}
		}
	}
	return input
}

// ---- streaming ----

type rsEvent struct {
	Type     string          `json:"type"`
	Delta    json.RawMessage `json:"delta"`
	Item     json.RawMessage `json:"item"`
	Response json.RawMessage `json:"response"`
	Message  string          `json:"message"`
	Code     string          `json:"code"`
	Error    *struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	} `json:"error"`
}

func (e rsEvent) deltaText() string {
	var s string
	if len(e.Delta) > 0 && json.Unmarshal(e.Delta, &s) == nil {
		return s
	}
	return ""
}

type rsItem struct {
	Type             string          `json:"type"`
	ID               string          `json:"id"`
	CallID           string          `json:"call_id"`
	Name             string          `json:"name"`
	Arguments        string          `json:"arguments"`
	EncryptedContent string          `json:"encrypted_content"`
	Summary          json.RawMessage `json:"summary"`
	Status           string          `json:"status"`
	Action           json.RawMessage `json:"action"`
}

type rsResponse struct {
	Status            string            `json:"status"`
	Output            []json.RawMessage `json:"output"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Error *struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	} `json:"error"`
	Usage *struct {
		InputTokens        int64 `json:"input_tokens"`
		OutputTokens       int64 `json:"output_tokens"`
		InputTokensDetails struct {
			CachedTokens int64 `json:"cached_tokens"`
		} `json:"input_tokens_details"`
		OutputTokensDetails struct {
			ReasoningTokens int64 `json:"reasoning_tokens"`
		} `json:"output_tokens_details"`
	} `json:"usage"`
}

// responsesFinishReason maps a Responses status / incomplete reason to the
// finish reasons the agent loop understands.
func responsesStatusFinishReason(status, incompleteReason string) message.FinishReason {
	switch status {
	case "completed":
		return message.FinishReasonEndTurn
	case "incomplete":
		if incompleteReason == "max_output_tokens" || incompleteReason == "" {
			return message.FinishReasonMaxTokens
		}
		if incompleteReason == "content_filter" {
			return message.FinishReasonRefusal
		}
		return message.FinishReasonUnknown
	default:
		return message.FinishReasonUnknown
	}
}

type rsRun struct {
	content   string
	emitted   bool
	completed bool
	items     []json.RawMessage // output_item.done items, in order
	resp      rsResponse
	seenSumm  int
}

// emit sends an event unless the context is cancelled first.
func emitEvent(ctx context.Context, ch chan<- ProviderEvent, ev ProviderEvent) bool {
	select {
	case ch <- ev:
		return true
	case <-ctx.Done():
		return false
	}
}

func (o *openaiClient) runResponsesStream(ctx context.Context, body []byte, ch chan<- ProviderEvent) (*rsRun, error) {
	run := &rsRun{}
	stream := o.client.Responses.NewStreaming(ctx,
		responses.ResponseNewParams{Model: shared.ResponsesModel(o.providerOptions.model.APIModel)},
		option.WithRequestBody("application/json", body))
	defer stream.Close()

	for stream.Next() {
		raw := stream.Current().RawJSON()
		var ev rsEvent
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			continue
		}
		switch ev.Type {
		case "response.output_text.delta", "response.refusal.delta":
			if d := ev.deltaText(); d != "" {
				run.emitted = true
				run.content += d
				if !emitEvent(ctx, ch, ProviderEvent{Type: EventContentDelta, Content: d}) {
					return run, ctx.Err()
				}
			}
		case "response.reasoning_summary_part.added":
			if run.seenSumm > 0 {
				run.emitted = true
				if !emitEvent(ctx, ch, ProviderEvent{Type: EventThinkingDelta, Thinking: "\n\n"}) {
					return run, ctx.Err()
				}
			}
			run.seenSumm++
		case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
			if d := ev.deltaText(); d != "" {
				run.emitted = true
				if !emitEvent(ctx, ch, ProviderEvent{Type: EventThinkingDelta, Thinking: d}) {
					return run, ctx.Err()
				}
			}
		case "response.output_item.done":
			if len(ev.Item) > 0 {
				run.items = append(run.items, ev.Item)
			}
		case "response.completed", "response.incomplete", "response.failed":
			if err := json.Unmarshal(ev.Response, &run.resp); err == nil {
				run.completed = true
			}
			if ev.Type == "response.failed" {
				msg := "response failed"
				if run.resp.Error != nil && run.resp.Error.Message != "" {
					msg = run.resp.Error.Message
				}
				return run, fmt.Errorf("openai responses: %s", msg)
			}
		case "error":
			msg := ev.Message
			if ev.Error != nil && ev.Error.Message != "" {
				msg = ev.Error.Message
			}
			return run, fmt.Errorf("openai responses stream error: %s", msg)
		}
	}
	if err := stream.Err(); err != nil && !errors.Is(err, io.EOF) {
		return run, err
	}
	if !run.completed {
		return run, errors.New("openai responses: stream ended before response.completed")
	}
	return run, nil
}

// finalize turns a completed run into a ProviderResponse and records the
// reasoning items needed to continue the turn statelessly.
func (o *openaiClient) finalizeResponses(run *rsRun, sessionID string) *ProviderResponse {
	outputs := run.resp.Output
	if len(outputs) == 0 {
		outputs = run.items
	}

	var calls, serverCalls []message.ToolCall
	var reasoning []json.RawMessage
	msgID := ""
	fcIDs := map[string]string{}
	for _, raw := range outputs {
		var it rsItem
		if json.Unmarshal(raw, &it) != nil {
			continue
		}
		switch it.Type {
		case "function_call":
			if it.CallID == "" || it.Name == "" {
				continue
			}
			calls = append(calls, message.ToolCall{ID: it.CallID, Name: it.Name, Input: it.Arguments, Type: "function", Finished: true})
			if it.ID != "" {
				fcIDs[it.CallID] = it.ID
			}
		case "reasoning":
			if it.EncryptedContent == "" || it.ID == "" {
				continue
			}
			item := map[string]any{"type": "reasoning", "id": it.ID, "encrypted_content": it.EncryptedContent}
			summary := any([]any{})
			if len(it.Summary) > 0 && string(it.Summary) != "null" {
				summary = it.Summary
			}
			item["summary"] = summary
			if b, err := json.Marshal(item); err == nil {
				reasoning = append(reasoning, b)
			}
		case "message":
			if msgID == "" {
				msgID = it.ID
			}
		case "web_search_call":
			// Built-in web search, run by OpenAI: shown in the session, never
			// executed nor replayed (see ServerToolCallType).
			if it.ID == "" {
				continue
			}
			input := string(it.Action)
			if input == "" || input == "null" {
				input = "{}"
			}
			serverCalls = append(serverCalls, message.ToolCall{ID: it.ID, Name: "web_search", Input: input, Type: ServerToolCallType, Finished: true})
		}
	}

	if len(calls) > 0 && len(reasoning) > 0 {
		ids := make([]string, len(calls))
		for i, c := range calls {
			ids[i] = c.ID
		}
		openaiReasoningStore.put(rsStoreKey(sessionID, o.providerOptions.model.APIModel), calls[0].ID,
			&rsTurnState{reasoning: reasoning, msgID: msgID, fcIDs: fcIDs}, ids)
	}

	reason := ""
	if run.resp.IncompleteDetails != nil {
		reason = run.resp.IncompleteDetails.Reason
	}
	finish := responsesStatusFinishReason(run.resp.Status, reason)
	if len(calls) > 0 {
		finish = message.FinishReasonToolUse
	}
	usage := TokenUsage{}
	if u := run.resp.Usage; u != nil {
		cached := u.InputTokensDetails.CachedTokens
		usage = TokenUsage{
			InputTokens:     u.InputTokens - cached,
			OutputTokens:    u.OutputTokens,
			CacheReadTokens: cached,
			ReasoningTokens: u.OutputTokensDetails.ReasoningTokens,
		}
	}
	usage.WebSearchRequests = int64(len(serverCalls))
	return &ProviderResponse{Content: run.content, ToolCalls: append(serverCalls, calls...), Usage: usage, FinishReason: finish}
}

func (o *openaiClient) streamResponses(ctx context.Context, msgs []message.Message, tls []tools.BaseTool) <-chan ProviderEvent {
	ch := make(chan ProviderEvent)
	sessionID := sessionIDOf(msgs)

	go func() {
		defer close(ch)
		defer func() {
			if r := recover(); r != nil {
				logging.Error("OpenAI responses goroutine panic", fmt.Errorf("%v", r))
				emitEvent(ctx, ch, ProviderEvent{Type: EventError, Error: fmt.Errorf("stream panic: %v", r)})
			}
		}()

		feats := newRSFeatures()
		droppedReplay := false
		attempts := 0
		for {
			attempts++
			body, err := o.buildResponsesBodyFormat(msgs, tls, feats, StructuredOutputFrom(ctx))
			if err != nil {
				emitEvent(ctx, ch, ProviderEvent{Type: EventError, Error: err})
				return
			}
			if cfg := config.Get(); cfg != nil && cfg.Debug {
				logging.Debug("OpenAI responses request", "model", o.providerOptions.model.APIModel, "attempt", attempts, "bytes", len(body))
			}

			run, err := o.runResponsesStream(ctx, body, ch)
			if err == nil {
				emitEvent(ctx, ch, ProviderEvent{Type: EventComplete, Response: o.finalizeResponses(run, sessionID)})
				return
			}
			if ctx.Err() != nil {
				return
			}

			if !run.emitted {
				// Stale replayed reasoning ("Item 'rs_...' not found"): forget
				// the stored reasoning of this session and retry once without
				// replay. This is checked first because it can arrive as a 404.
				if !droppedReplay && isResponsesItemNotFound(err) {
					droppedReplay = true
					logging.Warn("OpenAI Responses API rejected a replayed item; retrying without stored reasoning", "model", o.providerOptions.model.APIModel, "error", err)
					openaiReasoningStore.drop(rsStoreKey(sessionID, o.providerOptions.model.APIModel))
					continue
				}
				if feats.degrade(err) {
					logging.Warn("OpenAI Responses API rejected an optional field; retrying without it", "model", o.providerOptions.model.APIModel, "error", err)
					continue
				}
				if isResponsesUnsupported(err) {
					logging.Warn("OpenAI Responses API unsupported; falling back to Chat Completions", "model", o.providerOptions.model.APIModel, "error", err)
					responsesUnsupported.Store(o.unsupportedKey(), struct{}{})
					for ev := range o.streamChat(ctx, msgs, tls) {
						if !emitEvent(ctx, ch, ev) {
							return
						}
					}
					return
				}
			}

			retry, after, retryErr := o.shouldRetry(attempts, err)
			if retryErr != nil {
				emitEvent(ctx, ch, ProviderEvent{Type: EventError, Error: retryErr})
				return
			}
			if retry {
				notify.Warn(notify.SourceLLMProvider, fmt.Sprintf("Retrying due to rate limit... attempt %d of %d", attempts, o.providerOptions.retryLimit()), 10*time.Second)
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Duration(after) * time.Millisecond):
					continue
				}
			}
			emitEvent(ctx, ch, ProviderEvent{Type: EventError, Error: err})
			return
		}
	}()
	return ch
}
