package message

import (
	"encoding/base64"
	"slices"
	"time"

	"github.com/digiogithub/pando/internal/llm/models"
)

type MessageRole string

const (
	Assistant MessageRole = "assistant"
	User      MessageRole = "user"
	System    MessageRole = "system"
	Tool      MessageRole = "tool"
)

type FinishReason string

const (
	FinishReasonEndTurn          FinishReason = "end_turn"
	FinishReasonMaxTokens        FinishReason = "max_tokens"
	FinishReasonToolUse          FinishReason = "tool_use"
	FinishReasonCanceled         FinishReason = "canceled"
	FinishReasonError            FinishReason = "error"
	FinishReasonPermissionDenied FinishReason = "permission_denied"
	// FinishReasonRefusal: the model declined the request (Anthropic stop_reason
	// "refusal", OpenAI content_filter).
	FinishReasonRefusal FinishReason = "refusal"
	// FinishReasonPauseTurn: the server paused a long-running turn (Anthropic
	// "pause_turn"); resending the conversation lets it continue.
	FinishReasonPauseTurn FinishReason = "pause_turn"
	// FinishReasonContextExceeded: generation stopped because the context window
	// was exhausted (Anthropic "model_context_window_exceeded").
	FinishReasonContextExceeded FinishReason = "context_window_exceeded"

	// Should never happen
	FinishReasonUnknown FinishReason = "unknown"
)

type ContentPart interface {
	isPart()
}

type ReasoningContent struct {
	Thinking string `json:"thinking"`
}

func (tc ReasoningContent) String() string {
	return tc.Thinking
}
func (ReasoningContent) isPart() {}

type TextContent struct {
	Text string `json:"text"`
}

func (tc TextContent) String() string {
	return tc.Text
}

func (TextContent) isPart() {}

type ImageURLContent struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

func (iuc ImageURLContent) String() string {
	return iuc.URL
}

func (ImageURLContent) isPart() {}

type BinaryContent struct {
	Path     string
	MIMEType string
	Data     []byte
}

// String renders the binary payload for a given provider. OpenAI-compatible
// providers (OpenAI, Azure, Copilot, and the OpenAI-compatible catch-all) expect
// a full data URL both in chat completions `image_url` and in the Responses API
// `input_image.image_url`; a bare base64 blob is rejected there with
// "the provided image URL is invalid". Anthropic/Gemini/Bedrock take the raw
// base64 payload with the media type carried in a separate field.
func (bc BinaryContent) String(provider models.ModelProvider) string {
	base64Encoded := base64.StdEncoding.EncodeToString(bc.Data)
	switch provider {
	case models.ProviderOpenAI, models.ProviderAzure, models.ProviderCopilot, models.ProviderOpenAICompatible:
		return "data:" + bc.mimeTypeOrDefault() + ";base64," + base64Encoded
	}
	return base64Encoded
}

// mimeTypeOrDefault guards against an empty MIME type, which would produce the
// malformed data URL "data:;base64,...".
func (bc BinaryContent) mimeTypeOrDefault() string {
	if bc.MIMEType != "" {
		return bc.MIMEType
	}
	return "image/png"
}

func (BinaryContent) isPart() {}

type ToolCall struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Input            string `json:"input"`
	Type             string `json:"type"`
	Finished         bool   `json:"finished"`
	ThoughtSignature []byte `json:"thought_signature,omitempty"`
}

func (ToolCall) isPart() {}

type ToolResult struct {
	ToolCallID string `json:"tool_call_id"`
	Name       string `json:"name"`
	Content    string `json:"content"`
	Metadata   string `json:"metadata"`
	IsError    bool   `json:"is_error"`
	// Images carries binary image(s) produced by an image-type tool response
	// (e.g. browser_screenshot). They are sent to vision-capable models as real
	// image blocks; Content holds a short textual placeholder in that case. The
	// raw base64 never lives in Content, so it is not dumped in the TUI/WebUI.
	Images []BinaryContent `json:"images,omitempty"`
	// Input holds the original tool call input JSON. It is NOT persisted to the
	// database (json:"-") and is populated in-flight by the agent so that the
	// ACP layer can include rawInput in tool_call_update messages even when the
	// streaming AgentEventTypeToolCall events were dropped due to buffer overflow.
	Input string `json:"-"`
}

func (ToolResult) isPart() {}

// SanitizedForPrompt returns the tool result as it should be sent to the model.
// Image data now lives in the Images field (Content is only a placeholder), so
// no special blanking is required.
func (tr ToolResult) SanitizedForPrompt() ToolResult {
	return tr
}

type Finish struct {
	Reason FinishReason `json:"reason"`
	Time   int64        `json:"time"`
	// Details is optional provider text explaining the finish (for a refusal:
	// its category and explanation). Shown to the user, never to the model.
	Details string `json:"details,omitempty"`
}

func (Finish) isPart() {}

type Message struct {
	ID        string
	Role      MessageRole
	SessionID string
	Parts     []ContentPart
	Model     models.ModelID
	CreatedAt int64
	UpdatedAt int64
}

func (m *Message) Content() TextContent {
	for _, part := range m.Parts {
		if c, ok := part.(TextContent); ok {
			return c
		}
	}
	return TextContent{}
}

func (m *Message) ReasoningContent() ReasoningContent {
	for _, part := range m.Parts {
		if c, ok := part.(ReasoningContent); ok {
			return c
		}
	}
	return ReasoningContent{}
}

func (m *Message) ImageURLContent() []ImageURLContent {
	imageURLContents := make([]ImageURLContent, 0)
	for _, part := range m.Parts {
		if c, ok := part.(ImageURLContent); ok {
			imageURLContents = append(imageURLContents, c)
		}
	}
	return imageURLContents
}

func (m *Message) BinaryContent() []BinaryContent {
	binaryContents := make([]BinaryContent, 0)
	for _, part := range m.Parts {
		if c, ok := part.(BinaryContent); ok {
			binaryContents = append(binaryContents, c)
		}
	}
	return binaryContents
}

func (m *Message) ToolCalls() []ToolCall {
	toolCalls := make([]ToolCall, 0)
	for _, part := range m.Parts {
		if c, ok := part.(ToolCall); ok {
			toolCalls = append(toolCalls, c)
		}
	}
	return toolCalls
}

func (m *Message) ToolResults() []ToolResult {
	toolResults := make([]ToolResult, 0)
	for _, part := range m.Parts {
		if c, ok := part.(ToolResult); ok {
			toolResults = append(toolResults, c)
		}
	}
	return toolResults
}

func (m *Message) IsFinished() bool {
	for _, part := range m.Parts {
		if _, ok := part.(Finish); ok {
			return true
		}
	}
	return false
}

func (m *Message) FinishPart() *Finish {
	for _, part := range m.Parts {
		if c, ok := part.(Finish); ok {
			return &c
		}
	}
	return nil
}

func (m *Message) FinishReason() FinishReason {
	for _, part := range m.Parts {
		if c, ok := part.(Finish); ok {
			return c.Reason
		}
	}
	return ""
}

// FinishDetails returns the provider-supplied explanation stored with the finish
// part ("" when there is none).
func (m *Message) FinishDetails() string {
	for _, part := range m.Parts {
		if c, ok := part.(Finish); ok {
			return c.Details
		}
	}
	return ""
}

func (m *Message) IsThinking() bool {
	if m.ReasoningContent().Thinking != "" && m.Content().Text == "" && !m.IsFinished() {
		return true
	}
	return false
}

func (m *Message) AppendContent(delta string) {
	found := false
	for i, part := range m.Parts {
		if c, ok := part.(TextContent); ok {
			m.Parts[i] = TextContent{Text: c.Text + delta}
			found = true
		}
	}
	if !found {
		m.Parts = append(m.Parts, TextContent{Text: delta})
	}
}

func (m *Message) AppendReasoningContent(delta string) {
	found := false
	for i, part := range m.Parts {
		if c, ok := part.(ReasoningContent); ok {
			m.Parts[i] = ReasoningContent{Thinking: c.Thinking + delta}
			found = true
		}
	}
	if !found {
		m.Parts = append(m.Parts, ReasoningContent{Thinking: delta})
	}
}

func (m *Message) FinishToolCall(toolCallID string) {
	for i, part := range m.Parts {
		if c, ok := part.(ToolCall); ok {
			if c.ID == toolCallID {
				m.Parts[i] = ToolCall{
					ID:       c.ID,
					Name:     c.Name,
					Input:    c.Input,
					Type:     c.Type,
					Finished: true,
					// Keep provider replay data (e.g. Anthropic thinking blocks).
					ThoughtSignature: c.ThoughtSignature,
				}
				return
			}
		}
	}
}

func (m *Message) AppendToolCallInput(toolCallID string, inputDelta string) {
	for i, part := range m.Parts {
		if c, ok := part.(ToolCall); ok {
			if c.ID == toolCallID {
				m.Parts[i] = ToolCall{
					ID:       c.ID,
					Name:     c.Name,
					Input:    c.Input + inputDelta,
					Type:     c.Type,
					Finished: c.Finished,
					// Keep provider replay data (e.g. Anthropic thinking blocks).
					ThoughtSignature: c.ThoughtSignature,
				}
				return
			}
		}
	}
}

func (m *Message) AddToolCall(tc ToolCall) {
	for i, part := range m.Parts {
		if c, ok := part.(ToolCall); ok {
			if c.ID == tc.ID {
				m.Parts[i] = tc
				return
			}
		}
	}
	m.Parts = append(m.Parts, tc)
}

func (m *Message) SetToolCalls(tc []ToolCall) {
	// remove any existing tool call part it could have multiple
	parts := make([]ContentPart, 0)
	for _, part := range m.Parts {
		if _, ok := part.(ToolCall); ok {
			continue
		}
		parts = append(parts, part)
	}
	m.Parts = parts
	for _, toolCall := range tc {
		m.Parts = append(m.Parts, toolCall)
	}
}

func (m *Message) AddToolResult(tr ToolResult) {
	m.Parts = append(m.Parts, tr)
}

func (m *Message) SetToolResults(tr []ToolResult) {
	for _, toolResult := range tr {
		m.Parts = append(m.Parts, toolResult)
	}
}

// AddFinishWithDetails is AddFinish plus provider text explaining the finish.
func (m *Message) AddFinishWithDetails(reason FinishReason, details string) {
	m.AddFinish(reason)
	for i, part := range m.Parts {
		if c, ok := part.(Finish); ok {
			c.Details = details
			m.Parts[i] = c
			return
		}
	}
}

func (m *Message) AddFinish(reason FinishReason) {
	// remove any existing finish part
	for i, part := range m.Parts {
		if _, ok := part.(Finish); ok {
			m.Parts = slices.Delete(m.Parts, i, i+1)
			break
		}
	}
	m.Parts = append(m.Parts, Finish{Reason: reason, Time: time.Now().Unix()})
}

func (m *Message) AddImageURL(url, detail string) {
	m.Parts = append(m.Parts, ImageURLContent{URL: url, Detail: detail})
}

func (m *Message) AddBinary(mimeType string, data []byte) {
	m.Parts = append(m.Parts, BinaryContent{MIMEType: mimeType, Data: data})
}
