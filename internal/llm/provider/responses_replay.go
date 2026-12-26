package provider

// responses_replay.go holds the Responses API input builder and the
// reasoning-continuity logic shared by the OpenAI/Azure client
// (openai_responses.go) and the Copilot client (copilot_responses.go).
//
// Requests run statelessly (store:false), so the encrypted reasoning items a
// turn produced must be sent back, verbatim and in front of that turn's
// function_call items, for the model to keep its chain of thought across tool
// calls. They are kept in two places:
//
//   - openaiReasoningStore, an in-memory cache keyed by session and model (the
//     fast path, bounded to rsStoreMaxSessions sessions);
//   - the assistant message itself: the payload is stored on the first tool
//     call's ThoughtSignature, exactly like Anthropic thinking blocks, so it
//     survives restarts, eviction and requests served by another process.
//
// A payload is only replayed to the model that produced it; a model switch
// strips it (agent.sanitizeHistoryForModelSwitch).

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/message"
)

const responsesReasoningPayloadMagic = `{"openai_reasoning":`

// responsesReasoningPayload is the persisted form of rsTurnState.
type responsesReasoningPayload struct {
	V     int               `json:"openai_reasoning"`
	Model string            `json:"model"`
	Items []json.RawMessage `json:"items"`
	MsgID string            `json:"msg_id,omitempty"`
	FCIDs map[string]string `json:"fc_ids,omitempty"`
}

func encodeResponsesReasoning(model string, st *rsTurnState) []byte {
	if st == nil || len(st.reasoning) == 0 {
		return nil
	}
	raw, err := json.Marshal(responsesReasoningPayload{V: 1, Model: model, Items: st.reasoning, MsgID: st.msgID, FCIDs: st.fcIDs})
	if err != nil {
		return nil
	}
	return raw
}

func decodeResponsesReasoning(raw []byte) (responsesReasoningPayload, bool) {
	if !strings.HasPrefix(string(raw), responsesReasoningPayloadMagic) {
		return responsesReasoningPayload{}, false
	}
	var p responsesReasoningPayload
	if err := json.Unmarshal(raw, &p); err != nil || len(p.Items) == 0 {
		return responsesReasoningPayload{}, false
	}
	return p, true
}

// replayableReasoningItem reduces an output reasoning item to what a later
// request needs: id, encrypted_content and summary. nil when the item carries
// no encrypted content (include was not honoured) or no id.
func replayableReasoningItem(it rsItem) json.RawMessage {
	if it.EncryptedContent == "" || it.ID == "" {
		return nil
	}
	item := map[string]any{"type": "reasoning", "id": it.ID, "encrypted_content": it.EncryptedContent}
	summary := any([]any{})
	if len(it.Summary) > 0 && string(it.Summary) != "null" {
		summary = it.Summary
	}
	item["summary"] = summary
	b, err := json.Marshal(item)
	if err != nil {
		return nil
	}
	return b
}

// rememberResponsesReasoning records the reasoning state of a tool-call turn
// in the in-memory store and on calls[0].ThoughtSignature, which the agent
// persists with the assistant message.
func rememberResponsesReasoning(sessionID, model string, calls []message.ToolCall, st *rsTurnState) {
	if len(calls) == 0 || st == nil || len(st.reasoning) == 0 {
		return
	}
	ids := make([]string, len(calls))
	for i, c := range calls {
		ids[i] = c.ID
	}
	openaiReasoningStore.put(rsStoreKey(sessionID, model), calls[0].ID, st, ids)
	if payload := encodeResponsesReasoning(model, st); payload != nil {
		calls[0].ThoughtSignature = payload
	}
}

// responsesTurnState returns the reasoning state to replay in front of an
// assistant turn's calls: the in-memory store first, then the payload
// persisted with the message. nil when replay is off, nothing is stored, the
// turn was cut off by max_tokens or it was produced by another model.
func responsesTurnState(storeKey, model string, msg message.Message, calls []message.ToolCall, replay bool) *rsTurnState {
	if !replay || len(calls) == 0 {
		return nil
	}
	if st := openaiReasoningStore.lookup(storeKey, calls[0].ID); st != nil {
		return st
	}
	if msg.FinishReason() == message.FinishReasonMaxTokens {
		return nil
	}
	for _, tc := range calls {
		p, ok := decodeResponsesReasoning(tc.ThoughtSignature)
		if !ok {
			continue
		}
		if !strings.EqualFold(p.Model, model) {
			return nil
		}
		return &rsTurnState{reasoning: p.Items, msgID: p.MsgID, fcIDs: p.FCIDs}
	}
	return nil
}

// responsesInputItems converts history into Responses API input items.
// provider selects the image data URL flavour; storeKey/replay drive the
// reasoning replay (see responsesTurnState).
func responsesInputItems(msgs []message.Message, model string, attach bool, provider models.ModelProvider, storeKey string, replay bool) []any {
	input := []any{}
	replayable := replayableToolCallIDs(msgs)

	for _, msg := range msgs {
		switch msg.Role {
		case message.User:
			content := []any{map[string]any{"type": "input_text", "text": msg.Content().String()}}
			for _, bin := range msg.BinaryContent() {
				content = append(content, map[string]any{
					"type": "input_image", "image_url": bin.String(provider), "detail": "auto",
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
			state := responsesTurnState(storeKey, model, msg, calls, replay)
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
							"type": "input_image", "image_url": img.String(provider), "detail": "auto",
						})
					}
					input = append(input, map[string]any{"type": "message", "role": "user", "content": content})
				}
			}
		}
	}
	return input
}

// extendedCacheRetentionModels lists the models OpenAI documents as accepting
// prompt_cache_retention "24h" (prompt caching guide, checked 2026-12-26).
// GPT-5.6 and later replace it with prompt_cache_options and route caches
// automatically, so they are deliberately absent.
var extendedCacheRetentionModels = map[string]bool{
	"gpt-5.5": true, "gpt-5.5-pro": true, "gpt-5.4": true, "gpt-5.2": true,
	"gpt-5.1-codex-max": true, "gpt-5.1": true, "gpt-5.1-codex": true,
	"gpt-5.1-codex-mini": true, "gpt-5.1-chat-latest": true,
	"gpt-5": true, "gpt-5-codex": true, "gpt-4.1": true,
}

var datedSnapshotSuffixRe = regexp.MustCompile(`-\d{4}-\d{2}-\d{2}$`)

// supportsExtendedCacheRetention reports whether apiModel (optionally a dated
// snapshot such as "gpt-4.1-2025-04-14") takes prompt_cache_retention "24h".
func supportsExtendedCacheRetention(apiModel string) bool {
	id := strings.ToLower(strings.TrimSpace(apiModel))
	if i := strings.LastIndex(id, "/"); i >= 0 {
		id = id[i+1:]
	}
	id = datedSnapshotSuffixRe.ReplaceAllString(id, "")
	return extendedCacheRetentionModels[id]
}

// extendedCacheRetention: only official OpenAI models on api.openai.com get
// the 24h retention. Other hosts (Azure, gateways) do not document it, and an
// unknown field would cost a rejected request on every turn.
func (o *openaiClient) extendedCacheRetention() bool {
	if o.providerOptions.model.Provider != models.ProviderOpenAI || !isNativeOpenAIBaseURL(o.options.baseURL) {
		return false
	}
	return supportsExtendedCacheRetention(o.providerOptions.model.APIModel)
}
