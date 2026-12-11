package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/llm/agent"
	"github.com/digiogithub/pando/internal/sessioncron"
)

type fakeScheduledRunner struct {
	busy   map[string]bool
	runs   []string
	notice string
	chain  *sessioncron.Chain
}

func (f *fakeScheduledRunner) IsSessionOccupied(sessionID string) bool { return f.busy[sessionID] }

func (f *fakeScheduledRunner) RunScheduled(ctx context.Context, sessionID, taskID, notice string) (<-chan agent.AgentEvent, error) {
	if f.busy[sessionID] {
		return nil, agent.ErrSessionBusy
	}
	f.busy[sessionID] = true
	f.runs = append(f.runs, taskID)
	f.notice = notice
	f.chain = sessioncron.ChainFromContext(ctx)
	ch := make(chan agent.AgentEvent, 1)
	ch <- agent.AgentEvent{Type: agent.AgentEventTypeScheduledFire, SessionID: sessionID}
	close(ch)
	return ch, nil
}

func TestFireSessionCronDeliversThroughResumeRegistryWhenIdle(t *testing.T) {
	app := &App{ResumeHandlers: agent.NewResumeRegistry()}
	runner := &fakeScheduledRunner{busy: map[string]bool{}}
	var owned int
	app.ResumeHandlers.Register(agent.ResumePriorityFallback, func(sessionID string, start agent.ResumeStart) (bool, error) {
		owned++
		ch, err := start(context.Background())
		if err != nil {
			return true, err
		}
		for range ch {
		}
		return true, nil
	})
	job := sessioncron.Job{ID: "ab12cd34", SessionID: "s1", Schedule: "every 5 minutes", Prompt: "check"}
	if err := app.fireSessionCron(context.Background(), runner, job); err != nil {
		t.Fatal(err)
	}
	if owned != 1 || len(runner.runs) != 1 || !strings.Contains(runner.notice, "<system-update>") || !strings.Contains(runner.notice, "check") {
		t.Fatalf("owned=%d runs=%v notice=%q", owned, runner.runs, runner.notice)
	}
}

func TestFireSessionCronPassesChainToRun(t *testing.T) {
	app := &App{ResumeHandlers: agent.NewResumeRegistry()}
	runner := &fakeScheduledRunner{busy: map[string]bool{}}
	root := time.Now().Add(time.Hour)
	job := sessioncron.Job{ID: "x", SessionID: "s1", Prompt: "p", ChainDepth: 4, RootExpiresAt: root}
	if err := app.fireSessionCron(context.Background(), runner, job); err != nil {
		t.Fatal(err)
	}
	if runner.chain == nil || runner.chain.Depth != 4 || !runner.chain.RootExpiresAt.Equal(root) {
		t.Fatalf("run did not inherit the chain: %+v", runner.chain)
	}
}

func TestFireSessionCronBusyKeepsJobDue(t *testing.T) {
	app := &App{ResumeHandlers: agent.NewResumeRegistry()}
	runner := &fakeScheduledRunner{busy: map[string]bool{"s1": true}}
	err := app.fireSessionCron(context.Background(), runner, sessioncron.Job{ID: "x", SessionID: "s1", Prompt: "p"})
	if !errors.Is(err, sessioncron.ErrBusy) {
		t.Fatalf("want ErrBusy so the job stays due, got %v", err)
	}
}

func TestFireSessionCronWithoutSurfaceStartsAndDrains(t *testing.T) {
	app := &App{ResumeHandlers: agent.NewResumeRegistry()}
	runner := &fakeScheduledRunner{busy: map[string]bool{}}
	if err := app.fireSessionCron(context.Background(), runner, sessioncron.Job{ID: "x", SessionID: "s1", Prompt: "p"}); err != nil {
		t.Fatal(err)
	}
	if len(runner.runs) != 1 {
		t.Fatalf("run not started: %v", runner.runs)
	}
}

// End to end with the real scheduler: a due job waits while the session is busy
// and fires once it goes idle.
func TestSessionCronSchedulerWaitsForIdle(t *testing.T) {
	app := &App{ResumeHandlers: agent.NewResumeRegistry()}
	runner := &fakeScheduledRunner{busy: map[string]bool{"s1": true}}
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.Local)
	svc := sessioncron.New(sessioncron.Options{
		Now:    func() time.Time { return now },
		IsBusy: func(id string) bool { return runner.busy[id] },
		Fire: func(ctx context.Context, j sessioncron.Job) error {
			return app.fireSessionCron(ctx, runner, j)
		},
	})
	if _, err := svc.Create(sessioncron.CreateParams{SessionID: "s1", At: now.Add(2 * time.Minute), Prompt: "later"}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Minute)
	svc.Tick(context.Background())
	if len(runner.runs) != 0 {
		t.Fatal("fired while busy")
	}
	runner.busy["s1"] = false
	svc.Tick(context.Background())
	if len(runner.runs) != 1 || svc.Count("s1") != 0 {
		t.Fatalf("runs=%v left=%d", runner.runs, svc.Count("s1"))
	}
}
