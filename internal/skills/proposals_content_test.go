package skills

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNewSkillProposal_ApplyAndRollback(t *testing.T) {
	e := newPropEnv(t)
	p, err := e.m.ProposeNewSkill(NewSkillRequest{
		Name: "release-checklist", Description: "Steps to cut a release.", WhenToUse: "release, tag",
		Body: "# Release\n\n1. Run tests.\n2. Tag.\n", Origin: OriginAgent, SourceSession: "s1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if p.Kind != KindNewSkill || p.Status != ProposalPending {
		t.Fatalf("proposal = %+v", p)
	}
	if !strings.Contains(p.Diff, "+name: release-checklist") || !strings.Contains(p.Diff, "/dev/null") {
		t.Fatalf("diff:\n%s", p.Diff)
	}
	target := filepath.Join(e.work, ".pando", "skills", "release-checklist", SkillFileName)
	if _, err := os.Stat(target); err == nil {
		t.Fatal("a proposal must not write the skill")
	}
	// Same name while pending: deduplicated.
	again, err := e.m.ProposeNewSkill(NewSkillRequest{Name: "release-checklist", Description: "Other.", Body: "x"})
	if err != nil || again.ID != p.ID {
		t.Fatalf("dedupe: %v %v", again, err)
	}

	got, err := e.m.Get(p.ID)
	if err != nil || got.Kind != KindNewSkill || got.NewContent == "" {
		t.Fatalf("reload: %+v %v", got, err)
	}
	entry, err := e.m.Apply(p.ID, "tester")
	if err != nil {
		t.Fatal(err)
	}
	sk, err := ParseSkillFile(target)
	if err != nil || sk.Metadata.Name != "release-checklist" || sk.Metadata.WhenToUse != "release, tag" {
		t.Fatalf("written skill: %+v %v", sk, err)
	}
	if _, err := e.m.Rollback(entry.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("rollback of a new skill must remove it")
	}
}

func TestNewSkillProposal_Validation(t *testing.T) {
	e := newPropEnv(t)
	cases := []NewSkillRequest{
		{Name: "Bad Name", Description: "d", Body: "b"},
		{Name: "learned", Description: "d", Body: "b"},
		{Name: "ok-name", Description: "", Body: "b"},
		{Name: "ok-name", Description: "d", Body: ""},
		{Name: "ok-name", Description: "d", Body: "token: abcdefghijklmnopqrstuvwxyz123456"},
	}
	for i, c := range cases {
		if _, err := e.m.ProposeNewSkill(c); err == nil {
			t.Errorf("case %d: expected refusal", i)
		}
	}
	writeSkill(t, filepath.Join(e.work, ".pando", "skills"), "exists", "", "body\n")
	if _, err := e.m.ProposeNewSkill(NewSkillRequest{Name: "exists", Description: "d", Body: "b"}); err == nil {
		t.Fatal("an existing skill must be patched, not recreated")
	}
}

func TestNewSkillProposal_StaleWhenCreatedMeanwhile(t *testing.T) {
	e := newPropEnv(t)
	p, err := e.m.ProposeNewSkill(NewSkillRequest{Name: "late", Description: "d", Body: "b"})
	if err != nil {
		t.Fatal(err)
	}
	writeSkill(t, filepath.Join(e.work, ".pando", "skills"), "late", "", "human wrote it\n")
	if _, err := e.m.Apply(p.ID, ""); !errors.Is(err, ErrStale) {
		t.Fatalf("err = %v, want stale", err)
	}
}

func TestRetireProposal(t *testing.T) {
	e := newPropEnv(t)
	learned := filepath.Join(e.work, ".pando", "skills", "learned")
	if err := os.MkdirAll(learned, 0o755); err != nil {
		t.Fatal(err)
	}
	rule := filepath.Join(learned, "r1.md")
	orig := "---\nid: r1\nstatus: approved\n---\nDo X.\n"
	if err := os.WriteFile(rule, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	retired := "---\nid: r1\nstatus: rejected\n---\nDo X.\n"
	p, err := e.m.ProposeContent(ContentRequest{Kind: KindRetire, Target: "r1", Path: rule, NewContent: retired, Origin: OriginSweeper})
	if err != nil {
		t.Fatal(err)
	}
	// A second sweep with a different reason returns the pending one.
	p2, err := e.m.ProposeContent(ContentRequest{Kind: KindRetire, Target: "r1", Path: rule, NewContent: retired + "x", Origin: OriginSweeper})
	if err != nil || p2.ID != p.ID {
		t.Fatalf("dedupe: %v %v", p2, err)
	}
	if raw, _ := os.ReadFile(rule); string(raw) != orig {
		t.Fatal("a retire proposal must not touch the rule")
	}
	if _, err := e.m.Apply(p.ID, ""); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(rule); string(raw) != retired {
		t.Fatalf("applied rule = %q", raw)
	}
	// Outside learned/: refused.
	if _, err := e.m.ProposeContent(ContentRequest{Kind: KindRetire, Target: "x", Path: filepath.Join(e.work, "x.md"), NewContent: "y"}); !errors.Is(err, ErrNotPatchable) {
		t.Fatalf("err = %v", err)
	}
}

func TestRetireProposal_RejectedNotReproposedForSameFile(t *testing.T) {
	e := newPropEnv(t)
	learned := filepath.Join(e.work, ".pando", "skills", "learned")
	_ = os.MkdirAll(learned, 0o755)
	rule := filepath.Join(learned, "r2.md")
	_ = os.WriteFile(rule, []byte("---\nstatus: approved\n---\nDo Y.\n"), 0o644)
	p, err := e.m.ProposeContent(ContentRequest{Kind: KindRetire, Target: "r2", Path: rule, NewContent: "retired"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.m.Reject(p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.ProposeContent(ContentRequest{Kind: KindRetire, Target: "r2", Path: rule, NewContent: "retired again"}); !errors.Is(err, ErrRejectedBefore) {
		t.Fatalf("err = %v, want rejected before", err)
	}
}

func TestPendingHintAndMarkSeen(t *testing.T) {
	e := newPropEnv(t)
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	e.m.now = func() time.Time { return now }
	if h := e.m.PendingHint(); h != "" {
		t.Fatalf("hint with nothing pending: %q", h)
	}
	if _, err := e.m.ProposeNewSkill(NewSkillRequest{Name: "a-skill", Description: "d", Body: "b"}); err != nil {
		t.Fatal(err)
	}
	if h := e.m.PendingHint(); !strings.Contains(h, "1 skill proposal") || !strings.Contains(h, "/proposals") {
		t.Fatalf("hint = %q", h)
	}
	now = now.Add(time.Minute)
	if err := e.m.MarkSeen(); err != nil {
		t.Fatal(err)
	}
	if pending, fresh := e.m.ProposalCounts(); pending != 1 || fresh != 0 {
		t.Fatalf("counts = %d %d", pending, fresh)
	}
	if h := e.m.PendingHint(); h != "" {
		t.Fatalf("hint after seen: %q", h)
	}
}

func TestRunProposalsCommand(t *testing.T) {
	e := newPropEnv(t)
	if out, err := RunProposalsCommand(e.m, "", "t"); err != nil || !strings.Contains(out, "No pending") {
		t.Fatalf("%q %v", out, err)
	}
	p, err := e.m.ProposeNewSkill(NewSkillRequest{Name: "cmd-skill", Description: "d", Body: "b", Rationale: "why"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := RunProposalsCommand(e.m, "list", "t")
	if err != nil || !strings.Contains(out, p.ID) || !strings.Contains(out, "new_skill") {
		t.Fatalf("%q %v", out, err)
	}
	if h := e.m.PendingHint(); h != "" {
		t.Fatalf("listing marks proposals seen, hint = %q", h)
	}
	if out, err := RunProposalsCommand(e.m, "diff "+p.ID, "t"); err != nil || !strings.Contains(out, "+name: cmd-skill") {
		t.Fatalf("%q %v", out, err)
	}
	if _, err := RunProposalsCommand(e.m, "apply", "t"); err == nil {
		t.Fatal("apply without id must fail")
	}
	if out, err := RunProposalsCommand(e.m, "apply "+p.ID, "t"); err != nil || !strings.Contains(out, "Applied") {
		t.Fatalf("%q %v", out, err)
	}
}
