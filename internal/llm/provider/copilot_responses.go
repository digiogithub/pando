package provider

// copilot_responses.go makes Copilot's Responses API requests stateless with
// reasoning continuity, like the OpenAI client (openai_responses.go): every
// request carries store:false and include ["reasoning.encrypted_content"],
// and the encrypted reasoning items of earlier tool-call turns are replayed in
// front of their function_call items (shared logic in responses_replay.go).
//
// The vendored SDK's typed input params cannot express encrypted_content, so
// the input array is rebuilt by responsesInputItems and set on the request
// body with option.WithJSONSet; the typed params still carry every other field.
// Assistant items get no random ids: ids are either the ones the server
// returned for that turn (replayed from history) or omitted, so the input
// prefix is byte-identical between requests and stays cacheable.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"

	"github.com/digiogithub/pando/internal/message"
	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
	"github.com/openai/openai-go/responses"
)

// copilotResponsesStatelessOpts returns the request options that switch a
// Copilot Responses request to stateless reasoning replay. replay=false sends
// the history without stored reasoning (after the server rejected it).
func (c *copilotClient) copilotResponsesStatelessOpts(msgs []message.Message, replay bool) []option.RequestOption {
	model := c.providerOptions.model
	input := responsesInputItems(msgs, model.APIModel, model.SupportsAttachments, model.Provider,
		rsStoreKey(sessionIDOf(msgs), model.APIModel), replay)
	opts := []option.RequestOption{
		option.WithJSONSet("store", false),
		option.WithJSONSet("input", input),
	}
	if model.CanReason || model.SupportsReasoningEffort {
		opts = append(opts, option.WithJSONSet("include", []string{"reasoning.encrypted_content"}))
	}
	return opts
}

// copilotResponsesRequestOpts combines the reasoning summary options with the
// stateless replay options for one attempt.
func copilotResponsesRequestOpts(params responses.ResponseNewParams, stateless []option.RequestOption) []option.RequestOption {
	return append(responsesReasoningSummaryOpts(params), stateless...)
}

// rememberCopilotResponsesReasoning extracts the encrypted reasoning items,
// message id and function_call ids of a completed response and records them
// on toolCalls (see rememberResponsesReasoning).
func (c *copilotClient) rememberCopilotResponsesReasoning(msgs []message.Message, output []responses.ResponseOutputItemUnion, toolCalls []message.ToolCall) {
	if len(toolCalls) == 0 {
		return
	}
	st := &rsTurnState{fcIDs: map[string]string{}}
	for _, item := range output {
		var it rsItem
		if json.Unmarshal([]byte(item.RawJSON()), &it) != nil {
			continue
		}
		switch it.Type {
		case "reasoning":
			if b := replayableReasoningItem(it); b != nil {
				st.reasoning = append(st.reasoning, b)
			}
		case "message":
			if st.msgID == "" {
				st.msgID = it.ID
			}
		case "function_call":
			if it.CallID != "" && it.ID != "" {
				st.fcIDs[it.CallID] = it.ID
			}
		}
	}
	rememberResponsesReasoning(sessionIDOf(msgs), c.providerOptions.model.APIModel, toolCalls, st)
}

// copilotReplayRejectedRe matches 400s caused by the stateless request shape
// itself (store / include / replayed reasoning), so the request can be retried
// once without replay.
var copilotReplayRejectedRe = regexp.MustCompile(`(?i)(encrypted_content|encrypted content|reasoning\.encrypted|'store'|"store"|item\s+(with\s+id\s+)?['"]?(rs|fc|msg)_|of\s+type\s+'reasoning')`)

// isCopilotReplayRejection reports whether err is a 4xx rejecting the
// replayed reasoning or the stateless fields.
func isCopilotReplayRejection(err error) bool {
	if isResponsesItemNotFound(err) {
		return true
	}
	var apierr *openai.Error
	if !errors.As(err, &apierr) || apierr.StatusCode != 400 {
		return false
	}
	return copilotReplayRejectedRe.MatchString(apierr.RawJSON() + " " + apierr.Message)
}

// copilotOutputMessageID is a stable item id for a replayed assistant message
// on the typed fallback path: derived from the stored message id (or its
// text), never random, so the request prefix does not change between turns.
func copilotOutputMessageID(msg message.Message) string {
	src := msg.ID
	if src == "" {
		src = msg.Content().String()
	}
	sum := sha256.Sum256([]byte(src))
	return "msg_" + hex.EncodeToString(sum[:16])
}
