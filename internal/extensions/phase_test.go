package extensions

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/pkg/extension"
)

// lateExtension is a default-phase extension that records the configuration
// subtree it was provisioned with.
type lateExtension struct {
	info extension.Info
	raw  map[string]any
}

func (l *lateExtension) ExtensionInfo() extension.Info { return l.info }

func (l *lateExtension) Provision(_ context.Context, host extension.HostServices) error {
	l.raw = host.Raw
	return nil
}

// TestConfigPhaseOverlayDecidesStartupSettings is CORE-20 end to end inside the
// host: the overlay of a PhaseConfig extension is already in config.Get() when
// the host reads its start-up settings, and it decides which default-phase
// extensions load and with what configuration.
func TestConfigPhaseOverlayDecidesStartupSettings(t *testing.T) {
	dir := projectWithConfig(t, map[string]any{
		"remembrances": map[string]any{"enabled": false},
	})
	if _, err := config.Load(dir, false); err != nil {
		t.Fatalf("Load: %v", err)
	}

	policy := newOverlayExtension("policy.test", extension.ConfigOverlay{
		// The spelling a remote policy writes: the TOML names.
		Values: map[string]any{
			"Remembrances": map[string]any{"Enabled": true, "MemoryEnabled": true},
			"Extensions": map[string]any{"Entries": map[string]any{
				"memory.late": map[string]any{"Enabled": true, "Config": map[string]any{"endpoint": "https://mem.example"}},
			}},
		},
		Locked: []string{"Remembrances.MemoryEnabled"},
	})
	policy.info.Phase = extension.PhaseConfig
	late := &lateExtension{info: extension.Info{ID: "memory.late", Name: "late", Version: "1", License: extension.LicenseEnterprise}}
	late.info.New = func() extension.Extension { return late }

	reg := extension.NewRegistry()
	reg.Register(policy)
	reg.Register(late)
	opts := Options{Config: config.Get(), Registry: reg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}

	ctx := context.Background()
	mgr := LoadConfigPhase(ctx, opts)
	if mgr.Loaded("memory.late") {
		t.Fatal("a default-phase extension loaded in the configuration phase")
	}
	cfg := config.Get()
	if !cfg.Remembrances.Enabled || !cfg.Remembrances.MemoryEnabled {
		t.Fatalf("Remembrances = enabled %v, memory %v; want the overlay applied before the host builds it",
			cfg.Remembrances.Enabled, cfg.Remembrances.MemoryEnabled)
	}

	opts.Config = cfg
	opts.Manager = mgr
	mgr = Load(ctx, opts)
	if !mgr.Loaded("memory.late") {
		t.Fatal("the extension the overlay enabled did not load")
	}
	if late.raw["endpoint"] != "https://mem.example" {
		t.Errorf("late extension config = %v, want the overlaid subtree", late.raw)
	}
}
