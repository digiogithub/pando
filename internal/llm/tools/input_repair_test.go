package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func repairInfo() ToolInfo {
	return ToolInfo{
		Name: "demo",
		Parameters: map[string]any{
			"file_path":  map[string]any{"type": "string"},
			"limit":      map[string]any{"type": "integer"},
			"flag":       map[string]any{"type": "boolean"},
			"items":      map[string]any{"type": "array"},
			"opts":       map[string]any{"type": "object"},
			"old_string": map[string]any{"type": "string"},
		},
		Required: []string{"file_path"},
	}
}

func TestRepairToolInputValidPassThrough(t *testing.T) {
	fixed, note, err := RepairToolInput(repairInfo(), `{"file_path":"a","limit":3}`)
	if err != nil || note != "" || fixed != `{"file_path":"a","limit":3}` {
		t.Fatalf("got %q %q %v", fixed, note, err)
	}
}

func TestRepairToolInputCoercions(t *testing.T) {
	in := `{"path":"a.go","limit":"20","flag":"true","items":"[1,2]","opts":"{\"x\":1}","old_str":"x"}`
	fixed, note, err := RepairToolInput(repairInfo(), in)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(fixed), &got); err != nil {
		t.Fatal(err)
	}
	if got["file_path"] != "a.go" || got["limit"] != float64(20) || got["flag"] != true || got["old_string"] != "x" {
		t.Fatalf("unexpected: %v", got)
	}
	if _, ok := got["items"].([]any); !ok {
		t.Fatalf("items not array: %v", got["items"])
	}
	if _, ok := got["opts"].(map[string]any); !ok {
		t.Fatalf("opts not object: %v", got["opts"])
	}
	if !strings.Contains(note, "auto-corrected") || !strings.Contains(note, "Expected schema: demo(") {
		t.Fatalf("note: %q", note)
	}
}

func TestRepairToolInputNullAndSingleValue(t *testing.T) {
	fixed, _, err := RepairToolInput(repairInfo(), `{"file_path":"a","limit":null,"items":"one"}`)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	_ = json.Unmarshal([]byte(fixed), &got)
	if _, ok := got["limit"]; ok {
		t.Fatal("null limit should be dropped")
	}
	if arr, ok := got["items"].([]any); !ok || len(arr) != 1 {
		t.Fatalf("items: %v", got["items"])
	}
}

func TestRepairToolInputUnrepairable(t *testing.T) {
	_, _, err := RepairToolInput(repairInfo(), `{"limit":"abc"}`)
	if err == nil || !strings.Contains(err.Error(), "Expected schema") || !strings.Contains(err.Error(), "file_path") {
		t.Fatalf("err: %v", err)
	}
	if _, _, err := RepairToolInput(repairInfo(), `[1,2]`); err == nil {
		t.Fatal("array input must fail")
	}
}

func TestRepairToolInputStringifiedObject(t *testing.T) {
	raw, _ := json.Marshal(`{"file_path":"a"}`)
	fixed, _, err := RepairToolInput(repairInfo(), string(raw))
	if err != nil || fixed == "" {
		t.Fatalf("%q %v", fixed, err)
	}
}

type stubTool struct{ got string }

func (s *stubTool) Info() ToolInfo { return repairInfo() }
func (s *stubTool) Run(_ context.Context, c ToolCall) (ToolResponse, error) {
	s.got = c.Input
	return NewTextResponse("ok"), nil
}

func TestRunWithRepairAppendsNote(t *testing.T) {
	st := &stubTool{}
	resp, err := RunWithRepair(context.Background(), st, ToolCall{Input: `{"path":"a","limit":"5"}`})
	if err != nil || !strings.HasPrefix(resp.Content, "ok") || !strings.Contains(resp.Content, "auto-corrected") {
		t.Fatalf("%q %v", resp.Content, err)
	}
	if !strings.Contains(st.got, `"file_path":"a"`) {
		t.Fatalf("tool got %s", st.got)
	}
	resp, _ = RunWithRepair(context.Background(), st, ToolCall{Input: `{}`})
	if !resp.IsError || !strings.Contains(resp.Content, "missing required") {
		t.Fatalf("%+v", resp)
	}
}

func editLikeInfo() ToolInfo {
	return ToolInfo{
		Name: "edit",
		Parameters: map[string]any{
			"file_path":  map[string]any{"type": "string"},
			"old_string": map[string]any{"type": "string"},
			"new_string": map[string]any{"type": "string"},
		},
		Required: []string{"file_path", "old_string", "new_string"},
	}
}

func TestRepairEditOmittedStringsMeanEmpty(t *testing.T) {
	// Creating a file: old_string omitted.
	fixed, note, err := RepairToolInput(editLikeInfo(), `{"file_path":"a.go","new_string":"x"}`)
	if err != nil || note != "" {
		t.Fatalf("omitted old_string: %q %q %v", fixed, note, err)
	}
	var got map[string]any
	_ = json.Unmarshal([]byte(fixed), &got)
	if v, ok := got["old_string"]; !ok || v != "" {
		t.Fatalf("old_string not filled: %s", fixed)
	}
	// Deleting content: new_string omitted.
	if _, _, err := RepairToolInput(editLikeInfo(), `{"file_path":"a.go","old_string":"x"}`); err != nil {
		t.Fatalf("omitted new_string rejected: %v", err)
	}
	// A foreign alias must still be renamed, not shadowed by an empty fill.
	fixed, _, err = RepairToolInput(editLikeInfo(), `{"file_path":"a.go","old_str":"a","new_str":"b"}`)
	if err != nil || !strings.Contains(fixed, `"old_string":"a"`) || !strings.Contains(fixed, `"new_string":"b"`) {
		t.Fatalf("alias shadowed: %q %v", fixed, err)
	}
	// file_path stays required.
	if _, _, err := RepairToolInput(editLikeInfo(), `{"new_string":"x"}`); err == nil {
		t.Fatal("missing file_path must still fail")
	}
	// Other tools keep strict required semantics.
	info := editLikeInfo()
	info.Name = "other"
	if _, _, err := RepairToolInput(info, `{"file_path":"a.go"}`); err == nil {
		t.Fatal("non-edit tool must still require old_string")
	}
}

func TestRepairDoesNotAliasTimeoutUnits(t *testing.T) {
	info := ToolInfo{
		Name:       "bash",
		Parameters: map[string]any{"command": map[string]any{"type": "string"}, "timeout": map[string]any{"type": "integer"}},
		Required:   []string{"command"},
	}
	fixed, _, err := RepairToolInput(info, `{"command":"ls","timeout_seconds":5,"limit":"x"}`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fixed, `"timeout":`) {
		t.Fatalf("timeout_seconds must not be aliased to timeout (unit mismatch): %s", fixed)
	}
}
