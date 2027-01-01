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
	"encoding/json"
	"errors"
	"net/http"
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
	// since is the poll count when the watch was registered: a sample taken
	// before that says nothing about it.
	since uint64
}

var (
	watchMu  sync.Mutex
	watches  = map[*watch]struct{}{}
	watching bool
	samples  uint64
)

// OnClose runs fn in its own goroutine when the gate closes, once per closure,
// until release is called. A gate that is already closed counts, so a caller
// that checked the gate just before registering cannot miss it. release does
// not wait for an fn that is already running. It may be called before the gate
// is installed; with none installed nothing is polled.
func OnClose(fn func()) (release func()) {
	watchMu.Lock()
	w := &watch{onClose: fn, since: samples}
	watches[w] = struct{}{}
	startPollLocked()
	watchMu.Unlock()
	return func() {
		watchMu.Lock()
		delete(watches, w)
		watchMu.Unlock()
	}
}

// closedError is the cancellation cause of a context a closing gate ended.
type closedError struct{ refusal error }

func (e *closedError) Error() string { return e.refusal.Error() }
func (e *closedError) Unwrap() error { return e.refusal }

// Context returns a context that ends when the gate closes, for work in flight.
// Refusal tells that end apart from any other. Call release when the work ends.
func Context(parent context.Context) (ctx context.Context, release func()) {
	ctx, cancel := context.WithCancelCause(parent)
	stop := OnClose(func() {
		// The gate may have opened again since: the work is cut all the same,
		// because it ran while the gate was closed.
		err := Check(context.Background())
		if err == nil {
			err = errClosedMeanwhile
		}
		cancel(&closedError{refusal: err})
	})
	return ctx, func() {
		stop()
		cancel(nil)
	}
}

var errClosedMeanwhile = errors.New("the installation stopped being available while this was running")

// Refusal returns the gate's refusal when a closing gate is what ended ctx, and
// nil otherwise.
func Refusal(ctx context.Context) error {
	var ce *closedError
	if errors.As(context.Cause(ctx), &ce) {
		return ce.refusal
	}
	return nil
}

// Middleware refuses the requests that guarded selects while the gate is
// closed, and ends the ones in flight when it closes. The status is 403: a 401
// would make a client ask for other credentials, and a 5xx would make it retry.
func Middleware(guarded func(*http.Request) bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !guarded(r) {
			next.ServeHTTP(w, r)
			return
		}
		if err := Check(r.Context()); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		ctx, release := Context(r.Context())
		defer release()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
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
		watchMu.Lock()
		samples++
		current := samples
		watchMu.Unlock()
		closed := Check(context.Background()) != nil
		watchMu.Lock()
		if len(watches) == 0 || check.Load() == nil {
			watching = false
			watchMu.Unlock()
			return
		}
		for w := range watches {
			if w.since >= current {
				continue // registered after this sample was taken
			}
			if closed && !w.fired {
				go w.onClose()
			}
			w.fired = closed
		}
		watchMu.Unlock()
	}
}
