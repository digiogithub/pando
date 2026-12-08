package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/skills"
)

func newManagerWithSkill(t *testing.T, front string) *skills.SkillManager {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: demo\n"+front+"---\nBody.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := skills.NewSkillManager(5)
	if err := m.LoadAll([]string{dir}); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestWithSkillToolAppendedOnce(t *testing.T) {
	m := newManagerWithSkill(t, "")
	base := []tools.BaseTool{}
	got := withSkillTool(config.AgentCoder, base, m)
	if len(got) != 1 || got[0].Info().Name != tools.SkillToolName {
		t.Fatalf("tool not appended: %v", got)
	}
	if len(base) != 0 {
		t.Fatalf("input slice mutated")
	}
	if again := withSkillTool(config.AgentCoder, got, m); len(again) != 1 {
		t.Fatalf("tool appended twice")
	}
}

func TestWithSkillToolSkipped(t *testing.T) {
	if got := withSkillTool(config.AgentCoder, nil, nil); len(got) != 0 {
		t.Fatalf("nil manager must not add the tool")
	}
	if got := withSkillTool(config.AgentCoder, nil, skills.NewSkillManager(1)); len(got) != 0 {
		t.Fatalf("no skills must not add the tool")
	}
	disabled := newManagerWithSkill(t, "disable-model-invocation: true\n")
	if got := withSkillTool(config.AgentCoder, nil, disabled); len(got) != 0 {
		t.Fatalf("only disabled skills must not add the tool")
	}
	m := newManagerWithSkill(t, "")
	if got := withSkillTool(config.AgentTitle, nil, m); len(got) != 0 {
		t.Fatalf("non coder/task agents must not get the tool")
	}
}
