package history

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// rendered is the plain-text view of one message's parts.
type rendered struct {
	text  string // visible text
	tools string // tool calls (name + input) and tool results
	full  string // everything, in part order, for Read
}

type partWrapper struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

// renderParts decodes the messages.parts JSON column. Reasoning, binary and
// finish parts are not rendered. Undecodable input yields an empty rendering.
func renderParts(partsJSON string) rendered {
	var wrapped []partWrapper
	if err := json.Unmarshal([]byte(partsJSON), &wrapped); err != nil {
		return rendered{}
	}
	var text, tools, full []string
	for _, p := range wrapped {
		switch p.Type {
		case "text":
			var d struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(p.Data, &d) == nil && strings.TrimSpace(d.Text) != "" {
				text = append(text, d.Text)
				full = append(full, d.Text)
			}
		case "tool_call":
			var d struct {
				Name  string `json:"name"`
				Input string `json:"input"`
			}
			if json.Unmarshal(p.Data, &d) == nil {
				s := d.Name + " " + d.Input
				tools = append(tools, s)
				full = append(full, "[tool call] "+d.Name+" "+d.Input)
			}
		case "tool_result":
			var d struct {
				Name    string `json:"name"`
				Content string `json:"content"`
				IsError bool   `json:"is_error"`
			}
			if json.Unmarshal(p.Data, &d) == nil {
				tools = append(tools, d.Name+" "+d.Content)
				label := "[tool result] "
				if d.IsError {
					label = "[tool error] "
				}
				full = append(full, label+d.Name+": "+d.Content)
			}
		}
	}
	return rendered{
		text:  capBytes(strings.Join(text, "\n"), maxIndexedBytes),
		tools: capBytes(strings.Join(tools, "\n"), maxIndexedBytes),
		full:  strings.Join(full, "\n"),
	}
}

// capBytes truncates s to at most n bytes on a rune boundary.
func capBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// capRunes truncates s to at most n runes and reports whether it cut.
func capRunes(s string, n int) (string, bool) {
	if utf8.RuneCountInString(s) <= n {
		return s, false
	}
	r := []rune(s)
	return string(r[:n]), true
}
