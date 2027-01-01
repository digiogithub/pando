// Package hostgate is the process-wide view of the start-up gate for the
// subsystems that do work on their own, outside the agent loop and the HTTP
// API: the MCP tool dispatch, the LLM proxy, Mesnada task spawns and the
// embedders.
//
// It is a leaf package so that any of them can ask without importing the
// extension host. The host installs the check when an extension keeps a gate
// (see extensions.RegisterStartupGate); with none installed every call here is
// one atomic load and the gate is open.
package hostgate

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

var check atomic.Pointer[func(ctx context.Context) error]

// pollInterval is how often the gate is asked while something in flight has to
// stop when it closes. The gate answers from memory, so asking is cheap.
var pollInterval = time.Second

// Set installs the gate check. It returns nil while the gate is open and the
// refusal otherwise. Nil removes it, which is exactly a host with no gate.
func Set(fn func(ctx context.Context) error) {
	if fn == nil {
		check.Store(nil)
		return
	}
	check.Store(&fn)
	watchMu.Lock()
	defer watchMu.Unlock()
	startPollLocked()
}

// Check returns nil when work may start and the refusal when the gate is closed.
func Check(ctx context.Context) error {
	if fn := check.Load(); fn != nil {
		return (*fn)(ctx)
	}
	return nil
}

// WaitOpen blocks until the gate is open or ctx ends, and returns ctx's error in
// the latter case. Background work that runs once at start-up uses it, so a gate
// that opens later does not leave that work undone.
func WaitOpen(ctx context.Context) error {
	for Check(ctx) != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
	return nil
}

type watch struct {
	onClose func()
	// fired is true once onClose ran for the current closure. It is only
	// touched by the poller.
	fired bool
}

var (
	watchMu  sync.Mutex
	watches  = map[*watch]struct{}{}
	watching bool
)

// OnClose runs fn in its own goroutine when the gate closes, once per closure,
// until release is called. A gate that is already closed counts, so a caller
// that checked the gate just before registering cannot miss it. release does
// not wait for an fn that is already running. It may be called before the gate
// is installed; with none installed nothing is polled.
func OnClose(fn func()) (release func()) {
	w := &watch{onClose: fn}
	watchMu.Lock()
	watches[w] = struct{}{}
	startPollLocked()
	watchMu.Unlock()
	return func() {
		watchMu.Lock()
		delete(watches, w)
		watchMu.Unlock()
	}
}

// startPollLocked starts the poller when there is a gate and something to tell.
func startPollLocked() {
	if watching || len(watches) == 0 || check.Load() == nil {
		return
	}
	watching = true
	go poll()
}

// poll asks the gate until nothing is registered or the gate is removed.
func poll() {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for range ticker.C {
		closed := Check(context.Background()) != nil
		watchMu.Lock()
		if len(watches) == 0 || check.Load() == nil {
			watching = false
			watchMu.Unlock()
			return
		}
		for w := range watches {
			if closed && !w.fired {
				go w.onClose()
			}
			w.fired = closed
		}
		watchMu.Unlock()
	}
}
