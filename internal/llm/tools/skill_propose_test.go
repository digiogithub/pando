package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

type fakeProposer struct{ got *SkillProposeRequest }

func (f *fakeProposer) ProposeSkill(_ context.Context, req SkillProposeRequest) (string, string, error) {
	f.got = &req
	return "new_skill-demo-1234", "diff", nil
}

func runPropose(t *testing.T, tool BaseTool, ctx context.Context, in map[string]any) ToolResponse {
	t.Helper()
	raw, _ := json.Marshal(in)
	resp, err := tool.Run(ctx, ToolCall{Name: SkillProposeToolName, Input: string(raw)})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestSkillProposeTool(t *testing.T) {
	f := &fakeProposer{}
	tool := NewSkillProposeTool(f)
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "sess-1")

	resp := runPropose(t, tool, ctx, map[string]any{"kind": "new_skill", "name": "demo", "description": "d", "body": "b", "rationale": "r"})
	if resp.IsError || !strings.Contains(resp.Content, "pending") || f.got == nil || f.got.SessionID != "sess-1" {
		t.Fatalf("resp = %+v got = %+v", resp, f.got)
	}
	f.got = nil
	for _, in := range []map[string]any{
		{"kind": "new_skill", "name": "demo", "rationale": "r"},
		{"kind": "patch", "rationale": "r"},
		{"kind": "other", "rationale": "r"},
	} {
		if resp := runPropose(t, tool, ctx, in); !resp.IsError {
			t.Fatalf("expected error for %v", in)
		}
	}
	if f.got != nil {
		t.Fatal("invalid input must not reach the proposer")
	}
}
