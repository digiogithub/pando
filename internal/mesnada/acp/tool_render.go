package acp

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	acpsdk "github.com/madeindigio/acp-go-sdk"
)

// parseJSONInput attempts to decode a JSON string into a native map or slice.
// ACP clients expect rawInput to be a JSON object, not an encoded string.
// If decoding fails the original string is returned as-is.
func parseJSONInput(s string) interface{} {
	if s == "" {
		return map[string]interface{}{}
	}
	var v interface{}
	if err := json.Unmarshal([]byte(s), &v); err == nil {
		return v
	}
	return s
}

// parseRawInput parses input JSON for use as ACP rawInput fields.
// Unlike parseJSONInput, this function guarantees the result is always a JSON
// object (map) or array — never a plain string. ACP rawInput is typed as `any`
// in the SDK and serialized directly into the JSON-RPC payload. If the value
// is a Go string, json.Marshal will produce a JSON string literal (with escaped
// quotes), causing double-encoding that ACP clients like Zed display as garbled
// text with duplicated quote characters.
//
// When parsing fails (e.g. partial/truncated JSON during streaming), an empty
// map is returned so the field serializes cleanly as `{}`.
func parseRawInput(s string) interface{} {
	v := parseJSONInput(s)
	switch v.(type) {
	case map[string]interface{}, []interface{}:
		return v
	default:
		return map[string]interface{}{}
	}
}

// hasUsefulRawInput returns true when the parsed rawInput is a non-empty JSON
// object or a non-empty JSON array. This is used to decide whether a tool call
// has accumulated enough streamed input to emit an enriched StartToolCall.
func hasUsefulRawInput(rawInput interface{}) bool {
	switch v := rawInput.(type) {
	case map[string]interface{}:
		return len(v) > 0
	case []interface{}:
		return len(v) > 0
	default:
		return false
	}
}

// countLines counts the number of lines in a string.
func countLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

// buildRawOutput constructs a rawOutput object matching the opencode standard.
// When isError is true, uses "error" key instead of "output" key.
func buildRawOutput(content string, metadata string, isError bool) map[string]interface{} {
	key := "output"
	if isError {
		key = "error"
	}
	out := map[string]interface{}{key: content}
	if metadata != "" {
		var m interface{}
		if json.Unmarshal([]byte(metadata), &m) == nil {
			out["metadata"] = m
		} else {
			out["metadata"] = metadata
		}
	}
	return out
}

func toDisplayPath(path string, cwd string) string {
	if strings.TrimSpace(path) == "" {
		return path
	}
	if strings.TrimSpace(cwd) == "" {
		return path
	}
	resolvedCwd, err := filepath.Abs(cwd)
	if err != nil {
		return path
	}
	resolvedPath, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	rel, err := filepath.Rel(resolvedCwd, resolvedPath)
	if err != nil {
		return path
	}
	if rel == "." {
		return rel
	}
	if strings.HasPrefix(rel, "..") {
		return path
	}
	return rel
}

// mapToolKind maps a Pando tool name to the corresponding ACP ToolKind.
func mapToolKind(toolName string) acpsdk.ToolKind {
	switch strings.ToLower(toolName) {
	case "bash", "execute_command":
		return acpsdk.ToolKindExecute
	case "edit", "write", "multiedit", "patch":
		return acpsdk.ToolKindEdit
	case "read", "view", "ls":
		return acpsdk.ToolKindRead
	case "glob", "grep",
		"c7_resolve_library_id", "c7_get_library_docs":
		return acpsdk.ToolKindSearch
	case "web_search", "web_fetch", "fetch",
		"brave_search", "perplexity_search", "exa_search": // legacy web_search names
		return acpsdk.ToolKindFetch
	case "agent", "task", "todowrite":
		return acpsdk.ToolKindThink
	case "exitplanmode":
		return acpsdk.ToolKindSwitchMode
	default:
		if kind, ok := designToolKind(strings.ToLower(toolName)); ok {
			return kind
		}
		return acpsdk.ToolKindOther
	}
}

// designToolKind classifies the Design Studio tools.
//
// ACP has no "design" kind — the enum is fixed by the protocol and a client
// given an unknown value falls back to a generic icon at best. So each design
// tool is mapped to the protocol kind that matches what it actually does to the
// workspace: the ones that write files are edits, the ones that only look are
// reads. That is what makes Zed show the right icon and progress treatment.
func designToolKind(name string) (acpsdk.ToolKind, bool) {
	switch name {
	case "design_create", "design_patch", "design_export", "design_canvas", "design_system":
		return acpsdk.ToolKindEdit, true
	case "design_render", "design_screenshot", "design_inspect", "design_versions":
		return acpsdk.ToolKindRead, true
	case "design_present":
		return acpsdk.ToolKindFetch, true
	default:
		return "", false
	}
}

// designToolTitle gives the design tools a title naming the artifact, because
// "design_patch" repeated eight times in a tool list tells the user nothing
// about which of their artifacts is being changed.
func designToolTitle(name string, rawInput interface{}) (string, bool) {
	artifact := firstToolInputString(rawInput, "artifact_id", "artifact", "slug", "title")
	label := func(verb string) string {
		if artifact == "" {
			return verb
		}
		return verb + " " + artifact
	}
	switch name {
	case "design_create":
		return label("Design"), true
	case "design_patch":
		return label("Edit design"), true
	case "design_render":
		return label("Render design"), true
	case "design_screenshot":
		return label("Screenshot design"), true
	case "design_inspect":
		return label("Inspect design"), true
	case "design_versions":
		return label("Design versions of"), true
	case "design_export":
		if format := toolInputString(rawInput, "format"); format != "" {
			return label("Export " + strings.ToUpper(format) + " of"), true
		}
		return label("Export design"), true
	case "design_canvas":
		return label("Draw canvas for"), true
	case "design_system":
		return "Design system", true
	case "design_present":
		return label("Open design"), true
	default:
		return "", false
	}
}

func toolDisplayTitle(toolName string, rawInput interface{}, cwd string) string {
	name := strings.ToLower(toolName)
	switch name {
	case "bash", "execute_command":
		if m, ok := rawInput.(map[string]interface{}); ok {
			if command, ok := m["command"].(string); ok && strings.TrimSpace(command) != "" {
				if len(command) > 80 {
					command = command[:77] + "..."
				}
				return command
			}
		}
		if name == "execute_command" {
			return "Execute command"
		}
		return "Terminal"
	case "read", "view":
		if path := firstToolInputString(rawInput, "file_path", "path"); path != "" {
			displayPath := toDisplayPath(path, cwd)
			if limit := readRangeLabel(rawInput); limit != "" {
				return "Read " + displayPath + limit
			}
			return "Read " + displayPath
		}
		return "Read"
	case "write":
		if path := firstToolInputString(rawInput, "file_path", "path"); path != "" {
			return "Write " + toDisplayPath(path, cwd)
		}
		return "Write"
	case "edit", "multiedit", "patch":
		if path := firstToolInputString(rawInput, "file_path", "path"); path != "" {
			return "Edit " + toDisplayPath(path, cwd)
		}
		return "Edit"
	case "glob":
		path := toolInputString(rawInput, "path")
		pattern := toolInputString(rawInput, "pattern")
		displayPath := toDisplayPath(path, cwd)
		if path != "" && pattern != "" {
			return fmt.Sprintf("Find `%s` `%s`", displayPath, pattern)
		}
		if pattern != "" {
			return fmt.Sprintf("Find `%s`", pattern)
		}
		return "Find"
	case "grep":
		return grepDisplayTitle(rawInput, cwd)
	case "web_fetch", "fetch":
		if url := toolInputString(rawInput, "url"); url != "" {
			return "Fetch " + url
		}
		return "Fetch"
	case "web_search", "brave_search", "perplexity_search", "exa_search":
		if query := toolInputString(rawInput, "query"); query != "" {
			return fmt.Sprintf("%q", query)
		}
		return "WebSearch"
	case "todowrite":
		if todos := todoSummary(rawInput); todos != "" {
			return "Update TODOs: " + todos
		}
		return "Update TODOs"
	case "exitplanmode":
		return "Ready to code?"
	default:
		if title, ok := designToolTitle(name, rawInput); ok {
			return title
		}
		return toolName
	}
}

func readRangeLabel(rawInput interface{}) string {
	limit := toolInputInt(rawInput, "limit")
	offset := toolInputInt(rawInput, "offset")
	if limit > 0 {
		start := offset
		if start <= 0 {
			start = 1
		}
		return fmt.Sprintf(" (%d - %d)", start, start+limit-1)
	}
	if offset > 0 {
		return fmt.Sprintf(" (from line %d)", offset)
	}
	return ""
}

func grepDisplayTitle(rawInput interface{}, cwd string) string {
	parts := []string{"grep"}
	for _, key := range []string{"-i", "-n"} {
		if toolInputBool(rawInput, key) {
			parts = append(parts, key)
		}
	}
	for _, key := range []string{"-A", "-B", "-C"} {
		if v := toolInputInt(rawInput, key); v > 0 {
			parts = append(parts, key, fmt.Sprintf("%d", v))
		}
	}
	switch toolInputString(rawInput, "output_mode") {
	case "files_with_matches":
		parts = append(parts, "-l")
	case "count":
		parts = append(parts, "-c")
	}
	if headLimit := toolInputInt(rawInput, "head_limit"); headLimit > 0 {
		parts = append(parts, fmt.Sprintf("| head -%d", headLimit))
	}
	if glob := toolInputString(rawInput, "glob"); glob != "" {
		parts = append(parts, fmt.Sprintf("--include=%q", glob))
	}
	if include := toolInputString(rawInput, "include"); include != "" {
		parts = append(parts, fmt.Sprintf("--include=%q", include))
	}
	if fileType := toolInputString(rawInput, "type"); fileType != "" {
		parts = append(parts, "--type="+fileType)
	}
	if toolInputBool(rawInput, "multiline") {
		parts = append(parts, "-P")
	}
	if pattern := toolInputString(rawInput, "pattern"); pattern != "" {
		parts = append(parts, fmt.Sprintf("%q", pattern))
	}
	if path := toolInputString(rawInput, "path"); path != "" {
		parts = append(parts, toDisplayPath(path, cwd))
	}
	return strings.Join(parts, " ")
}

func todoSummary(rawInput interface{}) string {
	m, ok := rawInput.(map[string]interface{})
	if !ok {
		return ""
	}
	rawTodos, ok := m["todos"].([]interface{})
	if !ok || len(rawTodos) == 0 {
		return ""
	}
	parts := make([]string, 0, len(rawTodos))
	for _, rawTodo := range rawTodos {
		todo, ok := rawTodo.(map[string]interface{})
		if !ok {
			continue
		}
		if content, ok := todo["content"].(string); ok && strings.TrimSpace(content) != "" {
			parts = append(parts, content)
		}
	}
	return strings.Join(parts, ", ")
}

func toolCallContent(toolName string, rawInput interface{}) []acpsdk.ToolCallContent {
	switch strings.ToLower(toolName) {
	case "write":
		path := firstToolInputString(rawInput, "file_path", "path")
		content := toolInputString(rawInput, "content")
		if path != "" && content != "" {
			return []acpsdk.ToolCallContent{acpsdk.ToolDiffContent(path, content)}
		}
		if path != "" {
			return []acpsdk.ToolCallContent{acpsdk.ToolContent(acpsdk.TextBlock("Write " + path))}
		}
	case "edit", "multiedit", "patch":
		path := firstToolInputString(rawInput, "file_path", "path")
		oldString := toolInputString(rawInput, "old_string")
		newString := toolInputString(rawInput, "new_string")
		if path != "" && (oldString != "" || newString != "") {
			return []acpsdk.ToolCallContent{acpsdk.ToolDiffContent(path, newString, oldString)}
		}
		if path != "" {
			return []acpsdk.ToolCallContent{acpsdk.ToolContent(acpsdk.TextBlock("Edit " + path))}
		}
	case "bash", "execute_command":
		if description := toolInputString(rawInput, "description"); description != "" {
			return []acpsdk.ToolCallContent{acpsdk.ToolContent(acpsdk.TextBlock(description))}
		}
	case "agent", "task":
		if prompt := toolInputString(rawInput, "prompt"); prompt != "" {
			return []acpsdk.ToolCallContent{acpsdk.ToolContent(acpsdk.TextBlock(prompt))}
		}
	case "web_fetch", "fetch":
		if prompt := toolInputString(rawInput, "prompt"); prompt != "" {
			return []acpsdk.ToolCallContent{acpsdk.ToolContent(acpsdk.TextBlock(prompt))}
		}
	}
	return nil
}

func toolResultContent(toolName, content string, isError bool) []acpsdk.ToolCallContent {
	if strings.TrimSpace(content) == "" {
		return nil
	}

	if isError {
		return []acpsdk.ToolCallContent{acpsdk.ToolContent(acpsdk.TextBlock(
			"```\n" + content + "\n```",
		))}
	}

	// Format output by tool type to match claude-agent-acp behaviour.
	switch strings.ToLower(toolName) {
	case "read", "view":
		// Wrap file content in fenced code block (markdown escape).
		return []acpsdk.ToolCallContent{acpsdk.ToolContent(acpsdk.TextBlock(
			markdownEscapeCodeBlock(content),
		))}

	case "bash", "execute_command":
		// Bash output is handled separately via terminal_output _meta.
		// Return a console code block as fallback for clients that don't support terminals.
		trimmed := strings.TrimSpace(content)
		if trimmed == "" {
			return nil
		}
		return []acpsdk.ToolCallContent{acpsdk.ToolContent(acpsdk.TextBlock(
			"```console\n" + trimmed + "\n```",
		))}

	case "glob", "grep", "ls":
		// Search results: wrap in code block for readability.
		return []acpsdk.ToolCallContent{acpsdk.ToolContent(acpsdk.TextBlock(
			"```\n" + content + "\n```",
		))}

	default:
		return []acpsdk.ToolCallContent{acpsdk.ToolContent(acpsdk.TextBlock(content))}
	}
}

// markdownEscapeCodeBlock wraps text in a fenced code block, choosing a fence
// string that doesn't collide with any backtick sequences inside the text.
// This mirrors claude-agent-acp's markdownEscape() function.
func markdownEscapeCodeBlock(text string) string {
	fence := "```"
	for {
		if !strings.Contains(text, fence) {
			break
		}
		fence += "`"
	}
	suffix := ""
	if !strings.HasSuffix(text, "\n") {
		suffix = "\n"
	}
	return fence + "\n" + text + suffix + fence
}

func toolInputString(rawInput interface{}, key string) string {
	m, ok := rawInput.(map[string]interface{})
	if !ok {
		return ""
	}
	v, ok := m[key]
	if !ok {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return s
}

func firstToolInputString(rawInput interface{}, keys ...string) string {
	for _, key := range keys {
		if value := toolInputString(rawInput, key); strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func toolInputInt(rawInput interface{}, key string) int {
	m, ok := rawInput.(map[string]interface{})
	if !ok {
		return 0
	}
	v, ok := m[key]
	if !ok {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	default:
		return 0
	}
}

func toolInputBool(rawInput interface{}, key string) bool {
	m, ok := rawInput.(map[string]interface{})
	if !ok {
		return false
	}
	v, ok := m[key]
	if !ok {
		return false
	}
	b, ok := v.(bool)
	return ok && b
}

// toolLocationInput holds fields used to extract file/directory path from a tool
// call input for different tool types. Each field corresponds to the JSON key used
// by the respective tool.
type toolLocationInput struct {
	FilePath string `json:"file_path"` // edit, write, view, read
	Path     string `json:"path"`      // glob, grep, ls
}

// toLocations extracts file/directory locations from a tool call input JSON string.
// This mirrors opencode's toLocations() function and is used so ACP clients (VS Code,
// Zed, JetBrains) can show which files are being accessed while a tool runs.
func toLocations(toolName, inputJSON string) []acpsdk.ToolCallLocation {
	if inputJSON == "" {
		return nil
	}
	var inp toolLocationInput
	if err := json.Unmarshal([]byte(inputJSON), &inp); err != nil {
		return nil
	}

	switch toolName {
	case "edit", "write", "patch", "multiedit", "view", "read":
		if inp.FilePath != "" {
			return []acpsdk.ToolCallLocation{{Path: inp.FilePath}}
		}
	case "glob", "grep", "ls":
		if inp.Path != "" {
			return []acpsdk.ToolCallLocation{{Path: inp.Path}}
		}
	}
	return nil
}

// parseTodoWritePlan converts the JSON input of a TodoWrite tool call into a slice
// of ACP PlanEntry values. The input schema is:
//
//	{"todos": [{"content": "...", "status": "pending|in_progress|completed", "priority": "high|medium|low"}, ...]}
//
// Unknown status/priority values fall back to "pending" / "medium".
// When the input is truncated (streaming), it attempts to repair the JSON by
// closing open structures so that partially streamed plans can be displayed live.
func parseTodoWritePlan(inputJSON string) []acpsdk.PlanEntry {
	if inputJSON == "" {
		return nil
	}
	if entries := parseTodoWritePlanStrict(inputJSON); len(entries) > 0 {
		return entries
	}
	// Tolerant parsing: the provider is still streaming and the JSON is truncated.
	// Try common repair suffixes to close open structures.
	repairs := []string{
		"]}",      // array element complete, close array + object
		"}]}",     // mid-property in last element
		"\"}]}",   // mid-string value in last element
		"\"}}]}",  // mid-string nested in object
		"null}]}", // mid-value
	}
	for _, suffix := range repairs {
		if entries := parseTodoWritePlanStrict(inputJSON + suffix); len(entries) > 0 {
			// The last entry may have truncated content; only include it if
			// it has a non-empty content field.
			for len(entries) > 0 && strings.TrimSpace(entries[len(entries)-1].Content) == "" {
				entries = entries[:len(entries)-1]
			}
			if len(entries) > 0 {
				return entries
			}
		}
	}
	return nil
}

// parseTodoWritePlanStrict performs exact JSON parsing of a TodoWrite input.
func parseTodoWritePlanStrict(inputJSON string) []acpsdk.PlanEntry {
	var raw struct {
		Todos []struct {
			Content  string `json:"content"`
			Status   string `json:"status"`
			Priority string `json:"priority"`
		} `json:"todos"`
	}
	if err := json.Unmarshal([]byte(inputJSON), &raw); err != nil {
		return nil
	}
	if len(raw.Todos) == 0 {
		return nil
	}
	entries := make([]acpsdk.PlanEntry, 0, len(raw.Todos))
	for _, t := range raw.Todos {
		content := strings.TrimSpace(t.Content)
		if content == "" {
			continue
		}
		entries = append(entries, acpsdk.NewPlanEntry(
			content,
			acpsdk.ParsePlanEntryStatus(t.Status),
			acpsdk.ParsePlanEntryPriority(t.Priority),
		))
	}
	return entries
}
