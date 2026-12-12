package agent

import (
	"context"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/modelrouter"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/session"
)

// The voice profile is a per-run request for a low time to first token. It
// skips every optional step that runs before the provider call (context
// enrichment, persona auto-selection, Auto model routing, the tool trimmer and
// the <memories> block) but, unlike clean mode, keeps the system prompt and the
// tools, so the run can still act on the project.

type voiceRunKey struct{}

type voiceBaselineKey struct{}

// voiceRun is the context value of a voice run. It is bound to a session so the
// flag does not leak into sub-agent runs, which inherit the context but run in
// their own session.
type voiceRun struct {
	sessionID string
	model     models.ModelID
}

// WithVoiceProfile marks the next Run of sessionID as a voice run. model, when
// non-empty, answers this run only; the session's own model is not changed.
func WithVoiceProfile(ctx context.Context, sessionID string, model models.ModelID) context.Context {
	return context.WithValue(ctx, voiceRunKey{}, voiceRun{sessionID: sessionID, model: model})
}

func voiceRunFor(ctx context.Context, sessionID string) (voiceRun, bool) {
	if ctx == nil || sessionID == "" {
		return voiceRun{}, false
	}
	run, ok := ctx.Value(voiceRunKey{}).(voiceRun)
	return run, ok && run.sessionID == sessionID
}

func isVoiceRun(ctx context.Context, sessionID string) bool {
	_, ok := voiceRunFor(ctx, sessionID)
	return ok
}

// startVoiceBaseline records the session's snapshot baseline in the background.
// The returned context carries its completion: tools wait for it, so the
// baseline still predates every change the run makes.
func (a *agent) startVoiceBaseline(ctx context.Context, sessionID string) context.Context {
	done := make(chan struct{})
	// Counted as part of the run so shutdown waits for it too.
	a.runs.Add(1)
	go func() {
		defer a.runs.Done()
		defer close(done)
		defer logging.RecoverPanic("agent.voiceBaseline", nil)
		session.EnsureSnapshotBaseline(context.WithoutCancel(ctx), sessionID)
	}()
	return context.WithValue(ctx, voiceBaselineKey{}, (<-chan struct{})(done))
}

// waitVoiceBaseline blocks until the baseline started by startVoiceBaseline is
// recorded or ctx is cancelled. It returns at once on any other run.
func waitVoiceBaseline(ctx context.Context) {
	done, _ := ctx.Value(voiceBaselineKey{}).(<-chan struct{})
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// recordTurnSnapshot records the files a turn changed. On a voice run it first
// waits, off the caller's path, for the baseline the delta is measured against.
func (a *agent) recordTurnSnapshot(ctx context.Context, sessionID, description string) {
	done, _ := ctx.Value(voiceBaselineKey{}).(<-chan struct{})
	if done == nil {
		session.RecordSnapshot(sessionID, description)
		return
	}
	a.runs.Add(1)
	go func() {
		defer a.runs.Done()
		<-done
		session.RecordSnapshot(sessionID, description)
	}()
}

// beginVoiceTurn applies the run's voice model as a turn-scoped override. The
// returned function restores the previous one; changed reports whether the
// history was last answered by another model. A model that cannot serve the
// turn is skipped with a warning and the session's model answers.
func beginVoiceTurn(run voiceRun, priorMsgs []message.Message, hasAttachments bool) (restore func(), changed bool) {
	restore = func() {}
	if run.model == "" {
		return restore, false
	}
	if err := config.ErrIfModelSelectionLocked(); err != nil {
		logging.Debug("voice: model selection is locked, keeping the session model", "model", run.model)
		return restore, false
	}
	usable, skipped := modelrouter.FilterCandidates(
		[]models.ModelID{run.model}, modelrouter.DefaultLookup(config.Get()),
		hasAttachments, int(estimateMessagesTokens(priorMsgs)))
	if len(usable) == 0 {
		logging.Warn("voice: model not usable, keeping the session model",
			"session_id", run.sessionID, "model", string(run.model), "reason", skipped[run.model])
		return restore, false
	}

	prev := SessionLLMOverridesFor(run.sessionID).Model
	setAutoTurnModelOverride(run.sessionID, run.model)
	restore = func() {
		// Keep a switch somebody made during the turn (pando_setup, the user).
		if SessionLLMOverridesFor(run.sessionID).Model == run.model {
			setAutoTurnModelOverride(run.sessionID, prev)
		}
	}
	last := lastAssistantModel(priorMsgs)
	return restore, last != "" && last != run.model
}
