package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/skills"
)

func runSkillsCmd(t *testing.T, c *cobra.Command, args ...string) string {
	t.Helper()
	var buf bytes.Buffer
	c.SetOut(&buf)
	c.SetErr(&buf)
	if err := c.RunE(c, args); err != nil {
		t.Fatalf("%s %v: %v", c.Name(), args, err)
	}
	return buf.String()
}

func TestSkillsProposalCommands(t *testing.T) {
	config.IsolateForTests(t)
	project := t.TempDir()
	origWD, _ := os.Getwd()
	if err := os.Chdir(project); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	config.ResetForTests()
	t.Cleanup(config.ResetForTests)

	skillDir := filepath.Join(project, ".pando", "skills", "demo")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	skillPath := filepath.Join(skillDir, "SKILL.md")
	original := "---\nname: demo\ndescription: Demo.\n---\nRun the tests.\n"
	if err := os.WriteFile(skillPath, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	pm := skills.NewProposalManager(project, "")
	p, err := pm.Propose(skills.PatchRequest{Skill: "demo", SkillPath: skillPath, OldString: "Run the tests.\n", NewString: "Run the tests and quote the output.\n", Rationale: "needs evidence", Origin: skills.OriginJudge})
	if err != nil {
		t.Fatal(err)
	}

	if out := runSkillsCmd(t, skillsProposalsCmd); !strings.Contains(out, p.ID) || !strings.Contains(out, "pending") {
		t.Fatalf("proposals output: %s", out)
	}
	if out := runSkillsCmd(t, skillsDiffCmd, p.ID); !strings.Contains(out, "+Run the tests and quote the output.") {
		t.Fatalf("diff output: %s", out)
	}
	out := runSkillsCmd(t, skillsApplyCmd, p.ID)
	if !strings.Contains(out, "ledger entry:") {
		t.Fatalf("apply output: %s", out)
	}
	if got, _ := os.ReadFile(skillPath); !strings.Contains(string(got), "quote the output") {
		t.Fatalf("skill not changed: %s", got)
	}
	ledger, _ := pm.Ledger()
	if len(ledger) != 1 {
		t.Fatalf("ledger = %v", ledger)
	}
	runSkillsCmd(t, skillsRollbackCmd, ledger[0].ID)
	if got, _ := os.ReadFile(skillPath); string(got) != original {
		t.Fatalf("rollback not exact: %s", got)
	}
	if out := runSkillsCmd(t, skillsLedgerCmd); !strings.Contains(out, "rollback") {
		t.Fatalf("ledger output: %s", out)
	}

	// reject <id> handles proposals as well as learned skills.
	p2, err := pm.Propose(skills.PatchRequest{Skill: "demo", SkillPath: skillPath, NewString: "- extra"})
	if err != nil {
		t.Fatal(err)
	}
	handled, err := rejectSkillProposal(skillsProposalsCmd, p2.ID)
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	if handled, _ := rejectSkillProposal(skillsProposalsCmd, "not-a-proposal"); handled {
		t.Fatal("unknown id must fall through to learned skills")
	}
}
