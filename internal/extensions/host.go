// Package extensions is the host side of the extension system: it adapts
// Pando's internal configuration and services to the public contract declared
// in pkg/extension, and builds the process-wide extension manager.
//
// The split matters: pkg/extension may not import internal packages, because
// out-of-tree modules (the private enterprise module) import it. Everything
// that needs to touch internal/ lives here instead.
package extensions

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/version"
	"github.com/digiogithub/pando/pkg/extension"
)

// configView adapts *config.Config to extension.ConfigView. Without a cfg it
// reads the configuration in effect each time, which a reload replaces.
type configView struct {
	cfg *config.Config
}

func (v configView) config() *config.Config {
	if v.cfg != nil {
		return v.cfg
	}
	return config.Get()
}

func (v configView) WorkingDir() string {
	cfg := v.config()
	if cfg == nil {
		return ""
	}
	return cfg.WorkingDir
}

func (v configView) DataDir() string {
	cfg := v.config()
	if cfg == nil {
		return ""
	}
	dir := cfg.Data.Directory
	if dir == "" {
		return ""
	}
	if filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(cfg.WorkingDir, dir)
}

func (v configView) Debug() bool {
	cfg := v.config()
	return cfg != nil && cfg.Debug
}

// Lookup resolves a dotted path against the JSON representation of the
// configuration, so extensions can read a core setting without this package
// having to enumerate every field. It returns decoded copies, never live
// pointers into the configuration.
func (v configView) Lookup(path string) (any, bool) {
	cfg := v.config()
	if cfg == nil || path == "" {
		return nil, false
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, false
	}
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		return nil, false
	}

	cur := tree
	for _, seg := range strings.Split(path, ".") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = lookupSegment(obj, seg)
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

// lookupSegment resolves one path segment, preferring an exact match and
// falling back to a case-insensitive one.
//
// The fallback exists because the paths in this tree are the JSON encoding of
// the configuration struct, which is not the spelling anyone writes. A
// configuration file, a pushed overlay and a lock list all name the same
// setting the way the documentation does, and answering "absent" for a
// spelling this package does not happen to use made a converged installation
// report itself as diverged. An exact match still wins, so a configuration
// that really does carry two keys differing only in case is unaffected.
func lookupSegment(obj map[string]any, seg string) (any, bool) {
	if v, ok := obj[seg]; ok {
		return v, true
	}
	for k, v := range obj {
		if strings.EqualFold(k, seg) {
			return v, true
		}
	}
	return nil, false
}

// LockedKeys lists the configuration paths an overlay currently locks, so a
// panel can render a field as managed instead of editable. It reads the live
// lock list rather than a snapshot taken at Provision time, because an overlay
// may be reapplied while Pando runs.
func (v configView) LockedKeys() []string {
	return config.LockedKeys()
}

// Options overrides how the manager is built. The zero value is what
// production code uses.
type Options struct {
	// Config fixes the configuration to read from. Without it the extensions
	// follow the one in effect, reloads included, which is what a host wants.
	Config *config.Config
	// Logger receives extension lifecycle messages. Defaults to the Pando
	// structured logger.
	Logger *slog.Logger
	// Manager continues a manager that LoadConfigPhase returned instead of
	// building a new one. Load then reconfigures it from Config, which by then
	// carries the configuration phase's overlays, and loads the rest.
	Manager *extension.Manager
	// Registry overrides the package-level registry. Tests set it.
	Registry *extension.Registry
}

// entriesFrom extracts the manager's view of [Extensions] from cfg.
func entriesFrom(cfg *config.Config) (map[string]extension.Entry, []string) {
	entries := make(map[string]extension.Entry)
	if cfg == nil {
		return entries, nil
	}
	for id, entry := range cfg.Extensions.ExtensionEntries() {
		entries[id] = extension.Entry{Enabled: entry.Enabled, Config: entry.Config}
	}
	return entries, cfg.Extensions.Disabled
}

// LoadConfigPhase loads the extensions that supply configuration
// (extension.PhaseConfig) and applies their overlays, before the host builds
// any subsystem that reads configuration once at start-up (CORE-20).
//
// The caller re-reads config.Get() afterwards, because applying an overlay
// replaces the global configuration, leaves Options.Config empty, and passes the returned manager to Load
// as Options.Manager. In a build with no PhaseConfig extension it loads
// nothing, applies nothing, and the manager behaves exactly like a new one.
func LoadConfigPhase(ctx context.Context, opts Options) *extension.Manager {
	mgr := NewManager(opts)
	if !mgr.HasPhase(extension.PhaseConfig) {
		return mgr
	}
	if err := mgr.LoadPhase(ctx, extension.PhaseConfig); err != nil {
		logging.Warn("Some configuration-phase extensions failed to load", "error", err)
	}
	if err := RegisterConfigOverlays(ctx, mgr); err != nil {
		logging.Warn("Failed to apply configuration-phase overlays", "error", err)
	}
	// Before the host makes its first outbound call (CORE-22).
	RegisterTLSTrust(mgr)
	// Before anything can start a run or serve a guarded route.
	RegisterStartupGate(mgr)
	return mgr
}

// NewManager builds the extension manager from the current configuration
// without loading anything yet.
func NewManager(opts Options) *extension.Manager {
	cfg := opts.Config
	if cfg == nil {
		cfg = config.Get()
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}

	entries, disabled := entriesFrom(cfg)
	workingDir := ""
	if cfg != nil {
		workingDir = cfg.WorkingDir
	}

	return extension.NewManager(extension.Options{
		Registry: opts.Registry,
		Entries:  entries,
		Disabled: disabled,
		Logger:   log,
		Host: extension.HostServices{
			Config:         configView{cfg: opts.Config},
			ConfigOverlays: overlayController{},
			// Nil unless the host registered a runner, so an extension can
			// tell an agent-less process from one it may drive.
			Prompts:     currentPromptRunner(),
			WorkingDir:  workingDir,
			CoreVersion: version.Version,
			Variant:     version.Variant,
		},
	})
}

// Load builds the manager and loads every enabled extension.
//
// A failure inside one extension is logged and recorded in its status, never
// returned as a startup error: an optional feature must not stop Pando from
// running. The manager is always usable, even when empty.
func Load(ctx context.Context, opts Options) *extension.Manager {
	mgr := opts.Manager
	if mgr == nil {
		mgr = NewManager(opts)
	} else {
		cfg := opts.Config
		if cfg == nil {
			cfg = config.Get()
		}
		entries, disabled := entriesFrom(cfg)
		mgr.Reconfigure(entries, disabled, configView{cfg: opts.Config})
	}
	if err := mgr.Load(ctx); err != nil {
		logging.Warn("Some extensions failed to load", "error", err)
	}
	// Configuration overlays are collected right after load and before Start,
	// so an extension that starts background work already runs against the
	// configuration it imposed.
	if err := RegisterConfigOverlays(ctx, mgr); err != nil {
		logging.Warn("Failed to apply extension configuration overlays", "error", err)
	}
	// The UI policy is installed after the overlays, because a provider that
	// derives its policy from the configuration it just imposed must find that
	// configuration already loaded. It also points the configuration write path
	// at the policy, so a hidden section is refused as well as not offered.
	RegisterUIPolicy(mgr)
	RegisterTLSTrust(mgr)
	RegisterStartupGate(mgr)
	if n := len(extension.List()); n > 0 {
		logging.Debug("Extension registry", "registered", n)
	}
	return mgr
}

// errFromPanic turns a recovered value into an error, keeping an error value
// as-is so callers can still match on it.
func errFromPanic(r any) error {
	if err, ok := r.(error); ok {
		return err
	}
	return fmt.Errorf("%v", r)
}
