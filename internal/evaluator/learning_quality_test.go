package evaluator_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/db"
	"github.com/digiogithub/pando/internal/evaluator"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/skills"
)

// promptJudge records the prompts it receives and answers with out.
type promptJudge struct {
	mu      sync.Mutex
	prompts []string
	out     string
}

func (j *promptJudge) SendMessages(_ context.Context, msgs []message.Message, _ []tools.BaseTool) (*provider.ProviderResponse, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, m := range msgs {
		j.prompts = append(j.prompts, m.Content().String())
	}
	return &provider.ProviderResponse{Content: j.out, Usage: provider.TokenUsage{InputTokens: 10, OutputTokens: 10}}, nil
}
func (j *promptJudge) StreamResponse(context.Context, []message.Message, []tools.BaseTool) <-chan provider.ProviderEvent {
	return nil
}
func (j *promptJudge) Model() models.Model { return models.Model{ID: "prompt-judge"} }

func TestJudge_SeesActiveSkillBody(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	conn, q := setupTestDB(t)
	wd := t.TempDir()
	ctx := context.Background()
	writeProjectSkill(t, wd, "using-jj", "# jj\n\nRun jj status first.\n")
	addSession(t, conn, "s1", "", 6, time.Hour)
	if err := q.InsertSkillActivation(ctx, db.InsertSkillActivationParams{SessionID: "s1", SkillName: "using-jj", Source: "tool"}); err != nil {
		t.Fatal(err)
	}
	svc := newSkillSvc(t, q, wd, turns(6))
	j := &promptJudge{out: `{"reasoning":"r","confidence":0.1,"task_type":"code"}`}
	judgeSession(t, svc, "s1", j)
	if len(j.prompts) != 1 {
		t.Fatalf("judge calls = %d", len(j.prompts))
	}
	p := j.prompts[0]
	for _, want := range []string{"BEGIN SKILL using-jj", "Run jj status first.", "END SKILL using-jj", "test, search, general"} {
		if !strings.Contains(p, want) {
			t.Errorf("judge prompt missing %q", want)
		}
	}
}

func TestJudge_ParseErrorIsRecorded(t *testing.T) {
	conn, q := setupTestDB(t)
	addSession(t, conn, "s1", "", 6, time.Hour)
	svc := newSvc(t, q, turns(6), judgeAlways)
	setJudge(svc, &promptJudge{out: "I think the session went fine."})
	res, err := svc.EvaluateNow(context.Background(), "s1", evalOpts())
	if err != nil || !res.Judged {
		t.Fatalf("res = %+v (%v)", res, err)
	}
	if je := svc.LastJudgeError(); je == nil || !strings.Contains(je.Message, "parse error") {
		t.Fatalf("last judge error = %+v, want a parse error", je)
	}
	sc, err := q.GetSessionScore(context.Background(), "s1")
	if err != nil {
		t.Fatal(err)
	}
	var out evaluator.JudgeOutput
	if err := json.Unmarshal([]byte(sc.JudgeAnalysis.String), &out); err != nil || out.ParseError == "" {
		t.Fatalf("judge analysis = %s (%v), want parse_error", sc.JudgeAnalysis.String, err)
	}
}

func TestJudge_UnknownTaskTypeMapsToClassifier(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	conn, q := setupTestDB(t)
	wd := t.TempDir()
	addSession(t, conn, "s1", "", 6, time.Hour)
	msgs := turns(6)
	msgs[0].Parts = []message.ContentPart{message.TextContent{Text: "write a unit test for the parser"}}
	svc := newSvc(t, q, msgs, func(c *config.EvaluatorConfig) {
		judgeAlways(c)
		c.TaskPatterns = []config.TaskPatternConfig{{Pattern: `test`, TaskType: "test"}, {Pattern: `fix`, TaskType: "debug"}}
	})
	svc.SetWorkDir(wd)
	judgeSession(t, svc, "s1", &promptJudge{out: `{"reasoning":"r","new_skill":"Write table-driven tests that name each case after the behaviour it checks.","task_type":"testing","confidence":0.9}`})
	files := learnedFiles(t, wd)
	if len(files) != 1 || files[0].TaskType != "test" {
		t.Fatalf("files = %+v, want one rule with task_type test", files)
	}
}

// growingMsgs is a message service whose transcript can grow between calls.
type growingMsgs struct {
	stubMessageService
	mu sync.Mutex
}

func (g *growingMsgs) set(m []message.Message) { g.mu.Lock(); g.msgs = m; g.mu.Unlock() }
func (g *growingMsgs) List(context.Context, string) ([]message.Message, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.msgs, nil
}

func TestRescore_AfterSessionGrows(t *testing.T) {
	conn, q := setupTestDB(t)
	ctx := context.Background()
	addSession(t, conn, "s1", "", 2, time.Hour)
	ms := &growingMsgs{}
	ms.set(turns(2))
	svc, err := evaluator.New(defaultEvalConfig(), q, ms)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.MarkCompleted(ctx, "s1", "switch"); err != nil {
		t.Fatal(err)
	}
	first, err := q.GetSessionScore(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}

	// Three more turns: not enough, the score stays.
	ms.set(turns(5))
	res, err := svc.EvaluateNow(ctx, "s1", evalOpts())
	if err != nil || res.Skipped != "already evaluated" {
		t.Fatalf("res = %+v (%v), want already evaluated", res, err)
	}

	// Four more turns than scored: re-scored in place.
	ms.set(turns(6))
	res, err = svc.EvaluateNow(ctx, "s1", evalOpts())
	if err != nil || res.Skipped != "" {
		t.Fatalf("res = %+v (%v), want a re-score", res, err)
	}
	second, err := q.GetSessionScore(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != first.ID || second.MessageCount != 12 {
		t.Fatalf("score = %+v, want same row with 12 messages", second)
	}
	// Idempotent again until the next growth.
	if res, _ := svc.EvaluateNow(ctx, "s1", evalOpts()); res.Skipped != "already evaluated" {
		t.Fatalf("second evaluation at the same size must skip, got %+v", res)
	}
}

func TestSweep_ReScoresGrownSessions(t *testing.T) {
	conn, q := setupTestDB(t)
	ctx := context.Background()
	addSession(t, conn, "s1", "", 2, time.Hour)
	ms := &growingMsgs{}
	ms.set(turns(2))
	svc, err := evaluator.New(defaultEvalConfig(), q, ms)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := svc.Sweep(ctx, evaluator.SweepOptions{IdleFor: time.Minute, Limit: 5}); err != nil || n != 1 {
		t.Fatalf("first sweep = %d (%v)", n, err)
	}
	if n, _ := svc.Sweep(ctx, evaluator.SweepOptions{IdleFor: time.Minute, Limit: 5}); n != 0 {
		t.Fatalf("unchanged session re-swept: %d", n)
	}
	// The session continues: 4 more user messages.
	for i := 2; i < 6; i++ {
		if _, err := conn.Exec(`INSERT INTO messages(id, session_id, role, created_at, updated_at) VALUES (?,?,?,?,?)`,
			"s1-x"+string(rune('a'+i)), "s1", "user", 1, 1); err != nil {
			t.Fatal(err)
		}
	}
	ms.set(turns(6))
	if n, err := svc.Sweep(ctx, evaluator.SweepOptions{IdleFor: time.Minute, Limit: 5}); err != nil || n != 1 {
		t.Fatalf("grown sweep = %d (%v), want 1 re-score", n, err)
	}
}

func TestReward_GoalOutcomeComponent(t *testing.T) {
	conn, q := setupTestDB(t)
	if _, err := conn.Exec(`CREATE TABLE session_goals (
		id TEXT PRIMARY KEY, session_id TEXT NOT NULL, objective TEXT NOT NULL, status TEXT NOT NULL,
		iteration INTEGER NOT NULL DEFAULT 0, max_iterations INTEGER NOT NULL DEFAULT 0,
		max_duration_seconds INTEGER NOT NULL DEFAULT 0, started_at INTEGER NOT NULL DEFAULT 0,
		completed_at INTEGER, last_progress TEXT, next_step TEXT, blocked_reason TEXT,
		created_at INTEGER NOT NULL DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, tc := range []struct{ id, status string }{{"done", "completed"}, {"stuck", "stalled"}} {
		addSession(t, conn, tc.id, "", 2, time.Hour)
		if _, err := conn.Exec(`INSERT INTO session_goals(id, session_id, objective, status) VALUES (?,?,?,?)`,
			"g-"+tc.id, tc.id, "ship it", tc.status); err != nil {
			t.Fatal(err)
		}
	}
	addSession(t, conn, "nogoal", "", 2, time.Hour)
	svc := newSvc(t, q, twoTurns(), nil)
	rewards := map[string]float64{}
	for _, id := range []string{"done", "stuck", "nogoal"} {
		res, err := svc.EvaluateNow(ctx, id, evalOpts())
		if err != nil || res.Skipped != "" {
			t.Fatalf("%s: %+v (%v)", id, res, err)
		}
		rewards[id] = res.Reward.Total
		_, has := res.Reward.Breakdown.Components[evaluator.ComponentGoal]
		if has != (id != "nogoal") {
			t.Fatalf("%s: goal component present = %v", id, has)
		}
	}
	if !(rewards["done"] >= rewards["nogoal"] && rewards["nogoal"] > rewards["stuck"]) {
		t.Fatalf("rewards = %v, want completed >= no goal > stalled", rewards)
	}
}

func TestSkills_AutoRejectRecordsReasonAndBaseline(t *testing.T) {
	conn, q := setupTestDB(t)
	wd := t.TempDir()
	ctx := context.Background()
	// One scored session gives a baseline mean reward.
	addSession(t, conn, "base", "", 2, time.Hour)
	svc := newSkillSvc(t, q, wd, turns(6))
	if _, err := svc.EvaluateNow(ctx, "base", evaluator.EvaluateOptions{SkipJudge: true}); err != nil {
		t.Fatal(err)
	}
	f := evaluator.SkillFile{ID: "weak", Title: "Weak rule", Status: evaluator.SkillStatusPending,
		TaskType: "general", Created: time.Now(), Content: "Weak rule about something rarely useful."}
	writeLearned(t, wd, f)
	sk, err := svc.ReviewSkill(ctx, "weak", evaluator.SkillStatusApproved)
	if err != nil {
		t.Fatal(err)
	}
	if sk.BaselineReward <= 0 {
		t.Fatalf("approval must record a baseline, got %+v", sk)
	}
	if _, err := conn.Exec(`UPDATE skill_library SET success_rate = 0.1, eval_count = 6 WHERE id = 'weak'`); err != nil {
		t.Fatal(err)
	}
	// The judge path no longer prunes; the sweeper only proposes.
	addSession(t, conn, "s2", "", 6, time.Hour)
	judgeSession(t, svc, "s2", &skillJudge{skill: ruleVerifyBuild, confidence: 0.9})
	if rej, _ := svc.ListSkills(ctx, evaluator.SkillStatusRejected, ""); len(rej) != 0 {
		t.Fatalf("nothing may be rejected without review: %+v", rej)
	}
	if n := svc.ProposeRetirements(ctx); n != 1 {
		t.Fatalf("retire proposals = %d, want 1", n)
	}
	pm := skills.NewProposalManager(wd, t.TempDir())
	props, _ := pm.List(skills.ProposalPending)
	var retire *skills.Proposal
	for i := range props {
		if props[i].Kind == skills.KindRetire {
			retire = &props[i]
		}
	}
	if retire == nil || retire.Skill != "weak" || !strings.Contains(retire.Rationale, "baseline") {
		t.Fatalf("retire proposal = %+v", retire)
	}
	if appr, _ := svc.ListSkills(ctx, evaluator.SkillStatusApproved, ""); len(appr) != 1 {
		t.Fatalf("the rule stays approved until the proposal is applied: %+v", appr)
	}
	// A second sweep does not duplicate the proposal.
	svc.ProposeRetirements(ctx)
	if again, _ := pm.List(skills.ProposalPending); len(again) != len(props) {
		t.Fatalf("duplicate retire proposals: %d vs %d", len(again), len(props))
	}
	if _, err := pm.Apply(retire.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	rej, _ := svc.ListSkills(ctx, evaluator.SkillStatusRejected, "")
	if len(rej) != 1 || rej[0].ID != "weak" || !strings.Contains(rej[0].StatusReason, "retire proposed") {
		t.Fatalf("rejected = %+v, want weak with the retire reason", rej)
	}
}

func writeLearned(t *testing.T, wd string, f evaluator.SkillFile) {
	t.Helper()
	if err := os.MkdirAll(evaluator.LearnedSkillsDir(wd), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(evaluator.LearnedSkillsDir(wd), f.ID+".md"), f.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
}
