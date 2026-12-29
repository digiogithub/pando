package llmproxy

import (
	"encoding/json"
	"fmt"

	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
)

// OpenAI request types

type openAIChatMessage struct {
	Role       string           `json:"role,omitempty"`
	Content    interface{}      `json:"content,omitempty"` // string or array of parts
	ToolCallID string           `json:"tool_call_id,omitempty"`
	ToolCalls  []openAIToolCall `json:"tool_calls,omitempty"`
	Name       string           `json:"name,omitempty"`
}

type openAIToolCall struct {
	ID       string             `json:"id"`
	Type     string             `json:"type"`
	Function openAIFunctionCall `json:"function"`
}

type openAIFunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type openAIChatRequest struct {
	Model       string              `json:"model"`
	Messages    []openAIChatMessage `json:"messages"`
	Stream      bool                `json:"stream"`
	MaxTokens   *int64              `json:"max_tokens,omitempty"`
	Temperature *float64            `json:"temperature,omitempty"`
	Tools       []openAIToolDef     `json:"tools,omitempty"`
}

type openAIToolDef struct {
	Type     string            `json:"type"`
	Function openAIFunctionDef `json:"function"`
}

type openAIFunctionDef struct {
	Name        string      `json:"name"`
	Description string      `json:"description,omitempty"`
	Parameters  interface{} `json:"parameters,omitempty"`
}

// openAIToolsToBaseTools converts OpenAI tool definitions into proxy tools that
// can be advertised to the upstream provider.
func openAIToolsToBaseTools(defs []openAIToolDef) []tools.BaseTool {
	if len(defs) == 0 {
		return nil
	}
	result := make([]tools.BaseTool, 0, len(defs))
	for _, d := range defs {
		if d.Function.Name == "" {
			continue
		}
		result = append(result, schemaToProxyTool(d.Function.Name, d.Function.Description, d.Function.Parameters))
	}
	return result
}

// openAIFinishReason maps an internal finish reason to an OpenAI finish_reason.
func openAIFinishReason(reason message.FinishReason, hasToolCalls bool) string {
	switch reason {
	case message.FinishReasonToolUse:
		return "tool_calls"
	case message.FinishReasonMaxTokens:
		return "length"
	case message.FinishReasonEndTurn:
		return "stop"
	case message.FinishReasonRefusal:
		return "content_filter"
	}
	if hasToolCalls {
		return "tool_calls"
	}
	return "stop"
}

// toolCallsToOpenAI converts internal tool calls into OpenAI tool_call objects.
func toolCallsToOpenAI(calls []message.ToolCall) []openAIToolCall {
	if len(calls) == 0 {
		return nil
	}
	result := make([]openAIToolCall, 0, len(calls))
	for _, c := range calls {
		result = append(result, openAIToolCall{
			ID:   c.ID,
			Type: "function",
			Function: openAIFunctionCall{
				Name:      c.Name,
				Arguments: c.Input,
			},
		})
	}
	return result
}

// extractContentString extracts the text content from an openAIChatMessage's Content field.
// Content can be a string or an array of content parts.
func extractContentString(content interface{}) string {
	if content == nil {
		return ""
	}
	switch v := content.(type) {
	case string:
		return v
	case []interface{}:
		var result string
		for _, item := range v {
			if m, ok := item.(map[string]interface{}); ok {
				if typ, ok := m["type"].(string); ok && typ == "text" {
					if text, ok := m["text"].(string); ok {
						result += text
					}
				}
			}
		}
		return result
	}
	// Try JSON marshal/unmarshal for edge cases
	if b, err := json.Marshal(content); err == nil {
		var s string
		if err := json.Unmarshal(b, &s); err == nil {
			return s
		}
	}
	return fmt.Sprintf("%v", content)
}

// extractSystemMessage finds the first "system" role message and returns its content string.
func extractSystemMessage(oaiMsgs []openAIChatMessage) string {
	for _, msg := range oaiMsgs {
		if msg.Role == "system" {
			return extractContentString(msg.Content)
		}
	}
	return ""
}

// openAIMessagesToInternal converts a slice of OpenAI messages to internal message.Message types.
// System messages are skipped (they are handled separately via extractSystemMessage).
func openAIMessagesToInternal(oaiMsgs []openAIChatMessage) []message.Message {
	var result []message.Message

	for _, oaiMsg := range oaiMsgs {
		switch oaiMsg.Role {
		case "system":
			// Skip - handled separately as system message
			continue
		case "user":
			msg := message.Message{
				Role:  message.User,
				Parts: extractParts(oaiMsg.Content),
			}
			result = append(result, msg)
		case "assistant":
			var parts []message.ContentPart

			// Add text content from content field
			contentParts := extractParts(oaiMsg.Content)
			parts = append(parts, contentParts...)

			// Add tool calls if present
			for _, tc := range oaiMsg.ToolCalls {
				parts = append(parts, message.ToolCall{
					ID:    tc.ID,
					Name:  tc.Function.Name,
					Input: tc.Function.Arguments,
					Type:  tc.Type,
				})
			}

			msg := message.Message{
				Role:  message.Assistant,
				Parts: parts,
			}
			result = append(result, msg)
		case "tool":
			content := extractContentString(oaiMsg.Content)
			msg := message.Message{
				Role: message.Tool,
				Parts: []message.ContentPart{
					message.ToolResult{
						ToolCallID: oaiMsg.ToolCallID,
						Content:    content,
					},
				},
			}
			result = append(result, msg)
		}
	}

	return result
}

// extractParts converts an OpenAI content value (string or array) into internal ContentPart slice.
func extractParts(content interface{}) []message.ContentPart {
	if content == nil {
		return nil
	}

	switch v := content.(type) {
	case string:
		if v == "" {
			return nil
		}
		return []message.ContentPart{message.TextContent{Text: v}}
	case []interface{}:
		var parts []message.ContentPart
		for _, item := range v {
			m, ok := item.(map[string]interface{})
			if !ok {
				continue
			}
			typ, _ := m["type"].(string)
			switch typ {
			case "text":
				text, _ := m["text"].(string)
				parts = appendText(parts, text)
			case "image_url":
				if urlObj, ok := m["image_url"].(map[string]interface{}); ok {
					url, _ := urlObj["url"].(string)
					detail, _ := urlObj["detail"].(string)
					if url != "" {
						parts = append(parts, message.ImageURLContent{URL: url, Detail: detail})
					}
				}
			}
		}
		return parts
	}

	// Fallback: try to treat as string
	return []message.ContentPart{message.TextContent{Text: fmt.Sprintf("%v", content)}}
}

// appendText adds text to parts, merging it into the existing text part.
// Providers read a message's text through Message.Content(), which returns
// only the first text part, so clients that split a turn into several text
// blocks (Claude Code puts system reminders before the prompt) would lose all
// but the first.
func appendText(parts []message.ContentPart, text string) []message.ContentPart {
	if text == "" {
		return parts
	}
	for i, p := range parts {
		if tc, ok := p.(message.TextContent); ok {
			parts[i] = message.TextContent{Text: tc.Text + "\n\n" + text}
			return parts
		}
	}
	return append(parts, message.TextContent{Text: text})
}
