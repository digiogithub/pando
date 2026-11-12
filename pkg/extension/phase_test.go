package extension

import (
	"context"
	"strings"
	"testing"
)

// countOf counts the calls in log that equal call.
func countOf(log []string, call string) int {
	n := 0
	for _, c := range log {
		if c == call {
			n++
		}
	}
	return n
}

// TestLoadPhaseLoadsConfigExtensionsDependenciesAndLicenseFirst covers CORE-20:
// the configuration phase brings in what a PhaseConfig extension needs (its
// dependencies and the license gate) and nothing else, and the later Load
// loads the rest without provisioning anything twice.
func TestLoadPhaseLoadsConfigExtensionsDependenciesAndLicenseFirst(t *testing.T) {
	var log []string
	reg := NewRegistry()
	registerLicenser(reg, "license.corp", func(l *licenser) {
		l.allow = map[ID]bool{"control.corp": true, "store.corp": true, "memory.corp": true}
	})
	registerRecorder(reg, "store.corp", &log, func(r *recorder) { r.info.License = LicenseEnterprise })
	registerRecorder(reg, "control.corp", &log, func(r *recorder) {
		r.info.License = LicenseEnterprise
		r.info.Phase = PhaseConfig
		r.info.RequiresExtensions = []ID{"store.corp"}
	})
	registerRecorder(reg, "memory.corp", &log, func(r *recorder) { r.info.License = LicenseEnterprise })
	registerRecorder(reg, "tools.mit", &log, nil)

	m := quietManager(reg, Options{Entries: map[string]Entry{
		"control.corp": {Enabled: true},
		"store.corp":   {Enabled: true},
		"memory.corp":  {Enabled: true},
	}})
	if !m.HasPhase(PhaseConfig) {
		t.Fatal("HasPhase(PhaseConfig) = false with a PhaseConfig extension registered")
	}
	if err := m.LoadPhase(context.Background(), PhaseConfig); err != nil {
		t.Fatalf("LoadPhase: %v", err)
	}
	for _, id := range []ID{"license.corp", "store.corp", "control.corp"} {
		if !m.Loaded(id) {
			t.Errorf("%s not loaded in the configuration phase", id)
		}
	}
	for _, id := range []ID{"memory.corp", "tools.mit"} {
		if m.Loaded(id) {
			t.Errorf("%s loaded in the configuration phase; it is a default-phase extension", id)
		}
	}

	if err := m.Load(context.Background()); err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, id := range []ID{"memory.corp", "tools.mit"} {
		if !m.Loaded(id) {
			t.Errorf("%s not loaded by the default phase", id)
		}
	}
	for _, id := range []string{"control.corp", "store.corp"} {
		if n := countOf(log, "provision:"+id); n != 1 {
			t.Errorf("%s provisioned %d times, want once", id, n)
		}
	}
	// Start order is load order, so configuration-phase extensions start
	// first, and still after the app is built.
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	starts := strings.Join(filterPrefix(log, "start:"), ",")
	if !strings.HasPrefix(starts, "start:store.corp,start:control.corp") {
		t.Errorf("start order = %s, want the configuration phase first", starts)
	}
}

func filterPrefix(log []string, prefix string) []string {
	var out []string
	for _, c := range log {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

// TestReconfigureDecidesTheDefaultPhase: an overlay applied after the
// configuration phase may enable, disable and configure the rest, which is
// the point of loading in two phases.
func TestReconfigureDecidesTheDefaultPhase(t *testing.T) {
	var log []string
	reg := NewRegistry()
	registerRecorder(reg, "control.corp", &log, func(r *recorder) { r.info.Phase = PhaseConfig })
	sink := registerRecorder(reg, "memory.corp", &log, func(r *recorder) { r.info.License = LicenseEnterprise })
	registerRecorder(reg, "tools.mit", &log, nil)

	m := quietManager(reg, Options{})
	if err := m.LoadPhase(context.Background(), PhaseConfig); err != nil {
		t.Fatalf("LoadPhase: %v", err)
	}
	// What the overlay says: memory on with configuration, tools off.
	m.Reconfigure(map[string]Entry{
		"memory.corp": {Enabled: true, Config: map[string]any{"endpoint": "https://mem.example"}},
	}, []string{"tools.mit"}, nil)
	if err := m.Load(context.Background()); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !m.Loaded("memory.corp") {
		t.Error("an extension enabled by the overlay did not load")
	}
	if sink.gotRaw["endpoint"] != "https://mem.example" {
		t.Errorf("config = %v, want the overlaid subtree", sink.gotRaw)
	}
	if m.Loaded("tools.mit") {
		t.Error("an extension disabled by the overlay loaded")
	}
}

// TestNoConfigPhaseMeansNothingLoadsEarly keeps a build without any
// PhaseConfig extension exactly as before: not even the license provider
// moves.
func TestNoConfigPhaseMeansNothingLoadsEarly(t *testing.T) {
	var log []string
	reg := NewRegistry()
	registerLicenser(reg, "license.corp", nil)
	registerRecorder(reg, "tools.mit", &log, nil)

	m := quietManager(reg, Options{})
	if m.HasPhase(PhaseConfig) {
		t.Fatal("HasPhase(PhaseConfig) = true with none registered")
	}
	if err := m.LoadPhase(context.Background(), PhaseConfig); err != nil {
		t.Fatalf("LoadPhase: %v", err)
	}
	if m.Loaded("license.corp") || m.Loaded("tools.mit") || len(log) != 0 {
		t.Errorf("something loaded early: %v", log)
	}
}
