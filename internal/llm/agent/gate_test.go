package agent

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/digiogithub/pando/internal/hostgate"
	"github.com/digiogithub/pando/pkg/extension"
)

// TestAClosedGateRefusesEveryRun: Run, Resume and the summary all funnel
// through the same check, so a closed start-up gate stops each of them before
// any provider is looked up.
func TestAClosedGateRefusesEveryRun(t *testing.T) {
	SetGate(func(context.Context) error {
		return &extension.GateClosedError{State: extension.GateState{Reason: "signin_required"}}
	})
	t.Cleanup(func() { SetGate(nil) })

	a := &agent{}
	if _, err := a.Run(context.Background(), "s1", "hello"); !errors.Is(err, extension.ErrGateClosed) {
		t.Errorf("Run error = %v, want the gate refusal", err)
	}
	if _, err := a.SummarizeStream(context.Background(), "s1"); !errors.Is(err, extension.ErrGateClosed) {
		t.Errorf("SummarizeStream error = %v, want the gate refusal", err)
	}
}

// TestNoGateLeavesRunsAlone: with no check installed the run proceeds past the
// gate (here it stops at the missing model, which is what a plain host says).
func TestNoGateLeavesRunsAlone(t *testing.T) {
	SetGate(nil)
	a := &agent{}
	_, err := a.Run(context.Background(), "s1", "hello")
	if errors.Is(err, extension.ErrGateClosed) {
		t.Fatalf("Run error = %v, want no gate refusal on a host without a gate", err)
	}
}

// TestAnOpenGateLetsRunsThrough: a check that returns nil changes nothing.
func TestAnOpenGateLetsRunsThrough(t *testing.T) {
	SetGate(func(context.Context) error { return nil })
	t.Cleanup(func() { SetGate(nil) })
	a := &agent{}
	_, err := a.Run(context.Background(), "s1", "hello")
	if errors.Is(err, extension.ErrGateClosed) {
		t.Fatalf("Run error = %v, want no gate refusal while the gate is open", err)
	}
}

// TestAGateThatClosesCancelsTheRunInFlight: the run ends as if the user had
// cancelled it, and the session is free again.
func TestAGateThatClosesCancelsTheRunInFlight(t *testing.T) {
	var closed atomic.Bool
	hostgate.Set(func(context.Context) error {
		if closed.Load() {
			return errors.New("closed")
		}
		return nil
	})
	t.Cleanup(func() { hostgate.Set(nil) })

	g := newGatedMessages()
	g.calls.Store(1) // List blocks until the run's context ends.
	a := newResumeTestAgent(t)
	a.messages = g
	events, err := a.Run(context.Background(), "s-gate", "hello")
	if err != nil {
		t.Fatal(err)
	}
	waitEntered(t, g)
	closed.Store(true)
	drainEvents(t, events)
	waitIdle(t, a, "s-gate")
}
