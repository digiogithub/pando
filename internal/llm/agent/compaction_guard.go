package agent

import (
	"context"

	"github.com/digiogithub/pando/internal/logging"
)

// Compaction progress guard.
//
// A model whose fixed overhead (system prompt + tool schemas) sits near the
// auto-compact threshold gets a summary that cannot bring the context below it:
// every step then compacts again, burning requests without ever freeing space.
// The guard is per run. It (a) refuses a new compaction until enough new
// messages and tokens arrived since the last boundary and (b) stops compacting
// for the rest of the run when a compaction did not shrink the context clearly
// below the trigger, leaving the front-trim fallback and the hard limit to deal
// with an oversized history.
const (
	// minMessagesBetweenCompactions is how many messages must follow a boundary
	// before the next compaction is considered.
	minMessagesBetweenCompactions = 4
	// compactionMarginDiv: a compaction must end below trigger - trigger/Div.
	compactionMarginDiv = 10
	// minGrowthDiv: required growth since the boundary, as trigger/Div tokens.
	minGrowthDiv = 20
)

type compactionGuard struct {
	compactions    int
	disabled       bool
	msgsAtBoundary int
	postTokens     int64
}

type compactionGuardKey struct{}

func withCompactionGuard(ctx context.Context, g *compactionGuard) context.Context {
	return context.WithValue(ctx, compactionGuardKey{}, g)
}

// compactionGuardFrom returns the run's guard, or nil (nil is permissive).
func compactionGuardFrom(ctx context.Context) *compactionGuard {
	g, _ := ctx.Value(compactionGuardKey{}).(*compactionGuard)
	return g
}

// allow reports whether another compaction may run. histLen is the current
// number of messages in the active history, used the current context size and
// trigger the size at which compaction fires.
func (g *compactionGuard) allow(histLen int, used, trigger int64) bool {
	if g == nil {
		return true
	}
	if g.disabled {
		return false
	}
	if g.compactions == 0 {
		return true
	}
	if histLen-g.msgsAtBoundary < minMessagesBetweenCompactions {
		return false
	}
	minGrowth := trigger / minGrowthDiv
	if minGrowth < 256 {
		minGrowth = 256
	}
	return used-g.postTokens >= minGrowth
}

// record notes a finished compaction. preUsed is the context size that
// triggered it, preEstimate/postEstimate the heuristic size of the history
// before and after (their difference to preUsed is the fixed overhead), and
// postLen the message count after the boundary.
func (g *compactionGuard) record(preUsed, preEstimate, postEstimate, trigger int64, postLen int) {
	if g == nil {
		return
	}
	overhead := preUsed - preEstimate
	if overhead < 0 {
		overhead = 0
	}
	post := postEstimate + overhead
	g.compactions++
	g.msgsAtBoundary = postLen
	g.postTokens = post
	if g.disabled {
		return
	}
	if post >= preUsed || (trigger > 0 && post >= trigger-trigger/compactionMarginDiv) {
		g.disabled = true
		logging.Warn("auto-compaction is not freeing enough context (fixed overhead near the limit); disabling it for this run",
			"before", preUsed, "after", post, "trigger", trigger)
	}
}

// autoCompactAt returns the auto-compaction trigger in tokens (0 when off).
func (a *agent) autoCompactAt() int64 {
	at, _, _, _, ok := a.compactionTrigger()
	if !ok {
		return 0
	}
	return at
}

// emitAutoSummarizeDone announces a finished automatic compaction with the same
// Summarize/Done event a manual summary ends with, so UIs and tests can observe
// it. Progress is left empty: the status messages already narrate the step and
// consumers that print Progress would repeat them.
func (a *agent) emitAutoSummarizeDone(sessionID string, eventCh chan<- AgentEvent) {
	ev := AgentEvent{Type: AgentEventTypeSummarize, SessionID: sessionID, Done: true}
	a.publishEvent(ev)
	if eventCh != nil {
		select {
		case eventCh <- ev:
		default:
		}
	}
}
