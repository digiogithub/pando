package skills

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/skills/catalog"
)

type propEnv struct {
	work, home string
	m          *ProposalManager
}

func newPropEnv(t *testing.T) *propEnv {
	t.Helper()
	root := t.TempDir()
	e := &propEnv{work: filepath.Join(root, "proj"), home: filepath.Join(root, "home")}
	for _, d := range []string{e.work, e.home} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	e.m = NewProposalManager(e.work, e.home)
	return e
}

func writeSkill(t *testing.T, dir, name, extraFront, body string) string {
	t.Helper()
	d := filepath.Join(dir, name)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(d, SkillFileName)
	content := "---\nname: " + name + "\ndescription: Demo skill.\n" + extraFront + "---\n" + body
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

const demoBody = "# Demo\n\nAlways run the formatter.\n\n## Pitfalls\n\n- Do not skip tests.\n"

func TestProposeApplyRollbackRoundTrip(t *testing.T) {
	e := newPropEnv(t)
	path := writeSkill(t, filepath.Join(e.work, ".pando", "skills"), "demo", "", demoBody)
	before, _ := os.ReadFile(path)

	p, err := e.m.Propose(PatchRequest{
		Skill: "demo", SkillPath: path, OldString: "- Do not skip tests.\n",
		NewString: "- Do not skip tests.\n- Quote the command output when reporting success.\n",
		Rationale: "agent reported success without evidence", Origin: OriginJudge, SourceSession: "s1", Model: "m", Confidence: 0.9,
	})
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != ProposalPending || !strings.Contains(p.Path, filepath.Join(".pando", "skills", "proposals")) {
		t.Fatalf("proposal = %+v", p)
	}
	diff, err := e.m.Diff(p.ID)
	if err != nil || !strings.Contains(diff, "+- Quote the command output") || !strings.Contains(diff, "--- a/demo/SKILL.md") {
		t.Fatalf("diff = %q (%v)", diff, err)
	}
	if cur, _ := os.ReadFile(path); string(cur) != string(before) {
		t.Fatal("propose must not touch the skill")
	}

	// Identical proposal is deduplicated.
	again, err := e.m.Propose(PatchRequest{Skill: "demo", SkillPath: path, OldString: p.OldString, NewString: p.NewString})
	if err != nil || again.ID != p.ID {
		t.Fatalf("dedupe failed: %v %v", again, err)
	}
	if all, _ := e.m.List(ProposalPending); len(all) != 1 {
		t.Fatalf("pending = %d", len(all))
	}

	entry, err := e.m.Apply(p.ID, "tester")
	if err != nil {
		t.Fatal(err)
	}
	applied, _ := os.ReadFile(path)
	if !strings.Contains(string(applied), "Quote the command output") || sha256Hex(applied) != entry.AfterSHA256 {
		t.Fatalf("apply result wrong:\n%s", applied)
	}
	if got, _ := e.m.Get(p.ID); got.Status != ProposalApplied || got.LedgerID != entry.ID {
		t.Fatalf("status after apply = %+v", got)
	}
	lines, _ := os.ReadFile(filepath.Join(e.work, ".pando", "skills", ".ledger.jsonl"))
	if strings.Count(string(lines), "\n") != 1 || !strings.Contains(string(lines), `"actor":"tester"`) {
		t.Fatalf("ledger = %q", lines)
	}

	rb, err := e.m.Rollback(entry.ID, "tester")
	if err != nil {
		t.Fatal(err)
	}
	restored, _ := os.ReadFile(path)
	if string(restored) != string(before) || rb.Action != LedgerRollback {
		t.Fatalf("rollback not byte-exact:\n%s", restored)
	}
	if _, err := e.m.Rollback(entry.ID, ""); err == nil {
		t.Fatal("second rollback of the same entry must be refused")
	}
	if got, _ := e.m.Get(p.ID); got.Status != ProposalRolledBack {
		t.Fatalf("status after rollback = %s", got.Status)
	}
}

func TestProposeAppendMode(t *testing.T) {
	e := newPropEnv(t)
	path := writeSkill(t, filepath.Join(e.work, ".claude", "skills"), "demo", "", demoBody)
	p, err := e.m.Propose(PatchRequest{Skill: "demo", SkillPath: path, NewString: "- Check the exit code."})
	if err != nil {
		t.Fatal(err)
	}
	// .claude/skills of the project is patchable, proposals live in .pando/skills.
	if !strings.Contains(p.Path, filepath.Join(e.work, ".pando", "skills", "proposals")) {
		t.Fatalf("path = %s", p.Path)
	}
	if _, err := e.m.Apply(p.ID, ""); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if !strings.HasSuffix(string(got), "- Do not skip tests.\n- Check the exit code.\n") {
		t.Fatalf("append result:\n%s", got)
	}
}

func TestProposeRefusesBadEdits(t *testing.T) {
	e := newPropEnv(t)
	path := writeSkill(t, filepath.Join(e.work, ".pando", "skills"), "demo", "", "x\nrepeat\nrepeat\n")
	cases := []struct {
		name string
		req  PatchRequest
		want error
	}{
		{"missing", PatchRequest{OldString: "absent", NewString: "y"}, ErrNoMatch},
		{"ambiguous", PatchRequest{OldString: "repeat", NewString: "y"}, ErrAmbiguous},
		{"frontmatter", PatchRequest{OldString: "name: demo", NewString: "name: other"}, ErrNoMatch},
	}
	for _, c := range cases {
		c.req.Skill, c.req.SkillPath = "demo", path
		if _, err := e.m.Propose(c.req); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}
	if _, err := e.m.Propose(PatchRequest{Skill: "demo", SkillPath: path, OldString: "x", NewString: "x"}); err == nil {
		t.Error("identical old/new must be refused")
	}
	if all, _ := e.m.List(""); len(all) != 0 {
		t.Fatalf("refused proposals must not leave files: %v", all)
	}
}

func TestProposeOwnershipRules(t *testing.T) {
	e := newPropEnv(t)
	claude := writeSkill(t, filepath.Join(e.home, ".claude", "skills"), "c", "", "body\n")
	locked := writeSkill(t, filepath.Join(e.work, ".pando", "skills"), "locked-one", "locked: true\n", "body\n")
	cat := writeSkill(t, filepath.Join(e.work, ".pando", "skills"), "from-catalog", "", "body\n")
	if err := catalog.AddLockEntry(filepath.Join(e.work, ".pando", "skills"), catalog.LockEntry{Name: "from-catalog", Source: "x"}); err != nil {
		t.Fatal(err)
	}
	outside := writeSkill(t, filepath.Join(t.TempDir(), "elsewhere"), "o", "", "body\n")

	for name, path := range map[string]string{"claude": claude, "locked": locked, "catalog": cat, "outside": outside} {
		_, err := e.m.Propose(PatchRequest{Skill: name, SkillPath: path, NewString: "- x"})
		if !errors.Is(err, ErrNotPatchable) {
			t.Errorf("%s: err = %v, want ErrNotPatchable", name, err)
		}
	}

	// Global skill: proposals live next to the global root.
	g := writeSkill(t, filepath.Join(e.home, ".pando", "skills"), "g", "", "body\n")
	p, err := e.m.Propose(PatchRequest{Skill: "g", SkillPath: g, NewString: "- y"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p.Path, filepath.Join(e.home, ".pando", "skills", "proposals")) {
		t.Fatalf("global proposal path = %s", p.Path)
	}
}

func TestApplyRefusesStaleBaseAndRollbackRefusesLaterEdit(t *testing.T) {
	e := newPropEnv(t)
	path := writeSkill(t, filepath.Join(e.work, ".pando", "skills"), "demo", "", demoBody)
	p, err := e.m.Propose(PatchRequest{Skill: "demo", SkillPath: path, OldString: "Always run the formatter.", NewString: "Always run the formatter and linter."})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append([]byte(nil), append(mustRead(t, path), []byte("\nedited by hand\n")...)...), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Apply(p.ID, ""); !errors.Is(err, ErrStale) {
		t.Fatalf("err = %v, want ErrStale", err)
	}
	if got, _ := e.m.Get(p.ID); got.Status != ProposalStale {
		t.Fatalf("status = %s", got.Status)
	}

	// Fresh proposal on the new content, apply, then edit again: rollback refused.
	p2, err := e.m.Propose(PatchRequest{Skill: "demo", SkillPath: path, OldString: "Always run the formatter.", NewString: "Always run the formatter and linter."})
	if err != nil {
		t.Fatal(err)
	}
	entry, err := e.m.Apply(p2.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(mustRead(t, path), []byte("later\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Rollback(entry.ID, ""); err == nil || !strings.Contains(err.Error(), "changed after") {
		t.Fatalf("rollback after a later edit: %v", err)
	}
}

func TestRejectedProposalIsNotProposedAgain(t *testing.T) {
	e := newPropEnv(t)
	path := writeSkill(t, filepath.Join(e.work, ".pando", "skills"), "demo", "", demoBody)
	req := PatchRequest{Skill: "demo", SkillPath: path, NewString: "- extra"}
	p, err := e.m.Propose(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.m.Reject(p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Propose(req); !errors.Is(err, ErrRejectedBefore) {
		t.Fatalf("err = %v", err)
	}
	if _, err := e.m.Apply(p.ID, ""); err == nil {
		t.Fatal("rejected proposal must not apply")
	}
}

func TestProposalRoundTripKeepsMultilineStrings(t *testing.T) {
	e := newPropEnv(t)
	path := writeSkill(t, filepath.Join(e.work, ".pando", "skills"), "demo", "", "a\n\tindented  \nb: c\n")
	p, err := e.m.Propose(PatchRequest{Skill: "demo", SkillPath: path, OldString: "\tindented  \nb: c\n", NewString: "\tindented  \n  # note: x\n---\nb: d\n"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := e.m.Get(p.ID)
	if err != nil || got.OldString != p.OldString || got.NewString != p.NewString {
		t.Fatalf("round trip lost data: %+v (%v)", got, err)
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestClassifyAcceptsRepoAgentsSkills(t *testing.T) {
	e := newPropEnv(t)
	p := writeSkill(t, filepath.Join(e.work, ".agents", "skills"), "repo-skill", "", "body\n")
	if _, err := e.m.Classify(p); err != nil {
		t.Fatalf("Classify(.agents/skills) = %v", err)
	}
}
