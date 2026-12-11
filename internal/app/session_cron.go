package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/agent"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/pubsub"
	"github.com/digiogithub/pando/internal/sessioncron"
)

// startSessionCron starts the in-process, session-scoped scheduler (cron_create
// & co, /loop). It is a no-op when the feature is disabled or the coder agent
// cannot start scheduled runs. Jobs are removed when their session is deleted and
// when the app shuts down.
func (app *App) startSessionCron(ctx context.Context) {
	if !config.SessionCronEnabled() || app.CoderAgent == nil {
		return
	}
	runner, ok := app.CoderAgent.(agent.ScheduledRunner)
	if !ok {
		return
	}
	svc := sessioncron.New(sessioncron.Options{
		IsBusy: func(sessionID string) bool {
			// Occupied covers run-end background compaction and runs still
			// unwinding, which a fire must wait for instead of cancelling.
			return runner.IsSessionOccupied(sessionID) || app.CoderAgent.IsSessionBusy(sessionID) || app.SessionBusyElsewhere(sessionID)
		},
		SessionExists: func(sessionID string) bool {
			if app.Sessions == nil {
				return true
			}
			_, err := app.Sessions.Get(ctx, sessionID)
			return err == nil
		},
		Fire: func(fireCtx context.Context, job sessioncron.Job) error {
			return app.fireSessionCron(fireCtx, runner, job)
		},
		OnError: func(job sessioncron.Job, err error) {
			logging.Warn("session cron: fire failed", "job", job.ID, "session", job.SessionID, "error", err)
		},
	})
	app.SessionCron = svc
	sessioncron.SetDefault(svc)
	svc.Start(ctx)

	if app.Sessions != nil {
		events := app.Sessions.Subscribe(ctx)
		go func() {
			for ev := range events {
				if ev.Type == pubsub.DeletedEvent && ev.Payload.ID != "" {
					svc.RemoveSession(ev.Payload.ID)
				}
			}
		}()
	}
}

// fireSessionCron delivers a due job: the run goes to the surface that owns the
// session (WebUI, ACP) through the resume registry so it streams live, and is
// started and drained here when no surface claims it (TUI, CLI).
func (app *App) fireSessionCron(ctx context.Context, runner agent.ScheduledRunner, job sessioncron.Job) error {
	notice := agent.FormatScheduledNotice(job.ID, job.Schedule, job.CreatedAt, job.Prompt)
	start := func(runCtx context.Context) (<-chan agent.AgentEvent, error) {
		// Jobs the run creates inherit this chain (depth and root expiry).
		runCtx = sessioncron.WithChain(runCtx, sessioncron.Chain{Depth: job.ChainDepth, RootExpiresAt: job.RootExpiresAt})
		return runner.RunScheduled(runCtx, job.SessionID, job.ID, notice)
	}
	var err error
	if taken, offerErr := app.ResumeHandlers.Offer(job.SessionID, start); taken {
		err = offerErr
	} else {
		var events <-chan agent.AgentEvent
		if events, err = start(ctx); err == nil {
			go func() {
				for range events {
				}
			}()
		}
	}
	if errors.Is(err, agent.ErrSessionBusy) || errors.Is(err, agent.ErrSessionBusyElsewhere) {
		return sessioncron.ErrBusy
	}
	if err != nil {
		return fmt.Errorf("start scheduled run: %w", err)
	}
	return nil
}

// stopSessionCron drops every job and stops the ticker.
func (app *App) stopSessionCron() {
	if app.SessionCron == nil {
		return
	}
	app.SessionCron.Stop()
	if sessioncron.Default() == app.SessionCron {
		sessioncron.SetDefault(nil)
	}
	app.SessionCron = nil
}
