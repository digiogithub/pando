package evaluator_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/evaluator"
	"github.com/digiogithub/pando/internal/skills"
)

// The same lesson coming back from the judge in NewSkillMinSessions distinct
// sessions is promoted into one pending new_skill proposal; nothing is
// written into the skills directory until it is applied.
func TestRecurringLessonBecomesNewSkillProposal(t *testing.T) {
	conn, q := setupTestDB(t)
	wd := t.TempDir()
	svc := newSkillSvc(t, q, wd, turns(6))
	pm := skills.NewProposalManager(wd, t.TempDir())

	for i, sid := range []string{"s1", "s2", "s3", "s4"} {
		addSession(t, conn, sid, "", 6, time.Hour)
		judgeSession(t, svc, sid, &skillJudge{skill: ruleVerifyBuild, confidence: 0.9})
		props, _ := pm.List(skills.ProposalPending)
		switch {
		case i < 2 && len(props) != 0:
			t.Fatalf("after %d sessions: premature proposal %+v", i+1, props)
		case i >= 2 && len(props) != 1:
			t.Fatalf("after %d sessions: proposals = %+v, want exactly one", i+1, props)
		}
	}
	if n := len(learnedFiles(t, wd)); n != 1 {
		t.Fatalf("learned rules = %d, want the single deduplicated rule", n)
	}
	props, _ := pm.List(skills.ProposalPending)
	p := props[0]
	if p.Kind != skills.KindNewSkill || p.Origin != skills.OriginJudge || !strings.Contains(p.NewContent, "Run the project build") {
		t.Fatalf("proposal = %+v", p)
	}
	if !strings.Contains(p.Rationale, "3 sessions") {
		t.Fatalf("rationale = %q", p.Rationale)
	}
	if _, err := os.Stat(p.SkillPath); !os.IsNotExist(err) {
		t.Fatal("the proposal must not create the skill")
	}
	if _, err := pm.Apply(p.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	sk, err := skills.ParseSkillFile(p.SkillPath)
	if err != nil || sk.Metadata.Description == "" {
		t.Fatalf("applied skill: %+v %v", sk, err)
	}
	if filepath.Dir(filepath.Dir(p.SkillPath)) != filepath.Join(wd, ".pando", "skills") {
		t.Fatalf("skill path = %s", p.SkillPath)
	}
}

func TestRecurringLessonPromotionDisabled(t *testing.T) {
	conn, q := setupTestDB(t)
	wd := t.TempDir()
	svc := newSvc(t, q, turns(6), func(c *config.EvaluatorConfig) { judgeAlways(c); c.NewSkillMinSessions = -1 })
	svc.SetWorkDir(wd)
	for _, sid := range []string{"s1", "s2", "s3"} {
		addSession(t, conn, sid, "", 6, time.Hour)
		judgeSession(t, svc, sid, &skillJudge{skill: ruleVerifyBuild, confidence: 0.9})
	}
	if props, _ := skills.NewProposalManager(wd, t.TempDir()).List(""); len(props) != 0 {
		t.Fatalf("promotion disabled but got %+v", props)
	}
	_ = evaluator.SkillStatusPending
}
