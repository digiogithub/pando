package agent

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/db"
	"github.com/digiogithub/pando/internal/evaluator"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/prompt"
	"github.com/digiogithub/pando/internal/message"
)

func TestFirstUserRequest_SkipsNoticesAndSyntheticTurns(t *testing.T) {
	u := func(s string) message.Message {
		return message.Message{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: s}}}
	}
	hist := []message.Message{
		u("<system-update>\nScheduled task fired\n</system-update>"),
		u(prompt.GoalContinuationPromptHeader + "2 of 5\n..."),
		u("fix the crash in the parser"),
		u("now write docs"),
	}
	if got := firstUserRequest(hist, "later turn"); got != "fix the crash in the parser" {
		t.Fatalf("firstUserRequest = %q", got)
	}
	if got := firstUserRequest(nil, "explain the cache"); got != "explain the cache" {
		t.Fatalf("empty history must use the current turn, got %q", got)
	}
	if got := firstUserRequest(nil, "<system-update>\nx\n</system-update>"); got != "" {
		t.Fatalf("a harness notice is not a request, got %q", got)
	}
}

// classifyingAdapter exposes the evaluator with its real pattern classifier.
type classifyingAdapter struct{ svc *evaluator.EvaluatorService }

func (a classifyingAdapter) SelectVariant(_ context.Context, _, _ string, c []string) (string, error) {
	return c[0], nil
}
func (a classifyingAdapter) SessionSkills(ctx context.Context, sessionID, taskType string) ([]prompt.PromptEvaluatorSkill, error) {
	skills, err := a.svc.SessionSkills(ctx, sessionID, taskType)
	out := make([]prompt.PromptEvaluatorSkill, len(skills))
	for i, sk := range skills {
		out[i] = prompt.PromptEvaluatorSkill{Content: sk.Content}
	}
	return out, err
}
func (a classifyingAdapter) ClassifyTask(text string) string { return a.svc.ClassifyTask(text) }

// TestSystemPromptInjectsLearnedRulesOfTheSessionTaskType: the system prompt
// build passes the session's first request to the builder, so an approved rule
// typed "debug" reaches a debugging session (it used to be classified
// "general" because no request was passed) and not an explain session.
func TestSystemPromptInjectsLearnedRulesOfTheSessionTaskType(t *testing.T) {
	installCountingMemoryInjector(t)
	wd := t.TempDir()
	prevCfg := config.Get()
	config.SetForTests(&config.Config{WorkingDir: wd})
	t.Cleanup(func() { config.SetForTests(prevCfg) })
	t.Setenv("HOME", t.TempDir())

	conn, err := sql.Open("pando-sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.Exec(`
CREATE TABLE skill_library (id TEXT PRIMARY KEY, title TEXT NOT NULL, content TEXT NOT NULL, source_session_id TEXT, source_template_id TEXT, task_type TEXT NOT NULL DEFAULT 'general', usage_count INTEGER NOT NULL DEFAULT 0, success_rate REAL NOT NULL DEFAULT 0.0, is_active INTEGER NOT NULL DEFAULT 1, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, status TEXT NOT NULL DEFAULT 'legacy', confidence REAL NOT NULL DEFAULT 0.0, judge_model TEXT NOT NULL DEFAULT '', eval_count INTEGER NOT NULL DEFAULT 0, reward_total REAL NOT NULL DEFAULT 0.0);
CREATE TABLE session_skill_injections (session_id TEXT NOT NULL, skill_id TEXT NOT NULL, position INTEGER NOT NULL DEFAULT 0, injected_at INTEGER NOT NULL, task_type TEXT NOT NULL DEFAULT '', PRIMARY KEY (session_id, skill_id));`); err != nil {
		t.Fatal(err)
	}
	evalCfg := config.EvaluatorWithDefaults(config.EvaluatorConfig{Enabled: true, MaxSkills: 10})
	svc, err := evaluator.New(evalCfg, db.New(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	prompt.SetGlobalEvaluator(classifyingAdapter{svc: svc})
	t.Cleanup(func() { prompt.SetGlobalEvaluator(nil) })

	const rule = "RULE-DEBUG-REPRODUCE-WITH-A-FAILING-TEST-FIRST"
	f := evaluator.SkillFile{ID: "rule-debug", Title: rule, Status: evaluator.SkillStatusApproved, TaskType: "debug", Confidence: 0.9, Created: time.Now(), Content: rule}
	dir := evaluator.LearnedSkillsDir(wd)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rule-debug.md"), f.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}

	build := func(session, firstRequest, turn string) string {
		ctx := withUserRequest(sessionPromptCtx(session, turn), firstRequest)
		return buildSystemMessage(ctx, config.AgentCoder, models.ProviderAnthropic, "claude-sonnet-4-6", nil, nil, nil, "")
	}
	debug := build("ur-debug", "fix the crash when the config file is empty", "fix the crash when the config file is empty")
	if !strings.Contains(debug, rule) {
		t.Fatalf("debug rule missing from a debugging session:\n%s", debug)
	}
	if again := build("ur-debug", "fix the crash when the config file is empty", "explain what you changed"); again != debug {
		t.Fatal("system prompt moved between turns")
	}
	if explain := build("ur-explain", "explain how the session store works", "explain how the session store works"); strings.Contains(explain, rule) {
		t.Fatal("debug rule injected into an explain session")
	}
	// Without an explicit request the memory query (the first turn's text) is used.
	if mq := buildSystemMessage(sessionPromptCtx("ur-mq", "the parser panics on empty input, fix it"), config.AgentCoder, models.ProviderAnthropic, "claude-sonnet-4-6", nil, nil, nil, ""); !strings.Contains(mq, rule) {
		t.Fatal("memory-query fallback did not classify the session")
	}
}
