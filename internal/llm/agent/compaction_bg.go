package agent

import (
	"context"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/session"
)

// Background compaction at run end.
//
// When a run finishes with the context above a lower threshold than the
// in-loop auto-compact (default 0.70), the session is compacted right away: the
// provider prompt cache is still warm, so the summary request is cheap, and the
// user's next message does not pay for it. A new run on the same session cancels
// and waits for the compaction to release the run slot, so the two never race.

// contextUsage returns the used tokens and the window available for usage
// ratios (window minus the summary reservation, as in shouldCompact).
func (a *agent) contextUsage(sess session.Session) (used, available int64) {
	if a.provider == nil {
		return 0, 0
	}
	agentCfg, _ := agentConfig(a.agentName)
	window := agentCfg.ContextWindowOverride
	if window <= 0 {
		window = a.provider.Model().ContextWindow
	}
	if window <= 0 {
		return 0, 0
	}
	available = window - (summaryOutputReservationTokens + summaryToolOverheadTokens)
	if available <= 0 {
		available = window
	}
	return sess.PromptTokens + sess.CompletionTokens, available
}

// shouldCompactAtRunEnd reports whether a finished run should compact now.
func (a *agent) shouldCompactAtRunEnd(sess session.Session) bool {
	if globalNonInteractive {
		return false // the process exits right after the run
	}
	agentCfg, _ := agentConfig(a.agentName)
	threshold := config.ResolveRunEndCompactThreshold(agentCfg)
	if threshold <= 0 {
		return false
	}
	cfg := config.Get()
	if cfg == nil || !config.ResolveAutoCompact(a.agentName, cfg.AutoCompact, agentCfg) {
		return false
	}
	used, available := a.contextUsage(sess)
	if available <= 0 {
		return false
	}
	at := float64(available) * threshold
	// Under an absolute working-context budget the run-end trigger keeps its
	// ratio to the in-loop trigger (budget x runEnd / autoCompactThreshold).
	if budget := a.contextBudgetTokens(); budget > 0 {
		if capped := float64(budget) * threshold / autoCompactThresholdFor(agentCfg); capped < at {
			at = capped
		}
	}
	return float64(used) >= at
}

// startRunEndCompaction compacts the session in the background when usage is
// above the run-end threshold. Call it after the run released the session.
//
// The compaction owns the session's run slot (activeRequests) for its whole
// duration: it is acquired atomically before starting and skipped if anything
// else holds it. A new run, resume, summary or model switch sees it; new runs
// cancel it and wait until it released the slot.
func (a *agent) startRunEndCompaction(sessionID string) {
	sess, err := a.sessions.Get(context.Background(), sessionID)
	if err != nil || !a.shouldCompactAtRunEnd(sess) {
		return
	}
	if _, busy := a.activeRequests.Load(sessionID + "-summarize"); busy {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &activeRun{cancel: cancel, done: make(chan struct{}), background: true}
	if _, loaded := a.activeRequests.LoadOrStore(sessionID, run); loaded {
		cancel()
		return
	}

	a.runs.Add(1)
	go func() {
		defer a.runs.Done()
		defer run.markDone()
		defer cancel()
		defer a.unregisterRun(sessionID, run)
		defer logging.RecoverPanic("agent.runEndCompaction", nil)

		if err := a.compactContext(ctx, sessionID); err != nil {
			if ctx.Err() == nil {
				logging.Warn("run-end compaction failed", "sessionID", sessionID, "error", err)
			}
			return
		}
		a.emitAutoSummarizeDone(sessionID, nil)
		logging.Debug("run-end compaction done", "sessionID", sessionID)
	}()
}
