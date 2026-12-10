package extensions

import (
	"context"
	"strings"
	"sync/atomic"
	"time"

	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/pkg/extension"
)

// gateManager is the manager whose StartupGateProviders are asked on every
// guarded call. Nil means no gate was ever registered, which is a plain host.
var gateManager atomic.Pointer[extension.Manager]

// gateCallTimeout bounds one StartupGate call. The method answers from memory
// by contract, so a call that is still running after this is wedged, and a
// wedged gate is closed.
var gateCallTimeout = 2 * time.Second

// RegisterStartupGate makes the host consult the loaded StartupGateProviders.
// It is safe to call after each load phase: providers are looked up per call,
// so one loaded later counts too. With no provider loaded it changes nothing,
// so a host without one is always open.
func RegisterStartupGate(mgr *extension.Manager) {
	if mgr == nil || len(extension.Capability[extension.StartupGateProvider](mgr)) == 0 {
		return
	}
	gateManager.Store(mgr)
	logging.Info("Extensions keep the host closed until they report ready")
}

// CurrentGate returns the merged state of every StartupGateProvider: open only
// when all of them are Ready, otherwise the first closed one in load order. A
// provider that panics or does not answer in time is closed with the reason
// "gate_unavailable". With no provider it is open.
func CurrentGate() extension.GateState {
	mgr := gateManager.Load()
	if mgr == nil {
		return extension.GateState{Ready: true}
	}
	for _, p := range extension.Capability[extension.StartupGateProvider](mgr) {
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
	unavailable := extension.GateState{
		Reason:  "gate_unavailable",
		Message: "The installation cannot confirm that it may be used right now.",
	}
	done := make(chan extension.GateState, 1)
	go func() {
		st, ok := guardValue("StartupGate", p.ExtensionInfo().ID, p.StartupGate)
		if !ok {
			st = unavailable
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
		return unavailable
	}
}
