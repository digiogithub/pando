package evaluator_test

import (
	"context"
	"fmt"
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

// promptAdapter exposes the evaluator to the prompt builder the way
// internal/app does, with the real (pattern) task classifier.
type promptAdapter struct{ svc *evaluator.EvaluatorService }

func (a promptAdapter) SelectVariant(ctx context.Context, sid, section string, c []string) (string, error) {
	return a.svc.SelectVariant(ctx, sid, section, c)
}
func (a promptAdapter) SessionSkills(ctx context.Context, sid, taskType string) ([]prompt.PromptEvaluatorSkill, error) {
	sk, err := a.svc.SessionSkills(ctx, sid, taskType)
	out := make([]prompt.PromptEvaluatorSkill, len(sk))
	for i, s := range sk {
		out[i] = prompt.PromptEvaluatorSkill{Content: s.Content}
	}
	return out, err
}
func (a promptAdapter) ClassifyTask(text string) string { return a.svc.ClassifyTask(text) }

// debugRuleJudge proposes one debug rule.
type debugRuleJudge struct{ rule string }

func (j *debugRuleJudge) SendMessages(context.Context, []message.Message, []tools.BaseTool) (*provider.ProviderResponse, error) {
	return &provider.ProviderResponse{
		Content: fmt.Sprintf(`{"reasoning":"the user had to correct the fix","key_points":["a"],"new_skill":%q,"task_type":"debug","confidence":0.85}`, j.rule),
		Usage:   provider.TokenUsage{InputTokens: 100, OutputTokens: 20},
	}, nil
}
func (j *debugRuleJudge) StreamResponse(context.Context, []message.Message, []tools.BaseTool) <-chan provider.ProviderEvent {
	return nil
}
func (j *debugRuleJudge) Model() models.Model { return models.Model{ID: "debug-judge"} }

const ruleReproduceFirst = "Reproduce a reported crash with a failing test before changing code, because the first fix missed the real cause."

// TestLearningLoop_EndToEnd: a corrected session is judged, the judge's rule
// becomes a pending proposal, a human approves it, and the next session whose
// first request is of the rule's task type gets it in its system prompt;
// sessions of other task types do not, and a session's prompt does not move
// when later turns would classify differently.
func TestLearningLoop_EndToEnd(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	prevCfg := config.Get()
	config.SetForTests(&config.Config{WorkingDir: wd})
	t.Cleanup(func() { config.SetForTests(prevCfg) })

	conn, q := setupTestDB(t)
	ctx := context.Background()
	addSession(t, conn, "src", "", 2, time.Hour)
	msgs := []message.Message{
		um("fix the crash in the tokenizer"), am("patched the nil check"),
		um("wrong, it still panics on empty input"), am("fixed the real cause"),
	}
	svc := newSvc(t, q, msgs, func(c *config.EvaluatorConfig) {
		withCorrections(c)
		c.TaskPatterns = config.EvaluatorWithDefaults(config.EvaluatorConfig{}).TaskPatterns
	})
	svc.SetWorkDir(wd)
	setJudge(svc, &debugRuleJudge{rule: ruleReproduceFirst})

	// 1. Session -> judge (triggered by the correction) -> pending proposal.
	res, err := svc.EvaluateNow(ctx, "src", evalOpts())
	if err != nil || !res.Judged {
		t.Fatalf("source session not judged: %+v %v", res, err)
	}
	files := learnedFiles(t, wd)
	if len(files) != 1 || files[0].Status != evaluator.SkillStatusPending || files[0].TaskType != "debug" {
		t.Fatalf("want one pending debug proposal, got %+v", files)
	}

	prompt.SetGlobalEvaluator(promptAdapter{svc: svc})
	t.Cleanup(func() { prompt.SetGlobalEvaluator(nil) })
	build := func(sessionID, request string) string {
		t.Helper()
		bctx := context.WithValue(ctx, prompt.SessionIDKey, sessionID)
		out, err := prompt.BuildPrompt(bctx, config.AgentCoder, models.ProviderAnthropic, nil,
			prompt.WithModel("claude-sonnet-4-6"), prompt.WithUserRequest(request))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	// 2. Pending: never injected.
	if p := build("pending-1", "fix the panic in the lexer"); strings.Contains(p, ruleReproduceFirst) {
		t.Fatal("pending proposal injected")
	}

	// 3. Human approval.
	if _, err := svc.ReviewSkill(ctx, files[0].ID, evaluator.SkillStatusApproved); err != nil {
		t.Fatal(err)
	}

	// 4. Next debug session gets it; frozen for the session.
	next := build("next-debug", "fix the panic in the lexer")
	if !strings.Contains(next, "## Learned Optimization Rules") || !strings.Contains(next, ruleReproduceFirst) {
		t.Fatalf("approved debug rule missing from the next debug session's prompt:\n%s", next)
	}
	if again := build("next-debug", "explain the scheduler"); again != next {
		t.Fatal("prompt changed when a later turn classified differently")
	}

	// 5. A session of another task type does not get it.
	if other := build("next-explain", "explain how the scheduler works"); strings.Contains(other, ruleReproduceFirst) {
		t.Fatal("debug rule injected into an explain session")
	}

	// 6. A goal session is classified by its objective, not its boilerplate.
	goal := prompt.GoalInitialPromptHeader + "\n\nYou are in GOAL MODE.\n\n## Your Objective\nfix the crash on startup\n\n## How Goal Mode Works\n1. explain your plan"
	if g := build("next-goal", goal); !strings.Contains(g, ruleReproduceFirst) {
		t.Fatal("goal session with a debug objective did not get the debug rule")
	}
}
