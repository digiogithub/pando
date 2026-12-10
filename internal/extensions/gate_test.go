package extensions

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/digiogithub/pando/pkg/extension"
)

type gateExtension struct {
	info  extension.Info
	state extension.GateState
	// panics makes StartupGate panic; block makes it never return.
	panics bool
	block  chan struct{}
}

func (e *gateExtension) ExtensionInfo() extension.Info { return e.info }
func (e *gateExtension) StartupGate() extension.GateState {
	if e.panics {
		panic("broken gate")
	}
	if e.block != nil {
		<-e.block
	}
	return e.state
}

func newGateExtension(id extension.ID, state extension.GateState) *gateExtension {
	e := &gateExtension{info: extension.Info{ID: id, Name: string(id), Version: "1"}, state: state}
	e.info.New = func() extension.Extension { return e }
	return e
}

func registerGate(t *testing.T, exts ...extension.Extension) {
	t.Helper()
	mgr := quietManagerWith(t, exts...)
	if err := mgr.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	RegisterStartupGate(mgr)
	t.Cleanup(func() { gateManager.Store(nil) })
}

// TestAHostWithNoGateIsAlwaysOpen: with no provider loaded nothing is
// registered and every check passes, so a build without such an extension is
// untouched.
func TestAHostWithNoGateIsAlwaysOpen(t *testing.T) {
	gateManager.Store(nil)
	plain := quietManagerWith(t, newOverlayExtension("policy.test", extension.ConfigOverlay{}))
	if err := plain.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	RegisterStartupGate(plain)
	if gateManager.Load() != nil {
		t.Fatal("a gate was registered with no provider loaded")
	}
	if err := GateCheck(context.Background()); err != nil {
		t.Errorf("GateCheck = %v, want open", err)
	}
	if !CurrentGate().Ready {
		t.Error("CurrentGate is closed with no provider")
	}
}

// TestTheGateIsOpenOnlyWhenEveryProviderIsReady: restrictive merge, the first
// closed provider in load order supplies the reason.
func TestTheGateIsOpenOnlyWhenEveryProviderIsReady(t *testing.T) {
	registerGate(t,
		newGateExtension("gate.a", extension.GateState{Ready: true}),
		newGateExtension("gate.b", extension.GateState{Reason: "signin_required", Message: "Sign in."}),
		newGateExtension("gate.c", extension.GateState{Reason: "licence_required"}),
	)
	st := CurrentGate()
	if st.Ready || st.Reason != "signin_required" {
		t.Fatalf("CurrentGate = %+v, want closed with the first closed provider's reason", st)
	}
	err := GateCheck(context.Background())
	var closed *extension.GateClosedError
	if !errors.As(err, &closed) || !errors.Is(err, extension.ErrGateClosed) {
		t.Fatalf("GateCheck = %v, want a GateClosedError", err)
	}
	if closed.State.Message != "Sign in." {
		t.Errorf("state message = %q", closed.State.Message)
	}
}

// TestAClosedGateWithoutAReasonStillCarriesOne: a frontend branches on the
// reason, so an extension that forgot to set it gets "closed", not "".
func TestAClosedGateWithoutAReasonStillCarriesOne(t *testing.T) {
	registerGate(t, newGateExtension("gate.a", extension.GateState{}))
	if st := CurrentGate(); st.Ready || st.Reason != "closed" {
		t.Fatalf("CurrentGate = %+v, want closed with a default reason", st)
	}
}

// TestAGateThatPanicsIsClosed: a gate that opens when it fails would defeat its
// purpose.
func TestAGateThatPanicsIsClosed(t *testing.T) {
	broken := newGateExtension("gate.broken", extension.GateState{Ready: true})
	broken.panics = true
	registerGate(t, broken)
	if st := CurrentGate(); st.Ready || st.Reason != "gate_unavailable" {
		t.Fatalf("CurrentGate = %+v, want closed as gate_unavailable", st)
	}
}

// TestAGateThatDoesNotAnswerIsClosed: the call is bounded.
func TestAGateThatDoesNotAnswerIsClosed(t *testing.T) {
	prev := gateCallTimeout
	gateCallTimeout = 20 * time.Millisecond
	t.Cleanup(func() { gateCallTimeout = prev })

	stuck := newGateExtension("gate.stuck", extension.GateState{Ready: true})
	stuck.block = make(chan struct{})
	t.Cleanup(func() { close(stuck.block) })
	registerGate(t, stuck)

	if st := CurrentGate(); st.Ready || st.Reason != "gate_unavailable" {
		t.Fatalf("CurrentGate = %+v, want closed as gate_unavailable", st)
	}
}

// TestTheGateFollowsTheProvider: the state is asked on every call, so a
// provider that becomes ready opens the host with no restart.
func TestTheGateFollowsTheProvider(t *testing.T) {
	ext := newGateExtension("gate.a", extension.GateState{Reason: "signin_required"})
	registerGate(t, ext)
	if GateCheck(context.Background()) == nil {
		t.Fatal("the gate was open while the provider was closed")
	}
	ext.state = extension.GateState{Ready: true}
	if err := GateCheck(context.Background()); err != nil {
		t.Errorf("GateCheck = %v after the provider became ready", err)
	}
}

// TestAnActionOutsideTheExtensionRoutesIsDropped: only /api/ext/ stays open
// while the gate is closed, so an action pointing elsewhere could never run and
// is not offered.
func TestAnActionOutsideTheExtensionRoutesIsDropped(t *testing.T) {
	registerGate(t, newGateExtension("gate.a", extension.GateState{
		Reason: "signin_required",
		Action: &extension.GateAction{Label: "Sign in", Route: "/api/v1/sessions"},
	}))
	if st := CurrentGate(); st.Action != nil {
		t.Fatalf("action = %+v, want it dropped", st.Action)
	}

	ext := newGateExtension("gate.b", extension.GateState{
		Reason: "signin_required",
		Action: &extension.GateAction{Label: "Sign in", Route: "/api/ext/control/login"},
	})
	registerGate(t, ext)
	if st := CurrentGate(); st.Action == nil || st.Action.Route != "/api/ext/control/login" {
		t.Fatalf("action = %+v, want the extension's own route kept", st.Action)
	}
}
