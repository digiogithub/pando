package extensions

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/digiogithub/pando/internal/hostgate"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/pkg/extension"
)

// gateManager is the manager whose StartupGateProviders are asked on every
// guarded call. It stays set after the extensions are unloaded. Nil means no gate was ever registered, which is a plain host.
var gateManager atomic.Pointer[extension.Manager]

// gateCallTimeout bounds one StartupGate call. The method answers from memory
// by contract, so a call that is still running after this is wedged, and a
// wedged gate is closed.
var gateCallTimeout = 2 * time.Second

// gateUnavailable is the state of a gate that cannot answer.
var gateUnavailable = extension.GateState{
	Reason:  "gate_unavailable",
	Message: "The installation cannot confirm that it may be used right now.",
}

// RegisterStartupGate makes the host consult the loaded StartupGateProviders.
// It is safe to call after each load phase: providers are looked up per call,
// so one loaded later counts too. With no provider loaded it changes nothing,
// so a host without one is always open.
func RegisterStartupGate(mgr *extension.Manager) {
	if mgr == nil || len(extension.Capability[extension.StartupGateProvider](mgr)) == 0 {
		return
	}
	gateManager.Store(mgr)
	// The subsystems that work outside the agent loop and the HTTP API.
	hostgate.Set(GateCheck)
	logging.Info("Extensions keep the host closed until they report ready")
}

// CurrentGate returns the merged state of every StartupGateProvider: open only
// when all of them are Ready, otherwise the first closed one in load order. A
// provider that panics or does not answer in time is closed with the reason
// "gate_unavailable". A host where no provider was ever loaded is open.
func CurrentGate() extension.GateState {
	mgr := gateManager.Load()
	if mgr == nil {
		return extension.GateState{Ready: true}
	}
	providers := extension.Capability[extension.StartupGateProvider](mgr)
	if len(providers) == 0 {
		// A gate was registered and its extension is gone, which happens at
		// shutdown: what is still running must not find the host open.
		return gateUnavailable
	}
	for _, p := range providers {
		if st := askGate(p); !st.Ready {
			return st
		}
	}
	return extension.GateState{Ready: true}
}

// GateCheck is the guard the host's surfaces call before doing work. It returns
// nil when the gate is open and a *extension.GateClosedError when it is closed.
// It is cheap and safe to call on every request, run and provider call.
func GateCheck(context.Context) error {
	if st := CurrentGate(); !st.Ready {
		return &extension.GateClosedError{State: st}
	}
	return nil
}

// askGate calls one provider with panic containment and a deadline, failing
// closed in both cases.
func askGate(p extension.StartupGateProvider) extension.GateState {
	done := make(chan extension.GateState, 1)
	go func() {
		st, ok := guardValue("StartupGate", p.ExtensionInfo().ID, p.StartupGate)
		if !ok {
			st = gateUnavailable
		}
		done <- st
	}()
	select {
	case st := <-done:
		if !st.Ready && st.Reason == "" {
			st.Reason = "closed"
		}
		if st.Action != nil && !strings.HasPrefix(st.Action.Route, "/api/ext/") {
			// Only the extension's own routes are open while the gate is
			// closed; an action pointing elsewhere could never run.
			logging.Warn("Extension gate action ignored: its route is not under /api/ext/",
				"extension", ownerName(p.ExtensionInfo().ID), "route", st.Action.Route)
			st.Action = nil
		}
		return st
	case <-time.After(gateCallTimeout):
		logging.Error("Extension StartupGate did not answer in time; treating the gate as closed",
			"extension", ownerName(p.ExtensionInfo().ID))
		return gateUnavailable
	}
}

// RunGateAction runs the step a closed gate offers, in this process: it POSTs to
// the extension's own route exactly as the WebUI does over HTTP, for the
// surfaces (the TUI) that have no HTTP hop. Only a route under /api/ext/ runs,
// the same rule that decides which routes stay open while the gate is closed.
// A status of 400 or more is returned as an error carrying the body.
func RunGateAction(ctx context.Context, route string) error {
	if !strings.HasPrefix(route, ExtRoutePrefix) {
		return fmt.Errorf("gate action %q is not an extension route", route)
	}
	mgr := gateManager.Load()
	if mgr == nil {
		return fmt.Errorf("no extension keeps the host closed")
	}
	mux := http.NewServeMux()
	RegisterRoutes(mgr, mux)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, route, strings.NewReader("{}"))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	rec := &gateRecorder{header: http.Header{}, status: http.StatusOK}
	mux.ServeHTTP(rec, req)
	if rec.status >= 400 {
		msg := strings.TrimSpace(rec.body.String())
		if msg == "" {
			msg = http.StatusText(rec.status)
		}
		return fmt.Errorf("%s: %s", route, msg)
	}
	return nil
}

// gateRecorder is the smallest http.ResponseWriter that keeps what a handler
// wrote; httptest is not imported into non-test code.
type gateRecorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *gateRecorder) Header() http.Header         { return r.header }
func (r *gateRecorder) WriteHeader(status int)      { r.status = status }
func (r *gateRecorder) Write(b []byte) (int, error) { return r.body.Write(b) }

// HasGate reports whether any extension keeps a start-up gate on this host. A
// surface that polls the gate does so only when there is one, so a plain host
// pays nothing for it.
func HasGate() bool { return gateManager.Load() != nil }
