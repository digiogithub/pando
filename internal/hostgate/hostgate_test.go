package hostgate

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

var errClosed = errors.New("closed")

func installSwitch(t *testing.T, closed bool) *atomic.Bool {
	t.Helper()
	var state atomic.Bool
	state.Store(closed)
	prev := pollInterval
	pollInterval = 5 * time.Millisecond
	Set(func(context.Context) error {
		if state.Load() {
			return errClosed
		}
		return nil
	})
	t.Cleanup(func() {
		Set(nil)
		waitFor(t, "the poller to stop", func() bool {
			watchMu.Lock()
			defer watchMu.Unlock()
			return !watching
		})
		pollInterval = prev
	})
	return &state
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestWithNoGateEverythingIsOpen(t *testing.T) {
	Set(nil)
	if err := Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	release := OnClose(func() { t.Error("fired with no gate") })
	defer release()
	watchMu.Lock()
	defer watchMu.Unlock()
	if watching {
		t.Fatal("a host with no gate must not poll")
	}
}

func TestOnCloseFiresOncePerClosure(t *testing.T) {
	closed := installSwitch(t, false)
	var n atomic.Int32
	release := OnClose(func() { n.Add(1) })
	defer release()

	closed.Store(true)
	waitFor(t, "the first closure", func() bool { return n.Load() == 1 })
	time.Sleep(10 * pollInterval)
	if got := n.Load(); got != 1 {
		t.Fatalf("fired %d times for one closure", got)
	}
	closed.Store(false)
	time.Sleep(10 * pollInterval)
	closed.Store(true)
	waitFor(t, "the second closure", func() bool { return n.Load() == 2 })
}

func TestOnCloseSeesAGateAlreadyClosed(t *testing.T) {
	installSwitch(t, true)
	var n atomic.Int32
	defer OnClose(func() { n.Add(1) })()
	waitFor(t, "the closure", func() bool { return n.Load() == 1 })
}

func TestOnCloseRegisteredBeforeTheGateIsInstalled(t *testing.T) {
	var n atomic.Int32
	defer OnClose(func() { n.Add(1) })()
	installSwitch(t, true)
	waitFor(t, "the closure", func() bool { return n.Load() == 1 })
}

func TestReleaseStopsTheCallback(t *testing.T) {
	closed := installSwitch(t, false)
	var n atomic.Int32
	OnClose(func() { n.Add(1) })()
	closed.Store(true)
	time.Sleep(10 * pollInterval)
	if n.Load() != 0 {
		t.Fatal("fired after release")
	}
}

func TestWaitOpen(t *testing.T) {
	closed := installSwitch(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 5*pollInterval)
	defer cancel()
	if err := WaitOpen(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("closed gate: err = %v, want the deadline", err)
	}
	closed.Store(false)
	if err := WaitOpen(context.Background()); err != nil {
		t.Fatal(err)
	}
}
