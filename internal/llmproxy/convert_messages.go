package llmproxy

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
)

// anthropicSystemString flattens the Anthropic "system" field, which may be a
// plain string or an array of text content blocks, into a single string.
func anthropicSystemString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var blocks []anthropicContentBlock
	if err := json.Unmarshal(raw, &blocks); err == nil {
		var b strings.Builder
		for _, blk := range blocks {
			if blk.Type == "text" {
				b.WriteString(blk.Text)
			}
		}
		return b.String()
	}
	return ""
}

// anthropicToolsToBaseTools converts Anthropic tool definitions into proxy tools.
func anthropicToolsToBaseTools(defs []anthropicToolDef) []tools.BaseTool {
	if len(defs) == 0 {
		return nil
	}
	result := make([]tools.BaseTool, 0, len(defs))
	for _, d := range defs {
		if d.Name == "" {
			continue
		}
		result = append(result, schemaToProxyTool(d.Name, d.Description, d.InputSchema))
	}
	return result
}

// anthropicMessagesToInternal converts Anthropic input messages into internal
// message.Message values. Anthropic carries tool results inside user turns; we
// split those out into Tool-role messages as the providers expect.
func anthropicMessagesToInternal(msgs []anthropicInputMessage) []message.Message {
	var result []message.Message

	for _, m := range msgs {
		blocks := parseAnthropicContent(m.Content)

		switch m.Role {
		case "assistant":
			var parts []message.ContentPart
			for _, blk := range blocks {
				switch blk.Type {
				case "text":
					parts = appendText(parts, blk.Text)
				case "tool_use":
					parts = append(parts, message.ToolCall{
						ID:    blk.ID,
						Name:  blk.Name,
						Input: string(blk.Input),
						Type:  "function",
					})
				}
			}
			if len(parts) > 0 {
				result = append(result, message.Message{Role: message.Assistant, Parts: parts})
			}
		case "user":
			var userParts []message.ContentPart
			var toolParts []message.ContentPart
			for _, blk := range blocks {
				switch blk.Type {
				case "text":
					userParts = appendText(userParts, blk.Text)
				case "image":
					if img, ok := anthropicImagePart(blk.Source); ok {
						userParts = append(userParts, img)
					}
				case "document":
					if blk.Source != nil && blk.Source.Type == "text" && blk.Source.Data != "" {
						userParts = appendText(userParts, blk.Source.Data)
					}
				case "tool_result":
					toolParts = append(toolParts, message.ToolResult{
						ToolCallID: blk.ToolUseID,
						Content:    anthropicToolResultContent(blk.Content),
						IsError:    blk.IsError,
						Images:     anthropicToolResultImages(blk.Content),
					})
				}
			}
			// Tool results form their own Tool-role message and must precede the
			// user's follow-up text in the conversation.
			if len(toolParts) > 0 {
				result = append(result, message.Message{Role: message.Tool, Parts: toolParts})
			}
			if len(userParts) > 0 {
				result = append(result, message.Message{Role: message.User, Parts: userParts})
			}
		}
	}

	return result
}

// parseAnthropicContent decodes a message content field that may be a plain
// string or an array of content blocks.
func parseAnthropicContent(raw json.RawMessage) []anthropicContentBlock {
	if len(raw) == 0 {
		return nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if s == "" {
			return nil
		}
		return []anthropicContentBlock{{Type: "text", Text: s}}
	}
	var blocks []anthropicContentBlock
	if err := json.Unmarshal(raw, &blocks); err == nil {
		return blocks
	}
	return nil
}

// anthropicToolResultContent flattens a tool_result "content" value (string or
// array of text blocks) into a plain string.
func anthropicToolResultContent(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var blocks []anthropicContentBlock
	if err := json.Unmarshal(raw, &blocks); err == nil {
		var b strings.Builder
		images := 0
		for _, blk := range blocks {
			switch blk.Type {
			case "text":
				if b.Len() > 0 {
					b.WriteString("\n")
				}
				b.WriteString(blk.Text)
			case "image":
				images++
			}
		}
		if b.Len() == 0 && images > 0 {
			return fmt.Sprintf("[%d image(s) attached]", images)
		}
		return b.String()
	}
	return string(raw)
}

// anthropicImagePart converts an image source into an internal image part.
func anthropicImagePart(src *anthropicImageSource) (message.ImageURLContent, bool) {
	if src == nil {
		return message.ImageURLContent{}, false
	}
	if src.Type == "url" && src.URL != "" {
		return message.ImageURLContent{URL: src.URL}, true
	}
	if src.Data != "" {
		return message.ImageURLContent{URL: "data:" + src.MediaType + ";base64," + src.Data}, true
	}
	return message.ImageURLContent{}, false
}

// anthropicToolResultImages extracts base64 image blocks from a tool_result
// content array so vision-capable providers receive them as real images.
func anthropicToolResultImages(raw json.RawMessage) []message.BinaryContent {
	var blocks []anthropicContentBlock
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	var images []message.BinaryContent
	for _, blk := range blocks {
		if blk.Type != "image" || blk.Source == nil || blk.Source.Type != "base64" || blk.Source.Data == "" {
			continue
		}
		data, err := base64.StdEncoding.DecodeString(blk.Source.Data)
		if err != nil {
			continue
		}
		images = append(images, message.BinaryContent{MIMEType: blk.Source.MediaType, Data: data})
	}
	return images
}

// anthropicInlineSystem collects text from role "system" entries some clients
// put inside the messages array; anthropicMessagesToInternal skips them.
func anthropicInlineSystem(msgs []anthropicInputMessage) string {
	var parts []string
	for _, m := range msgs {
		if m.Role != "system" {
			continue
		}
		for _, blk := range parseAnthropicContent(m.Content) {
			if blk.Type == "text" && blk.Text != "" {
				parts = append(parts, blk.Text)
			}
		}
	}
	return strings.Join(parts, "\n\n")
}

// joinSystem concatenates non-empty system prompt fragments.
func joinSystem(parts ...string) string {
	var kept []string
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, "\n\n")
}

// applyToolChoice narrows the tool list to honour tool_choice where the
// translated providers allow it: "none" removes every tool and {"type":"tool"}
// keeps only the named one. "auto" and "any" leave the list unchanged, since
// providers cannot be forced to call a tool through this path.
func applyToolChoice(defs []anthropicToolDef, raw json.RawMessage) []anthropicToolDef {
	if len(raw) == 0 || len(defs) == 0 {
		return defs
	}
	var choice struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &choice) != nil {
		return defs
	}
	switch choice.Type {
	case "none":
		return nil
	case "tool":
		for _, d := range defs {
			if d.Name == choice.Name {
				return []anthropicToolDef{d}
			}
		}
	}
	return defs
}

// thinkingRequested reports whether the request enables extended thinking
// ({"type":"enabled"} or {"type":"adaptive"}).
func thinkingRequested(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var t struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &t) != nil {
		return false
	}
	return t.Type == "enabled" || t.Type == "adaptive"
}

// cleanStopSequences drops empty stop sequences.
func cleanStopSequences(in []string) []string {
	var out []string
	for _, s := range in {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// firstStop returns the byte offset of the earliest stop sequence in text and
// the sequence itself, or -1 when none occurs.
func firstStop(text string, stops []string) (int, string) {
	best, seq := -1, ""
	for _, s := range stops {
		if i := strings.Index(text, s); i >= 0 && (best < 0 || i < best) {
			best, seq = i, s
		}
	}
	return best, seq
}

// toolInputJSON normalizes a tool-call argument string into a JSON object value
// suitable for the Anthropic "input" field. Invalid/empty input becomes "{}".
func toolInputJSON(input string) json.RawMessage {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return json.RawMessage("{}")
	}
	if json.Valid([]byte(trimmed)) {
		return json.RawMessage(trimmed)
	}
	return json.RawMessage("{}")
}

// requestedEffort maps the reasoning a Messages request asks for to a
// reasoning effort valid for model: output_config.effort when set (adaptive
// thinking), else the thinking budget (enabled: under 4k tokens low, under
// 16k medium, larger high). It returns "" when the request disables or omits
// thinking or the model has no effort levels, so the provider keeps its
// default.
func requestedEffort(model models.Model, thinking, outputConfig json.RawMessage) string {
	if !model.CanReason && !model.SupportsReasoningEffort {
		return ""
	}
	var oc struct {
		Effort string `json:"effort"`
	}
	if len(outputConfig) > 0 && json.Unmarshal(outputConfig, &oc) == nil && oc.Effort != "" {
		if e := closestEffort(model, strings.ToLower(oc.Effort)); e != "" {
			return e
		}
	}
	var t struct {
		Type         string `json:"type"`
		BudgetTokens int64  `json:"budget_tokens"`
	}
	if len(thinking) == 0 || json.Unmarshal(thinking, &t) != nil || t.Type != "enabled" || t.BudgetTokens <= 0 {
		return ""
	}
	switch {
	case t.BudgetTokens < 4096:
		return closestEffort(model, "low")
	case t.BudgetTokens < 16384:
		return closestEffort(model, "medium")
	default:
		return closestEffort(model, "high")
	}
}

// closestEffort returns want when the model accepts it, else the nearest
// lower level it accepts ("max" falls back to "xhigh", then "high"...).
func closestEffort(model models.Model, want string) string {
	ladder := []string{"minimal", "low", "medium", "high", "xhigh", "max"}
	idx := -1
	for i, e := range ladder {
		if e == want {
			idx = i
		}
	}
	if idx < 0 {
		return models.NormalizeReasoningEffort(model, want)
	}
	for i := idx; i >= 0; i-- {
		if e := models.NormalizeReasoningEffort(model, ladder[i]); e != "" {
			return e
		}
	}
	return ""
}

// reasoningEffortOptions carries effort to the translated provider, mirroring
// the agent layer: OpenAI/local and Copilot get their own option, the rest
// go through provider.ReasoningEffortOptions.
func reasoningEffortOptions(model models.Model, effort string) []provider.ProviderClientOption {
	if effort == "" {
		return nil
	}
	switch model.Provider {
	case models.ProviderOpenAI, models.ProviderLocal:
		return []provider.ProviderClientOption{provider.WithOpenAIOptions(provider.WithReasoningEffort(effort))}
	case models.ProviderCopilot:
		return []provider.ProviderClientOption{provider.WithCopilotOptions(provider.WithCopilotReasoningEffort(effort))}
	case models.ProviderAnthropic:
		return []provider.ProviderClientOption{provider.WithAnthropicOptions(provider.WithAnthropicReasoningEffort(effort))}
	}
	return provider.ReasoningEffortOptions(model, effort)
}
