package evaluator_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/evaluator"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/prompt"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
)

func um(text string) message.Message {
	return message.Message{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: text}}}
}

func am(text string) message.Message {
	return message.Message{Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: text}}}
}

// withCorrections enables a correction pattern and the default (band) judge
// gating: 0.8 / 0.3 / 4 turns.
func withCorrections(c *config.EvaluatorConfig) {
	c.CorrectionsPatterns = []string{`(?i)\bwrong\b`}
	c.Judge = config.JudgeConfig{}
}

// A single correction scores inside the non-decisive band; it must still be
// judged, because it is exactly the session with a lesson in it.
func TestJudge_SingleCorrectionIsJudgedDespiteMidReward(t *testing.T) {
	conn, q := setupTestDB(t)
	addSession(t, conn, "corr", "", 2, time.Hour)
	msgs := []message.Message{
		um("add a --verbose flag"), am("done"),
		um("that is wrong, the flag must be -v"), am("fixed"),
	}
	fake := &capturingJudge{}
	svc := newSvc(t, q, msgs, withCorrections)
	setJudge(svc, fake)
	res, err := svc.EvaluateNow(context.Background(), "corr", evalOpts())
	if err != nil {
		t.Fatal(err)
	}
	if res.Reward.UserCorrections != 1 {
		t.Fatalf("corrections = %d, want 1", res.Reward.UserCorrections)
	}
	if res.Reward.Total <= 0.3 || res.Reward.Total >= 0.8 {
		t.Fatalf("test premise: reward %.2f must be in the non-decisive band", res.Reward.Total)
	}
	if !res.Judged || fake.calls() != 1 {
		t.Fatalf("session with a correction must be judged (judged=%v calls=%d)", res.Judged, fake.calls())
	}

	// A clean mid-reward session with the same turns is still not judged.
	addSession(t, conn, "clean", "", 2, time.Hour)
	clean := newSvc(t, q, twoTurns(), withCorrections)
	fake2 := &capturingJudge{}
	setJudge(clean, fake2)
	if res, err := clean.EvaluateNow(context.Background(), "clean", evalOpts()); err != nil || res.Judged || fake2.calls() != 0 {
		t.Fatalf("clean short session must not be judged: %+v %v", res, err)
	}
}

// Goal continuation prompts are written by the goal runner: they are not user
// turns (no MinTurns, no turns penalty) and never corrections. The goal's
// opening prompt is a turn, but its boilerplate is not a correction.
func TestReward_SyntheticGoalTurnsAreNotUserTurns(t *testing.T) {
	conn, q := setupTestDB(t)
	addSession(t, conn, "goal", "", 2, time.Hour)
	cont := func() message.Message {
		return um(prompt.GoalContinuationPromptHeader + "2 of 9\n\n## Current Objective\nship it\n\nIf the result is wrong, keep going.")
	}
	msgs := []message.Message{
		um(prompt.GoalInitialPromptHeader + "\n\n## Your Objective\nship it\n\n## Rules\nIf something is wrong, NEVER stop."),
		am("step 1"),
		cont(), am("step 2"),
		cont(), am("step 3"),
		cont(), am("step 4"),
		cont(), am("step 5"),
		um("thanks"), am("GOAL COMPLETED"),
	}
	svc := newSvc(t, q, msgs, withCorrections)
	res, err := svc.EvaluateNow(context.Background(), "goal", evalOpts())
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped != "" {
		t.Fatalf("skipped: %s", res.Skipped)
	}
	if got := res.Reward.Breakdown.UserTurns; got != 2 {
		t.Fatalf("user turns = %d, want 2 (goal opening + 'thanks')", got)
	}
	if res.Reward.UserCorrections != 0 {
		t.Fatalf("synthetic goal text counted as corrections: %+v", res.Reward.Breakdown.PatternHits)
	}
}

// A session served only synthetic continuations after one real turn is below
// the minimum: the continuations must not fake turns.
func TestEvaluate_SyntheticTurnsDoNotSatisfyMinTurns(t *testing.T) {
	conn, q := setupTestDB(t)
	addSession(t, conn, "one", "", 3, time.Hour)
	msgs := []message.Message{
		um("refactor the parser"), am("ok"),
		um(prompt.GoalContinuationPromptHeader + "2 of 3\n..."), am("ok"),
		um("<system-update>\nScheduled task fired\n</system-update>"), am("ok"),
	}
	svc := newSvc(t, q, msgs, nil)
	res, err := svc.EvaluateNow(context.Background(), "one", evalOpts())
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped == "" {
		t.Fatal("a single real user turn must not be scored")
	}
}

// The judge is told the template variants the session was actually served.
func TestJudge_PromptNamesServedVariant(t *testing.T) {
	conn, q := setupTestDB(t)
	addSession(t, conn, "var", "", 6, time.Hour)
	if _, err := conn.Exec(`INSERT INTO session_template_selections(session_id, section, variant_id, selected_at) VALUES ('var','base/workflow','base/workflow#terse',1)`); err != nil {
		t.Fatal(err)
	}
	fake := &capturingJudge{}
	svc := newSvc(t, q, turns(6), judgeAlways)
	setJudge(svc, fake)
	if _, err := svc.EvaluateNow(context.Background(), "var", evalOpts()); err != nil {
		t.Fatal(err)
	}
	if fake.calls() != 1 {
		t.Fatalf("judge calls = %d", fake.calls())
	}
	p := fake.prompts[0]
	if !strings.Contains(p, "Template used: base/workflow#terse") {
		t.Fatalf("judge prompt does not name the served variant:\n%.400s", p)
	}
	if strings.Contains(p, `"confidence": 0.0`) || !strings.Contains(p, "CONFIDENCE is the probability") {
		t.Fatal("judge prompt must define confidence and not show a 0.0 example")
	}
}

// Rules injected into a subagent session do not count as usage: the session
// is not evaluated, so it would only dilute the rule's success rate.
func TestSessionSkills_ChildSessionDoesNotCountUsage(t *testing.T) {
	conn, q := setupTestDB(t)
	wd := t.TempDir()
	ctx := context.Background()
	addSession(t, conn, "parent", "", 2, time.Hour)
	addSession(t, conn, "child", "parent", 2, time.Hour)
	svc := newSkillSvc(t, q, wd, turns(2))
	writeApprovedRule(t, wd, "rule-x", "general", "RULE-X")

	if sk, err := svc.SessionSkills(ctx, "child", "general"); err != nil || len(sk) != 1 {
		t.Fatalf("child session should still get the rule: %v %v", sk, err)
	}
	row, err := q.GetSkill(ctx, "rule-x")
	if err != nil || row.UsageCount != 0 {
		t.Fatalf("child injection counted as usage: %+v %v", row, err)
	}
	if _, err := svc.SessionSkills(ctx, "parent", "general"); err != nil {
		t.Fatal(err)
	}
	if row, _ = q.GetSkill(ctx, "rule-x"); row.UsageCount != 1 {
		t.Fatalf("parent usage = %d, want 1", row.UsageCount)
	}
}

func writeApprovedRule(t *testing.T, wd, id, taskType, rule string) {
	t.Helper()
	f := evaluator.SkillFile{ID: id, Title: rule, Status: evaluator.SkillStatusApproved, TaskType: taskType, Confidence: 0.9, Created: time.Now(), Content: rule}
	dir := evaluator.LearnedSkillsDir(wd)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".md"), f.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// trimmerJudge answers the context trimmer.
type trimmerJudge struct{ n int }

func (j *trimmerJudge) SendMessages(context.Context, []message.Message, []tools.BaseTool) (*provider.ProviderResponse, error) {
	j.n++
	return &provider.ProviderResponse{
		Content: `{"task_type":"code","relevant_tool_names":["bash"],"skip_sections":[],"confidence":0.9}`,
		Usage:   provider.TokenUsage{InputTokens: 50, OutputTokens: 10},
	}, nil
}
func (j *trimmerJudge) StreamResponse(context.Context, []message.Message, []tools.BaseTool) <-chan provider.ProviderEvent {
	return nil
}
func (j *trimmerJudge) Model() models.Model { return models.Model{ID: "trimmer"} }

// The context trimmer spends the judge's daily budget.
func TestContextTrimmer_CountsAgainstDailyJudgeBudget(t *testing.T) {
	_, q := setupTestDB(t)
	svc := newSvc(t, q, nil, func(c *config.EvaluatorConfig) {
		c.ContextTrimmer.Enabled = true
		c.Judge = config.JudgeConfig{DailyCalls: 1}
	})
	j := &trimmerJudge{}
	setJudge(svc, j)
	ct := svc.NewContextTrimmer()
	if ct == nil {
		t.Fatal("trimmer not created")
	}
	ctx := context.Background()
	if p, _ := ct.ProfileTask(ctx, "fix the parser", nil); p == nil {
		t.Fatal("first trimmer call within budget must run")
	}
	if p, _ := ct.ProfileTask(ctx, "write the docs", nil); p != nil || j.n != 1 {
		t.Fatalf("trimmer call over the daily budget must be skipped (calls=%d)", j.n)
	}
}
