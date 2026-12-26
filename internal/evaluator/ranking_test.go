package evaluator

import (
	"os"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/db"
)

func TestRankScore_NewRuleIsNotRankedLast(t *testing.T) {
	if got := rankScore(0, 0); got != 0.5 {
		t.Fatalf("unevaluated rule = %v, want 0.5", got)
	}
	if rankScore(0.2, 10) >= rankScore(0, 0) {
		t.Fatal("a proven poor rule must rank below an unevaluated one")
	}
	if rankScore(0.9, 10) <= rankScore(0, 0) {
		t.Fatal("a proven good rule must rank above an unevaluated one")
	}
}

func TestSelectRanked_ReservesExplorationSlot(t *testing.T) {
	var rows []db.SkillLibrary
	for i := 0; i < 12; i++ {
		rows = append(rows, db.SkillLibrary{ID: string(rune('a' + i)), SuccessRate: 0.9, EvalCount: 20})
	}
	rows = append(rows, db.SkillLibrary{ID: "new", SuccessRate: 0, EvalCount: 0})
	got := selectRanked(rows, 10)
	if len(got) != 10 {
		t.Fatalf("len = %d", len(got))
	}
	if got[9].ID != "new" {
		t.Fatalf("last slot = %s, want the unevaluated rule", got[9].ID)
	}
	// With an exploring rule already selected, nothing is swapped.
	rows = append(rows[:3:3], db.SkillLibrary{ID: "young", SuccessRate: 0.9, EvalCount: 2})
	if got := selectRanked(rows, 10); len(got) != 4 {
		t.Fatalf("fewer rows than limit must all be returned, got %d", len(got))
	}
}

func TestJudgePrompt_LessonsGuidanceWithoutActiveSkills(t *testing.T) {
	p, err := renderJudgePrompt("", JudgeMeta{Transcript: "T"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(p), "lessons, not logs") || !strings.Contains(p, "Do NOT capture") {
		t.Fatalf("new_skill guidance must not depend on active skills:\n%s", p)
	}
	if !strings.Contains(p, "one of: code, refactor, debug, explain, test, search, general") {
		t.Fatalf("default task types missing:\n%s", p)
	}
	p, _ = renderJudgePrompt("", JudgeMeta{Transcript: "T", TaskTypes: []string{"debug", "general"}})
	if !strings.Contains(p, "one of: debug, general") {
		t.Fatalf("configured task types missing:\n%s", p)
	}
}

func TestParseJudgeOutput_ParseErrorSet(t *testing.T) {
	out, _ := parseJudgeOutput("")
	if out.ParseError == "" {
		t.Fatal("empty response must set ParseError")
	}
	out, _ = parseJudgeOutput(`{"reasoning": "cut off`)
	if out.ParseError == "" {
		t.Fatal("truncated JSON must set ParseError")
	}
	out, _ = parseJudgeOutput(`{"reasoning":"ok","confidence":0.8}`)
	if out.ParseError != "" {
		t.Fatalf("valid JSON set ParseError %q", out.ParseError)
	}
}

func TestWithSkillBodies_Caps(t *testing.T) {
	dir := t.TempDir()
	big := strings.Repeat("x", maxJudgeSkillBodyBytes+100)
	p1 := writeFile(t, dir, "a.md", big)
	p2 := writeFile(t, dir, "b.md", big)
	p3 := writeFile(t, dir, "c.md", "small")
	refs := withSkillBodies([]JudgeSkillRef{{Name: "a", Path: p1}, {Name: "b", Path: p2}, {Name: "c", Path: p3}})
	if len(refs[0].Body) != maxJudgeSkillBodyBytes || !refs[0].Truncated {
		t.Fatalf("a: len %d truncated %v", len(refs[0].Body), refs[0].Truncated)
	}
	if len(refs[0].Body)+len(refs[1].Body) > maxJudgeSkillBodiesBytes {
		t.Fatal("total cap exceeded")
	}
	if refs[2].Body != "" {
		t.Fatalf("c must be listed without body past the total cap, got %q", refs[2].Body)
	}
}

func writeFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := dir + "/" + name
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRankOf_LiftOverridesAbsoluteReward(t *testing.T) {
	// "easy" has a high absolute reward but does worse than comparable
	// sessions; "helps" has a lower absolute reward but a positive lift.
	rows := []db.SkillLibrary{
		{ID: "easy", SuccessRate: 0.9, EvalCount: 20},
		{ID: "helps", SuccessRate: 0.6, EvalCount: 20},
	}
	sortByRankWithLift(rows, nil)
	if rows[0].ID != "easy" {
		t.Fatalf("without lift the absolute reward ranks first, got %s", rows[0].ID)
	}
	lifts := map[string]ruleLift{
		"easy":  {Lift: -0.05, Adjusted: 0.55},
		"helps": {Lift: 0.15, Adjusted: 0.75},
	}
	sortByRankWithLift(rows, lifts)
	if rows[0].ID != "helps" {
		t.Fatalf("with lift the rule that improves comparable sessions ranks first, got %s", rows[0].ID)
	}
}
