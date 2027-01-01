package extensions

import (
	"context"
	"errors"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/hostgate"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/pkg/extension"
)

// TestLoadStandaloneInstallsTheGate: a process without an app (the LLM proxy)
// enforces the gate of the extensions compiled into it.
func TestLoadStandaloneInstallsTheGate(t *testing.T) {
	dir := projectWithConfig(t, map[string]any{})
	if _, err := config.Load(dir, false, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		gateManager.Store(nil)
		hostgate.Set(nil)
		provider.SetGate(nil)
		provider.SetRequestDecorator(nil)
	})
	if err := hostgate.Check(context.Background()); err != nil {
		t.Fatalf("before loading: %v", err)
	}
	reg := extension.NewRegistry()
	gate := newGateExtension("gate.test", extension.GateState{Reason: "signin_required"})
	gate.info.License = extension.LicenseMIT
	reg.Register(gate)

	stop := loadStandalone(context.Background(), Options{Registry: reg})
	defer stop()
	if err := hostgate.Check(context.Background()); !errors.Is(err, extension.ErrGateClosed) {
		t.Fatalf("err = %v, want the gate refusal", err)
	}
	gate.state.Ready = true
	if err := hostgate.Check(context.Background()); err != nil {
		t.Fatalf("open gate: %v", err)
	}

	// At shutdown the extension goes first, and what is still running must not
	// find the host open.
	stop()
	if err := hostgate.Check(context.Background()); !errors.Is(err, extension.ErrGateClosed) {
		t.Fatalf("after unloading: %v, want the gate closed", err)
	}
}
