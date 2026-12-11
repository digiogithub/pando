package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// foreignFieldAliases maps parameter names that models carry over from other
// harnesses to the canonical Pando parameter names. An alias is only applied
// when the tool schema declares the canonical field, does not declare the alias,
// and the call does not already carry the canonical field.
var foreignFieldAliases = map[string][]string{
	"file_path":  {"path", "filepath", "file", "filename", "filePath", "target_file", "file_name"},
	"path":       {"dir", "directory", "dir_path", "directory_path", "file_path", "target_directory"},
	"old_string": {"old_str", "oldString", "old_text", "old"},
	"new_string": {"new_str", "newString", "new_text", "new"},
	"command":    {"cmd", "script", "shell_command"},
	"patch_text": {"patch", "input", "diff"},
	"pattern":    {"query", "regex", "glob_pattern", "search"},
	"content":    {"contents", "text", "file_text", "file_content"},
	"offset":     {"start_line", "line_offset"},
	"limit":      {"line_limit", "max_lines"},
	"head_limit": {"max_results", "limit"},
	"cache_id":   {"id", "cacheId"},
}

// RepairToolInput validates rawArgs against the tool's parameter schema and, when
// they do not validate, applies conservative coercions: stringified JSON values,
// numeric and boolean strings, null placeholders for optional fields, a single
// value where the schema wants an array, and foreign field aliases.
//
// It returns the (possibly rewritten) JSON, a short note describing the correct
// call form when something was repaired (empty when the input was already valid),
// and an error when the input cannot be repaired. The error carries a summary of
// the expected schema so the model can correct the call.
func RepairToolInput(info ToolInfo, rawArgs string) (fixed string, note string, err error) {
	normalized, nerr := NormalizeJSONInput(rawArgs)
	if nerr != nil {
		return rawArgs, "", fmt.Errorf("tool input is not valid JSON: %v. %s", nerr, SchemaSummary(info))
	}
	var obj map[string]any
	if jerr := json.Unmarshal([]byte(normalized), &obj); jerr != nil || obj == nil {
		// A stringified object ("{\"a\":1}" encoded as a JSON string).
		var s string
		if json.Unmarshal([]byte(normalized), &s) == nil {
			if inner, ierr := NormalizeJSONInput(s); ierr == nil && json.Unmarshal([]byte(inner), &obj) == nil && obj != nil {
				goto repair
			}
		}
		return rawArgs, "", fmt.Errorf("tool input must be a JSON object. %s", SchemaSummary(info))
	}
repair:
	// Omitted required strings that the tool documents as "leave empty".
	if fillOmittedEmpty(info, obj) {
		if b, merr := json.Marshal(obj); merr == nil {
			normalized = string(b)
		}
	}
	// Nothing to validate against: pass through.
	if len(info.Parameters) == 0 {
		return normalized, "", nil
	}
	if len(validateAgainstSchema(info, obj)) == 0 {
		return normalized, "", nil
	}

	var changes []string
	// 1. Foreign field aliases.
	for canonical, aliases := range foreignFieldAliases {
		if _, ok := info.Parameters[canonical]; !ok {
			continue
		}
		if _, present := obj[canonical]; present {
			continue
		}
		for _, alias := range aliases {
			if _, declared := info.Parameters[alias]; declared {
				continue
			}
			if v, ok := obj[alias]; ok {
				obj[canonical] = v
				delete(obj, alias)
				changes = append(changes, fmt.Sprintf("renamed %q to %q", alias, canonical))
				break
			}
		}
	}
	// 2. Per-field coercions.
	for name, raw := range obj {
		prop, declared := info.Parameters[name].(map[string]any)
		if !declared {
			continue
		}
		if raw == nil {
			if !isRequired(info, name) {
				delete(obj, name)
				changes = append(changes, fmt.Sprintf("dropped null %q", name))
			}
			continue
		}
		if v, what, ok := coerceValue(raw, prop); ok {
			obj[name] = v
			changes = append(changes, fmt.Sprintf("%q: %s", name, what))
		}
	}

	if problems := validateAgainstSchema(info, obj); len(problems) > 0 {
		return rawArgs, "", fmt.Errorf("invalid tool input: %s. %s", strings.Join(problems, "; "), SchemaSummary(info))
	}
	out, merr := json.Marshal(obj)
	if merr != nil {
		return rawArgs, "", merr
	}
	sort.Strings(changes)
	note = fmt.Sprintf("Note: the arguments were auto-corrected (%s). Call %s as: %s",
		strings.Join(changes, "; "), info.Name, SchemaSummary(info))
	return string(out), note, nil
}

// emptyableRequired lists, per tool, the required string parameters whose
// documented "leave empty" semantics make an omitted value equivalent to "".
// edit: empty old_string creates a file, empty new_string deletes the match.
var emptyableRequired = map[string][]string{
	"edit": {"old_string", "new_string"},
}

// fillOmittedEmpty sets "" for omitted emptyable required strings, unless a
// foreign alias of the field is present (the alias step renames it later). It
// reports whether obj changed. Calls that already carry the fields are untouched.
func fillOmittedEmpty(info ToolInfo, obj map[string]any) bool {
	changed := false
	for _, name := range emptyableRequired[info.Name] {
		if _, declared := info.Parameters[name]; !declared {
			continue
		}
		if _, present := obj[name]; present {
			continue
		}
		aliased := false
		for _, alias := range foreignFieldAliases[name] {
			if _, declaredAlias := info.Parameters[alias]; declaredAlias {
				continue
			}
			if _, ok := obj[alias]; ok {
				aliased = true
				break
			}
		}
		if aliased {
			continue
		}
		obj[name] = ""
		changed = true
	}
	return changed
}

func isRequired(info ToolInfo, name string) bool {
	for _, r := range info.Required {
		if r == name {
			return true
		}
	}
	return false
}

func schemaTypes(prop map[string]any) []string {
	switch t := prop["type"].(type) {
	case string:
		return []string{t}
	case []string:
		return t
	case []any:
		var out []string
		for _, v := range t {
			if s, ok := v.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func valueMatchesType(v any, typ string) bool {
	switch typ {
	case "string":
		_, ok := v.(string)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "number":
		_, ok := v.(float64)
		return ok
	case "integer":
		f, ok := v.(float64)
		return ok && f == math.Trunc(f)
	case "array":
		_, ok := v.([]any)
		return ok
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "null":
		return v == nil
	}
	return true
}

// validateAgainstSchema returns human readable problems; empty means valid.
func validateAgainstSchema(info ToolInfo, obj map[string]any) []string {
	var problems []string
	for _, r := range info.Required {
		if v, ok := obj[r]; !ok || v == nil {
			problems = append(problems, fmt.Sprintf("missing required field %q", r))
		}
	}
	names := make([]string, 0, len(obj))
	for k := range obj {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		prop, ok := info.Parameters[name].(map[string]any)
		if !ok {
			continue
		}
		v := obj[name]
		if v == nil {
			if isRequired(info, name) {
				continue // reported as missing
			}
			problems = append(problems, fmt.Sprintf("field %q is null", name))
			continue
		}
		types := schemaTypes(prop)
		if len(types) == 0 {
			continue
		}
		matched := false
		for _, t := range types {
			if valueMatchesType(v, t) {
				matched = true
				break
			}
		}
		if !matched {
			problems = append(problems, fmt.Sprintf("field %q must be %s", name, strings.Join(types, " or ")))
		}
	}
	return problems
}

func coerceValue(v any, prop map[string]any) (any, string, bool) {
	types := schemaTypes(prop)
	if len(types) == 0 {
		return nil, "", false
	}
	for _, t := range types {
		if valueMatchesType(v, t) {
			return nil, "", false
		}
	}
	for _, t := range types {
		switch t {
		case "integer", "number":
			if s, ok := v.(string); ok {
				f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
				if err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && (t == "number" || f == math.Trunc(f)) {
					return f, "converted string to " + t, true
				}
			}
			if f, ok := v.(float64); ok && t == "integer" {
				return math.Round(f), "rounded to integer", true
			}
		case "boolean":
			if s, ok := v.(string); ok {
				switch strings.ToLower(strings.TrimSpace(s)) {
				case "true":
					return true, "converted string to boolean", true
				case "false":
					return false, "converted string to boolean", true
				}
			}
		case "array", "object":
			if s, ok := v.(string); ok {
				var decoded any
				if json.Unmarshal([]byte(strings.TrimSpace(s)), &decoded) == nil && valueMatchesType(decoded, t) {
					return decoded, "decoded stringified JSON " + t, true
				}
			}
			if t == "array" {
				return []any{v}, "wrapped single value in an array", true
			}
		case "string":
			switch x := v.(type) {
			case float64, bool:
				return fmt.Sprint(x), "converted value to string", true
			}
		}
	}
	return nil, "", false
}

// SchemaSummary renders a one-line description of a tool's parameters, e.g.
// `edit(file_path: string (required), old_string: string, ...)`.
func SchemaSummary(info ToolInfo) string {
	names := make([]string, 0, len(info.Parameters))
	for n := range info.Parameters {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		ri, rj := isRequired(info, names[i]), isRequired(info, names[j])
		if ri != rj {
			return ri
		}
		return names[i] < names[j]
	})
	parts := make([]string, 0, len(names))
	for _, n := range names {
		typ := "any"
		if prop, ok := info.Parameters[n].(map[string]any); ok {
			if ts := schemaTypes(prop); len(ts) > 0 {
				typ = strings.Join(ts, "|")
			}
		}
		p := n + ": " + typ
		if isRequired(info, n) {
			p += " (required)"
		}
		parts = append(parts, p)
	}
	return fmt.Sprintf("Expected schema: %s(%s)", info.Name, strings.Join(parts, ", "))
}

// RunWithRepair runs tool with call, repairing the arguments against the tool's
// schema first. A repaired call executes and the correction note is appended to
// the result so the model learns the right form. An unrepairable call returns an
// error result describing the expected schema instead of running the tool.
// Tools without a declared schema run unchanged.
func RunWithRepair(ctx context.Context, tool BaseTool, call ToolCall) (ToolResponse, error) {
	info := tool.Info()
	if len(info.Parameters) == 0 {
		return tool.Run(ctx, call)
	}
	fixed, note, err := RepairToolInput(info, call.Input)
	if err != nil {
		return NewTextErrorResponse(err.Error()), nil
	}
	call.Input = fixed
	resp, runErr := tool.Run(ctx, call)
	if note != "" && runErr == nil && resp.Type != ToolResponseTypeImage {
		if resp.Content != "" {
			resp.Content += "\n\n"
		}
		resp.Content += note
	}
	return resp, runErr
}
