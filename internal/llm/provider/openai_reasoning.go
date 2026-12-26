package provider

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/message"
)

// Provider-specific request shaping for the OpenAI-compatible client:
// reasoning replay per provider, OpenRouter reasoning_details, prompt-cache
// breakpoints and the usage cost.

// openRouterCacheControl reports whether requests should carry Anthropic-style
// cache_control breakpoints: OpenRouter serving an Anthropic or Google model,
// which cache only explicitly marked prefixes (OpenAI, DeepSeek, Grok... cache
// automatically and ignore the field).
func (o *openaiClient) openRouterCacheControl() bool {
	if o.options.disableCache || o.providerOptions.model.Provider != models.ProviderOpenRouter {
		return false
	}
	id := strings.ToLower(o.providerOptions.model.APIModel)
	return strings.HasPrefix(id, "anthropic/") || strings.HasPrefix(id, "google/")
}

func ephemeralCacheControl() map[string]any {
	return map[string]any{"cache_control": map[string]any{"type": "ephemeral"}}
}

// reasoningReplayFields returns the extra fields that replay an assistant
// turn's reasoning to the provider, or nil when it must not be replayed.
//
//   - Ollama (<think> tags): nothing. Re-injecting the reasoning as text only
//     costs context; the model does not need it.
//   - Groq, xAI and api.openai.com: nothing. Their Chat Completions input has
//     no reasoning field (Groq rejects unknown message properties; xAI only
//     round-trips reasoning on the Responses API).
//   - OpenRouter: reasoning_details exactly as received (Gemini 3 thought
//     signatures, Claude signed thinking) when captured for this model,
//     otherwise the plain "reasoning" string.
//   - Everything else (openai-compatible, local, llama.cpp, DeepSeek/Kimi
//     style servers): reasoning_content, which those servers require on
//     tool-calling turns of thinking models.
func (o *openaiClient) reasoningReplayFields(msg message.Message) map[string]any {
	model := o.providerOptions.model
	switch model.Provider {
	case models.ProviderOllama, models.ProviderGROQ, models.ProviderXAI:
		return nil
	case models.ProviderOpenAI:
		if isNativeOpenAIBaseURL(o.options.baseURL) {
			return nil
		}
	case models.ProviderOpenRouter:
		for _, call := range msg.ToolCalls() {
			if details, ok := decodeReasoningDetails(call.ThoughtSignature, model.APIModel); ok {
				return map[string]any{"reasoning_details": details}
			}
		}
		if thinking := msg.ReasoningContent().Thinking; thinking != "" {
			return map[string]any{"reasoning": thinking}
		}
		return nil
	}
	if thinking := msg.ReasoningContent().Thinking; thinking != "" {
		return map[string]any{"reasoning_content": thinking}
	}
	return nil
}

// reasoningDetailsMagic prefixes the OpenRouter reasoning_details payload
// stored in ToolCall.ThoughtSignature. The prefix keeps it apart from the
// Anthropic thinking payload and from raw Gemini signatures stored there.
const reasoningDetailsMagic = `{"openrouter_reasoning_details":`

type reasoningDetailsPayload struct {
	Details json.RawMessage `json:"openrouter_reasoning_details"`
	Model   string          `json:"model"`
}

// attachReasoningDetails stores the turn's reasoning_details on its first tool
// call, so they persist with the message (no schema change) and are replayed
// unchanged with the next request. Without tool calls there is nothing to
// continue, so nothing is stored.
func attachReasoningDetails(toolCalls []message.ToolCall, model string, details json.RawMessage) {
	if len(toolCalls) == 0 || len(details) == 0 {
		return
	}
	raw, err := json.Marshal(reasoningDetailsPayload{Details: details, Model: model})
	if err != nil {
		return
	}
	toolCalls[0].ThoughtSignature = raw
}

// decodeReasoningDetails returns the stored reasoning_details when they were
// produced by the same model (signatures do not transfer between models).
func decodeReasoningDetails(raw []byte, model string) (any, bool) {
	if !bytes.HasPrefix(raw, []byte(reasoningDetailsMagic)) {
		return nil, false
	}
	var p reasoningDetailsPayload
	if err := json.Unmarshal(raw, &p); err != nil || len(p.Details) == 0 || p.Model != model {
		return nil, false
	}
	var details []any
	if err := json.Unmarshal(p.Details, &details); err != nil || len(details) == 0 {
		return nil, false
	}
	return details, true
}

// reasoningDetailsFromMessage extracts reasoning_details from a non-streaming
// choice message.
func reasoningDetailsFromMessage(rawMessage string) json.RawMessage {
	if rawMessage == "" {
		return nil
	}
	var m struct {
		Details json.RawMessage `json:"reasoning_details"`
	}
	if err := json.Unmarshal([]byte(rawMessage), &m); err != nil {
		return nil
	}
	var list []json.RawMessage
	if json.Unmarshal(m.Details, &list) != nil || len(list) == 0 {
		return nil
	}
	return m.Details
}

// reasoningDetailsAccumulator rebuilds the reasoning_details array from
// streamed deltas: consecutive chunks of the same block (same type and index)
// are merged, concatenating their text/summary/data and keeping the last
// non-empty id, format and signature.
type reasoningDetailsAccumulator struct {
	items []map[string]any
}

func (a *reasoningDetailsAccumulator) add(raw json.RawMessage) {
	var chunk []map[string]any
	if err := json.Unmarshal(raw, &chunk); err != nil {
		return
	}
	for _, item := range chunk {
		if item == nil {
			continue
		}
		if n := len(a.items); n > 0 && sameReasoningBlock(a.items[n-1], item) {
			mergeReasoningBlock(a.items[n-1], item)
			continue
		}
		a.items = append(a.items, item)
	}
}

func sameReasoningBlock(prev, next map[string]any) bool {
	if prev["type"] != next["type"] {
		return false
	}
	pi, pok := prev["index"]
	ni, nok := next["index"]
	return pok && nok && pi == ni
}

func mergeReasoningBlock(dst, src map[string]any) {
	for k, v := range src {
		switch k {
		case "text", "summary", "data":
			if s, ok := v.(string); ok {
				prev, _ := dst[k].(string)
				dst[k] = prev + s
			}
		default:
			if v == nil {
				continue
			}
			if s, ok := v.(string); ok && s == "" {
				continue
			}
			dst[k] = v
		}
	}
}

func (a *reasoningDetailsAccumulator) json() json.RawMessage {
	if len(a.items) == 0 {
		return nil
	}
	raw, err := json.Marshal(a.items)
	if err != nil {
		return nil
	}
	return raw
}

// usageCost reads usage.cost (USD), which OpenRouter returns for every
// request.
func usageCost(rawUsage string) (float64, bool) {
	if rawUsage == "" {
		return 0, false
	}
	var u struct {
		Cost *float64 `json:"cost"`
	}
	if err := json.Unmarshal([]byte(rawUsage), &u); err != nil || u.Cost == nil {
		return 0, false
	}
	return *u.Cost, true
}
