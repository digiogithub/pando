package provider

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/digiogithub/pando/internal/message"
)

// Text tool-call fallback.
//
// Small local models sometimes print a tool call as text instead of using the
// native tool-call channel, typically in the Hermes / Qwen format:
//
//	<tool_call>
//	{"name": "view", "arguments": {"file_path": "main.go"}}
//	</tool_call>
//
// ParseTextToolCalls recovers those calls. It is only applied by the compact
// profile wrapper (compact_profile.go), and only when the response carried no
// native tool call.

var textToolCallRe = regexp.MustCompile(`(?s)<tool_call>\s*(.*?)\s*(?:</tool_call>|$)`)

// ParseTextToolCalls extracts <tool_call>{json}</tool_call> blocks from
// content. Only calls naming a tool in allowed are returned (nil allowed
// accepts any name); arguments may be an object or a JSON-encoded string. It
// returns the calls and the content with the recovered blocks removed. When
// no block parses, it returns nil and content unchanged.
func ParseTextToolCalls(content string, allowed map[string]bool) ([]message.ToolCall, string) {
	if !strings.Contains(content, "<tool_call>") {
		return nil, content
	}
	var calls []message.ToolCall
	remaining := textToolCallRe.ReplaceAllStringFunc(content, func(block string) string {
		m := textToolCallRe.FindStringSubmatch(block)
		if len(m) < 2 {
			return block
		}
		call, ok := parseTextToolCallJSON(m[1], allowed)
		if !ok {
			return block
		}
		calls = append(calls, call)
		return ""
	})
	if len(calls) == 0 {
		return nil, content
	}
	return calls, strings.TrimSpace(remaining)
}

func parseTextToolCallJSON(body string, allowed map[string]bool) (message.ToolCall, bool) {
	body = strings.TrimSpace(body)
	body = strings.TrimPrefix(body, "```json")
	body = strings.TrimPrefix(body, "```")
	body = strings.TrimSuffix(body, "```")
	body = strings.TrimSpace(body)

	var raw struct {
		Name       string          `json:"name"`
		Arguments  json.RawMessage `json:"arguments"`
		Parameters json.RawMessage `json:"parameters"`
	}
	if err := json.Unmarshal([]byte(body), &raw); err != nil || raw.Name == "" {
		return message.ToolCall{}, false
	}
	if allowed != nil && !allowed[raw.Name] {
		return message.ToolCall{}, false
	}
	args := raw.Arguments
	if len(args) == 0 {
		args = raw.Parameters
	}
	input := "{}"
	if len(args) > 0 && string(args) != "null" {
		var asString string
		if json.Unmarshal(args, &asString) == nil {
			// Arguments encoded as a JSON string (OpenAI style).
			if !json.Valid([]byte(asString)) {
				return message.ToolCall{}, false
			}
			input = asString
		} else {
			var obj map[string]any
			if json.Unmarshal(args, &obj) != nil {
				return message.ToolCall{}, false
			}
			input = string(args)
		}
	}
	return message.ToolCall{
		ID:       textToolCallID(),
		Name:     raw.Name,
		Input:    input,
		Type:     "function",
		Finished: true,
	}, true
}

func textToolCallID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "call_text_" + hex.EncodeToString(b[:])
}
