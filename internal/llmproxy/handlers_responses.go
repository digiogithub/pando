package llmproxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
	"github.com/google/uuid"
)

// This file serves POST /v1/responses (OpenAI Responses API), the only wire
// protocol current Codex CLI speaks to custom providers. Requests are
// translated to Pando's provider layer like /v1/chat/completions; reasoning
// items, hosted tools (web_search, file_search...) and server-side state
// (store, previous_response_id) are not supported.

type responsesRequest struct {
	Model           string            `json:"model"`
	Instructions    string            `json:"instructions,omitempty"`
	Input           json.RawMessage   `json:"input"`
	Tools           []json.RawMessage `json:"tools,omitempty"`
	ToolChoice      json.RawMessage   `json:"tool_choice,omitempty"`
	Stream          bool              `json:"stream,omitempty"`
	MaxOutputTokens *int64            `json:"max_output_tokens,omitempty"`
	Reasoning       *struct {
		Effort string `json:"effort,omitempty"`
	} `json:"reasoning,omitempty"`
}

// responsesItem is one input item; only the fields the proxy uses.
type responsesItem struct {
	Type      string          `json:"type"`
	Role      string          `json:"role,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`
	CallID    string          `json:"call_id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Namespace string          `json:"namespace,omitempty"`
	Arguments string          `json:"arguments,omitempty"`
	Input     string          `json:"input,omitempty"`
	Output    json.RawMessage `json:"output,omitempty"`
}

// responsesToolDef is a Responses tool: a function, a freeform custom tool,
// or a namespace grouping functions.
type responsesToolDef struct {
	Type        string             `json:"type"`
	Name        string             `json:"name"`
	Description string             `json:"description,omitempty"`
	Parameters  interface{}        `json:"parameters,omitempty"`
	Tools       []responsesToolDef `json:"tools,omitempty"`
}

// responsesToolRef maps the flat name offered to the upstream model back to
// the client's tool.
type responsesToolRef struct {
	namespace, name string
	custom          bool
}

// namespacedToolSep joins a namespace and a tool name into the flat function
// name offered upstream (function names allow [A-Za-z0-9_-]).
const namespacedToolSep = "__"

func flatToolName(namespace, name string) string {
	if namespace == "" {
		return name
	}
	return namespace + namespacedToolSep + name
}

// responsesTools converts Responses tools into proxy tools plus the reverse
// name map. Hosted tools are skipped.
func responsesTools(raw []json.RawMessage) ([]tools.BaseTool, map[string]responsesToolRef) {
	refs := map[string]responsesToolRef{}
	var out []tools.BaseTool
	var add func(def responsesToolDef, namespace string)
	add = func(def responsesToolDef, namespace string) {
		switch def.Type {
		case "function":
			if def.Name == "" {
				return
			}
			flat := flatToolName(namespace, def.Name)
			refs[flat] = responsesToolRef{namespace: namespace, name: def.Name}
			out = append(out, schemaToProxyTool(flat, def.Description, def.Parameters))
		case "custom":
			if def.Name == "" {
				return
			}
			flat := flatToolName(namespace, def.Name)
			refs[flat] = responsesToolRef{namespace: namespace, name: def.Name, custom: true}
			out = append(out, schemaToProxyTool(flat, def.Description+"\n\nPass the tool's raw input text in the \"input\" field.", map[string]any{
				"type":       "object",
				"properties": map[string]any{"input": map[string]any{"type": "string"}},
				"required":   []string{"input"},
			}))
		case "namespace":
			for _, sub := range def.Tools {
				add(sub, def.Name)
			}
		}
	}
	for _, r := range raw {
		var def responsesToolDef
		if json.Unmarshal(r, &def) == nil {
			add(def, "")
		}
	}
	return out, refs
}

// responsesText joins the text of a Responses content value (string or
// array of input_text / output_text parts).
func responsesText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var texts []string
	for _, p := range parts {
		if p.Text != "" && (p.Type == "input_text" || p.Type == "output_text" || p.Type == "text") {
			texts = append(texts, p.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// responsesUserParts converts user content into message parts.
func responsesUserParts(raw json.RawMessage) []message.ContentPart {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return appendText(nil, s)
	}
	var items []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL string `json:"image_url"`
		Detail   string `json:"detail"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	var parts []message.ContentPart
	for _, it := range items {
		switch it.Type {
		case "input_text", "text":
			parts = appendText(parts, it.Text)
		case "input_image":
			if it.ImageURL != "" {
				parts = append(parts, message.ImageURLContent{URL: it.ImageURL, Detail: it.Detail})
			}
		}
	}
	return parts
}

// responsesInputToInternal converts the input (a string or an item list)
// into internal messages and returns the system text found in developer /
// system messages.
func responsesInputToInternal(input json.RawMessage) ([]message.Message, string) {
	var text string
	if json.Unmarshal(input, &text) == nil {
		return []message.Message{{Role: message.User, Parts: appendText(nil, text)}}, ""
	}
	var items []responsesItem
	if json.Unmarshal(input, &items) != nil {
		return nil, ""
	}
	var (
		msgs   []message.Message
		system []string
	)
	// lastAssistant returns the trailing assistant message, creating one, so
	// text and the calls that follow it share a turn.
	lastAssistant := func() *message.Message {
		if n := len(msgs); n > 0 && msgs[n-1].Role == message.Assistant {
			return &msgs[n-1]
		}
		msgs = append(msgs, message.Message{Role: message.Assistant})
		return &msgs[len(msgs)-1]
	}
	for _, it := range items {
		switch it.Type {
		case "message", "":
			switch it.Role {
			case "system", "developer":
				if t := responsesText(it.Content); t != "" {
					system = append(system, t)
				}
			case "user":
				if parts := responsesUserParts(it.Content); len(parts) > 0 {
					msgs = append(msgs, message.Message{Role: message.User, Parts: parts})
				}
			case "assistant":
				if t := responsesText(it.Content); t != "" {
					a := lastAssistant()
					a.Parts = appendText(a.Parts, t)
				}
			}
		case "function_call", "custom_tool_call":
			args := it.Arguments
			if it.Type == "custom_tool_call" {
				b, _ := json.Marshal(map[string]string{"input": it.Input})
				args = string(b)
			}
			a := lastAssistant()
			a.Parts = append(a.Parts, message.ToolCall{
				ID:    it.CallID,
				Name:  flatToolName(it.Namespace, it.Name),
				Input: args,
				Type:  "function",
			})
		case "function_call_output", "custom_tool_call_output":
			msgs = append(msgs, message.Message{
				Role:  message.Tool,
				Parts: []message.ContentPart{message.ToolResult{ToolCallID: it.CallID, Content: responsesText(it.Output)}},
			})
		}
	}
	return msgs, strings.Join(system, "\n\n")
}

// responsesOutputItem renders a tool call as a Responses output item.
func responsesCallItem(id string, tc message.ToolCall, refs map[string]responsesToolRef, status string) map[string]any {
	ref, ok := refs[tc.Name]
	if !ok {
		ref = responsesToolRef{name: tc.Name}
	}
	item := map[string]any{"id": id, "call_id": tc.ID, "name": ref.name, "status": status}
	if ref.namespace != "" {
		item["namespace"] = ref.namespace
	}
	if ref.custom {
		var in struct {
			Input string `json:"input"`
		}
		_ = json.Unmarshal([]byte(tc.Input), &in)
		item["type"] = "custom_tool_call"
		item["input"] = in.Input
	} else {
		item["type"] = "function_call"
		item["arguments"] = tc.Input
	}
	return item
}

func responsesUsage(u anthropicUsage) map[string]any {
	input := u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
	return map[string]any{
		"input_tokens":          input,
		"input_tokens_details":  map[string]any{"cached_tokens": u.CacheReadInputTokens},
		"output_tokens":         u.OutputTokens,
		"output_tokens_details": map[string]any{"reasoning_tokens": 0},
		"total_tokens":          input + u.OutputTokens,
	}
}

func writeResponsesError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"type": "invalid_request_error", "code": code, "message": msg}})
}

// handleResponses handles POST /v1/responses.
func (s *LLMProxyServer) handleResponses(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxMessagesBody))
	if err != nil {
		writeResponsesError(w, http.StatusBadRequest, "invalid_body", err.Error())
		return
	}
	var req responsesRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeResponsesError(w, http.StatusBadRequest, "invalid_body", err.Error())
		return
	}
	if req.Model == "" {
		writeResponsesError(w, http.StatusBadRequest, "missing_model", "model is required")
		return
	}
	resolved, ok := s.resolve(req.Model)
	if !ok {
		writeResponsesError(w, http.StatusNotFound, "model_not_found", fmt.Sprintf("model '%s' not found or no provider configured for it", req.Model))
		return
	}
	model, account := resolved.model, resolved.account
	r, meter := startUsage(r, "responses", model, req.Stream)
	defer meter.finish()

	msgs, system := responsesInputToInternal(req.Input)
	system = joinSystem(req.Instructions, system)
	reqTools, refs := responsesTools(req.Tools)
	var choice string
	_ = json.Unmarshal(req.ToolChoice, &choice)
	if choice == "none" {
		reqTools = nil
	}

	maxTokens := model.DefaultMaxTokens
	if maxTokens <= 0 {
		maxTokens = 4096
	}
	if req.MaxOutputTokens != nil && *req.MaxOutputTokens > 0 {
		maxTokens = *req.MaxOutputTokens
	}
	effort := ""
	if req.Reasoning != nil && req.Reasoning.Effort != "" && (model.CanReason || model.SupportsReasoningEffort) {
		effort = closestEffort(model, strings.ToLower(req.Reasoning.Effort))
	}
	prov, err := provider.NewProviderFromAccount(account, model, maxTokens, system, reasoningEffortOptions(model, effort)...)
	if err != nil {
		meter.setStatus(http.StatusInternalServerError)
		writeResponsesError(w, http.StatusInternalServerError, "provider_error", err.Error())
		return
	}

	rs := &responsesStream{
		id:      "resp_" + strings.ReplaceAll(uuid.New().String(), "-", ""),
		created: time.Now().Unix(),
		model:   model,
		refs:    refs,
	}
	if req.Stream {
		rs.stream(r, w, prov, msgs, reqTools)
		return
	}

	resp, err := prov.SendMessages(r.Context(), msgs, reqTools)
	if err != nil {
		status, _ := anthropicProviderError(err)
		meter.setStatus(status)
		writeResponsesError(w, status, "provider_error", err.Error())
		return
	}
	meter.setProviderUsage(resp.Usage)
	var output []any
	if resp.Content != "" {
		output = append(output, rs.messageItem(rs.newID("msg"), resp.Content, "completed"))
	}
	for _, tc := range resp.ToolCalls {
		if tc.Type == provider.ServerToolCallType {
			continue
		}
		output = append(output, responsesCallItem(rs.newID("fc"), tc, refs, "completed"))
	}
	writeJSON(w, http.StatusOK, rs.response("completed", output, responsesUsage(usageFromProvider(resp.Usage))))
}

// responsesStream renders a provider stream as Responses SSE events.
type responsesStream struct {
	id      string
	created int64
	model   models.Model
	refs    map[string]responsesToolRef
	seq     int
	n       int
	w       http.ResponseWriter
	flusher http.Flusher
	output  []any
}

func (rs *responsesStream) newID(prefix string) string {
	rs.n++
	return fmt.Sprintf("%s_%s_%d", prefix, rs.id[5:17], rs.n)
}

func (rs *responsesStream) response(status string, output []any, usage map[string]any) map[string]any {
	if output == nil {
		output = []any{}
	}
	resp := map[string]any{
		"id": rs.id, "object": "response", "created_at": rs.created, "status": status,
		"model": string(rs.model.ID), "output": output, "parallel_tool_calls": true,
	}
	if usage != nil {
		resp["usage"] = usage
	}
	return resp
}

func (rs *responsesStream) messageItem(id, text, status string) map[string]any {
	content := []any{}
	if status == "completed" {
		content = append(content, map[string]any{"type": "output_text", "text": text, "annotations": []any{}})
	}
	return map[string]any{"type": "message", "id": id, "status": status, "role": "assistant", "content": content}
}

func (rs *responsesStream) event(name string, payload map[string]any) bool {
	payload["type"] = name
	payload["sequence_number"] = rs.seq
	rs.seq++
	data, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	if _, err := fmt.Fprintf(rs.w, "event: %s\ndata: %s\n\n", name, data); err != nil {
		return false
	}
	if rs.flusher != nil {
		rs.flusher.Flush()
	}
	return true
}

func (rs *responsesStream) stream(r *http.Request, w http.ResponseWriter, prov provider.Provider, msgs []message.Message, reqTools []tools.BaseTool) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	rs.w = w
	rs.flusher, _ = w.(http.Flusher)
	meter := meterFrom(r.Context())

	if !rs.event("response.created", map[string]any{"response": rs.response("in_progress", nil, nil)}) ||
		!rs.event("response.in_progress", map[string]any{"response": rs.response("in_progress", nil, nil)}) {
		return
	}

	var (
		textID   string
		text     strings.Builder
		openCall *message.ToolCall
		callID   string
		streamed = map[string]bool{}
	)
	closeText := func() bool {
		if textID == "" {
			return true
		}
		idx := len(rs.output)
		full := text.String()
		item := rs.messageItem(textID, full, "completed")
		ok := rs.event("response.output_text.done", map[string]any{"item_id": textID, "output_index": idx, "content_index": 0, "text": full}) &&
			rs.event("response.content_part.done", map[string]any{"item_id": textID, "output_index": idx, "content_index": 0, "part": map[string]any{"type": "output_text", "text": full, "annotations": []any{}}}) &&
			rs.event("response.output_item.done", map[string]any{"output_index": idx, "item": item})
		rs.output = append(rs.output, item)
		textID = ""
		text.Reset()
		return ok
	}
	closeCall := func() bool {
		if openCall == nil {
			return true
		}
		idx := len(rs.output)
		item := responsesCallItem(callID, *openCall, rs.refs, "completed")
		ok := true
		if item["type"] == "function_call" {
			ok = rs.event("response.function_call_arguments.done", map[string]any{"item_id": callID, "output_index": idx, "arguments": openCall.Input})
		}
		ok = ok && rs.event("response.output_item.done", map[string]any{"output_index": idx, "item": item})
		rs.output = append(rs.output, item)
		openCall = nil
		return ok
	}
	fullCall := func(tc message.ToolCall) bool {
		id := rs.newID("fc")
		idx := len(rs.output)
		if !rs.event("response.output_item.added", map[string]any{"output_index": idx, "item": responsesCallItem(id, tc, rs.refs, "in_progress")}) {
			return false
		}
		openCall, callID = &tc, id
		return closeCall()
	}

	for event := range prov.StreamResponse(r.Context(), msgs, reqTools) {
		switch event.Type {
		case provider.EventContentDelta:
			if event.Content == "" {
				continue
			}
			if !closeCall() {
				return
			}
			if textID == "" {
				textID = rs.newID("msg")
				idx := len(rs.output)
				if !rs.event("response.output_item.added", map[string]any{"output_index": idx, "item": rs.messageItem(textID, "", "in_progress")}) ||
					!rs.event("response.content_part.added", map[string]any{"item_id": textID, "output_index": idx, "content_index": 0, "part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}}) {
					return
				}
			}
			text.WriteString(event.Content)
			if !rs.event("response.output_text.delta", map[string]any{"item_id": textID, "output_index": len(rs.output), "content_index": 0, "delta": event.Content}) {
				return
			}
		case provider.EventToolUseStart:
			tc := event.ToolCall
			if tc == nil || tc.ID == "" || tc.Type == provider.ServerToolCallType {
				continue
			}
			if !closeText() || !closeCall() {
				return
			}
			call := message.ToolCall{ID: tc.ID, Name: tc.Name, Type: "function"}
			openCall, callID = &call, rs.newID("fc")
			streamed[tc.ID] = true
			if !rs.event("response.output_item.added", map[string]any{"output_index": len(rs.output), "item": responsesCallItem(callID, call, rs.refs, "in_progress")}) {
				return
			}
		case provider.EventToolUseDelta:
			if tc := event.ToolCall; tc != nil && openCall != nil && openCall.ID == tc.ID && tc.Input != "" {
				openCall.Input += tc.Input
				if ref := rs.refs[openCall.Name]; !ref.custom {
					if !rs.event("response.function_call_arguments.delta", map[string]any{"item_id": callID, "output_index": len(rs.output), "delta": tc.Input}) {
						return
					}
				}
			}
		case provider.EventToolUseStop:
			if tc := event.ToolCall; tc != nil && openCall != nil && openCall.ID == tc.ID && !closeCall() {
				return
			}
		case provider.EventComplete:
			if !closeText() || !closeCall() {
				return
			}
			usage := anthropicUsage{}
			if resp := event.Response; resp != nil {
				for _, tc := range resp.ToolCalls {
					if tc.Type == provider.ServerToolCallType || streamed[tc.ID] {
						continue
					}
					if !fullCall(tc) {
						return
					}
				}
				usage = usageFromProvider(resp.Usage)
			}
			meter.setUsage(usage)
			rs.event("response.completed", map[string]any{"response": rs.response("completed", rs.output, responsesUsage(usage))})
			return
		case provider.EventError:
			msg, code := "stream error", "server_error"
			status := http.StatusBadGateway
			if event.Error != nil {
				msg = event.Error.Error()
				var errType string
				status, errType = anthropicProviderError(event.Error)
				switch errType {
				case "rate_limit_error":
					code = "rate_limit_exceeded"
				case "invalid_request_error":
					if strings.Contains(strings.ToLower(msg), "context") {
						code = "context_length_exceeded"
					}
				}
			}
			meter.setStatus(status)
			resp := rs.response("failed", rs.output, nil)
			resp["error"] = map[string]any{"code": code, "message": msg}
			rs.event("response.failed", map[string]any{"response": resp})
			return
		}
	}
	// The provider closed the stream without a completion event.
	if closeText() && closeCall() {
		rs.event("response.completed", map[string]any{"response": rs.response("completed", rs.output, responsesUsage(anthropicUsage{}))})
	}
}
