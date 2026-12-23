package tools

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

type fakeSkillLoader struct {
	bodies    map[string]string
	disabled  map[string]bool
	resources map[string]string
}

func (f *fakeSkillLoader) Exists(n string) bool { _, ok := f.bodies[n]; return ok }
func (f *fakeSkillLoader) ModelInvocable(n string) bool {
	_, ok := f.bodies[n]
	return ok && !f.disabled[n]
}
func (f *fakeSkillLoader) ModelInvocableNames() []string {
	var out []string
	for n := range f.bodies {
		if !f.disabled[n] {
			out = append(out, n)
		}
	}
	return out
}
func (f *fakeSkillLoader) GetInstructions(n string) (string, error) { return f.bodies[n], nil }
func (f *fakeSkillLoader) GetResource(n, p string) ([]byte, error) {
	if strings.Contains(p, "..") {
		return nil, errors.New("resource path escapes skill directory")
	}
	if r, ok := f.resources[n+"/"+p]; ok {
		return []byte(r), nil
	}
	return nil, errors.New("not found")
}

type fakeRecorder struct {
	mu   sync.Mutex
	rows []string
}

func (r *fakeRecorder) RecordActivation(_ context.Context, sid, name, src string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows = append(r.rows, sid+"|"+name+"|"+src)
}

func runSkill(t *testing.T, tool BaseTool, input string) ToolResponse {
	t.Helper()
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "sess1")
	resp, err := tool.Run(ctx, ToolCall{Name: SkillToolName, Input: input})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestSkillToolLoadsBodyAndResource(t *testing.T) {
	loader := &fakeSkillLoader{
		bodies:    map[string]string{"using-jj": "Use jj.", "secret": "no"},
		disabled:  map[string]bool{"secret": true},
		resources: map[string]string{"using-jj/references/a.md": "ref a"},
	}
	rec := &fakeRecorder{}
	tool := NewSkillTool(loader, rec)

	if r := runSkill(t, tool, `{"name":"using-jj"}`); r.IsError || r.Content != "Use jj." {
		t.Fatalf("body = %+v", r)
	}
	if r := runSkill(t, tool, `{"name":"using-jj","resource":"references/a.md"}`); r.IsError || r.Content != "ref a" {
		t.Fatalf("resource = %+v", r)
	}
	if len(rec.rows) != 2 || rec.rows[0] != "sess1|using-jj|tool" {
		t.Fatalf("recorded = %v", rec.rows)
	}
}

func TestSkillToolRefusals(t *testing.T) {
	loader := &fakeSkillLoader{
		bodies:   map[string]string{"using-jj": "x", "secret": "y"},
		disabled: map[string]bool{"secret": true},
	}
	rec := &fakeRecorder{}
	tool := NewSkillTool(loader, rec)

	if r := runSkill(t, tool, `{"name":"using-j"}`); !r.IsError || !strings.Contains(r.Content, "using-jj") {
		t.Fatalf("unknown name should suggest: %+v", r)
	}
	if r := runSkill(t, tool, `{"name":"secret"}`); !r.IsError || !strings.Contains(r.Content, "disable-model-invocation") {
		t.Fatalf("disabled skill must be refused: %+v", r)
	}
	if r := runSkill(t, tool, `{"name":"using-jj","resource":"../../etc/passwd"}`); !r.IsError {
		t.Fatalf("traversal must be refused: %+v", r)
	}
	if r := runSkill(t, tool, `{}`); !r.IsError {
		t.Fatalf("empty name must be refused")
	}
	if len(rec.rows) != 0 {
		t.Fatalf("failed loads must not be recorded: %v", rec.rows)
	}
}

func TestSkillToolTruncatesLargeBodies(t *testing.T) {
	loader := &fakeSkillLoader{bodies: map[string]string{"big": strings.Repeat("a", skillToolMaxBytes+100)}}
	r := runSkill(t, NewSkillTool(loader, nil), `{"name":"big"}`)
	if r.IsError || !strings.Contains(r.Content, "[truncated") || len(r.Content) > skillToolMaxBytes+200 {
		t.Fatalf("not truncated: len=%d", len(r.Content))
	}
}

type listingLoader struct{ fakeSkillLoader }

func (listingLoader) BaseDir(string) string { return "/skills/demo" }
func (listingLoader) ListResources(string, int) ([]string, int) {
	return []string{"scripts/run.sh", "references/api.md"}, 3
}

func TestSkillToolAppendsBaseDirAndResources(t *testing.T) {
	l := &listingLoader{fakeSkillLoader{bodies: map[string]string{"demo": "BODY"}}}
	resp := runSkill(t, NewSkillTool(l, nil), `{"name":"demo"}`)
	for _, want := range []string{"BODY", "Skill base directory: /skills/demo", "- scripts/run.sh", "- references/api.md", "and 3 more"} {
		if !strings.Contains(resp.Content, want) {
			t.Errorf("missing %q in %q", want, resp.Content)
		}
	}
	if !strings.HasPrefix(resp.Content, "BODY") {
		t.Errorf("body must stay first: %q", resp.Content)
	}
	// A resource read is returned as is, without the footer.
	l.resources = map[string]string{"demo/a.md": "RES"}
	if r := runSkill(t, NewSkillTool(l, nil), `{"name":"demo","resource":"a.md"}`); r.Content != "RES" {
		t.Errorf("resource read = %q", r.Content)
	}
}
