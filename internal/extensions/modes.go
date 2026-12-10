package extensions

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/pkg/extension"
)

// Host side of the mode capability.
//
// An extension that implements extension.ModeProvider offers named working
// presets instead of a model choice. This file merges what the providers offer,
// remembers which mode each session picked, and answers the one question the
// rest of the host asks: which mode applies to this session right now.
//
// The selection lives in memory, per process, exactly like the per-session
// model override it replaces on the picker: a session that is reopened after a
// restart starts from the user's default again.

// modeCallTimeout bounds one provider call. Providers answer from state they
// already hold; the timeout separates "slow" from "wedged".
const modeCallTimeout = 2 * time.Second

var (
	modesMu       sync.RWMutex
	modesProvider []extension.ModeProvider
	sessionModes  sync.Map // sessionID -> mode id
)

// RegisterModes installs the mode providers of mgr as the process-wide set. It
// is safe with a manager that has none: Modes then reports nothing and every
// surface keeps its model picker.
func RegisterModes(mgr *extension.Manager) {
	modesMu.Lock()
	modesProvider = extension.Capability[extension.ModeProvider](mgr)
	modesMu.Unlock()
}

// ModesAvailable reports whether any loaded extension provides modes
// capability, regardless of what it currently offers.
func ModesAvailable() bool {
	modesMu.RLock()
	defer modesMu.RUnlock()
	return len(modesProvider) > 0
}

// Modes returns the merged modes the current user may pick and the id of the
// default one. Providers are asked in load order; a later provider's duplicate
// id is dropped. The default is the first provider default that is itself
// offered, else the first mode. With nothing on offer it returns (nil, "").
func Modes(ctx context.Context) ([]extension.Mode, string) {
	modesMu.RLock()
	providers := modesProvider
	modesMu.RUnlock()
	if len(providers) == 0 {
		return nil, ""
	}
	var out []extension.Mode
	seen := map[string]bool{}
	var defaults []string
	for _, p := range providers {
		modes, def := callModeProvider(ctx, p)
		for _, m := range modes {
			id := strings.TrimSpace(m.ID)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			m.ID = id
			out = append(out, m)
		}
		if def != "" {
			defaults = append(defaults, def)
		}
	}
	if len(out) == 0 {
		return nil, ""
	}
	for _, d := range defaults {
		if seen[d] {
			return out, d
		}
	}
	return out, out[0].ID
}

// callModeProvider runs one provider under a deadline, containing a panic.
func callModeProvider(parent context.Context, p extension.ModeProvider) (modes []extension.Mode, def string) {
	defer func() {
		if r := recover(); r != nil {
			logging.Error("Extension call panicked, ignoring its result",
				"extension", ownerName(p.ExtensionInfo().ID), "call", "Modes", "panic", r)
			modes, def = nil, ""
		}
	}()
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, modeCallTimeout)
	defer cancel()
	return p.Modes(ctx)
}

// offered reports whether id is among modes.
func offered(modes []extension.Mode, id string) bool {
	for _, m := range modes {
		if m.ID == id {
			return true
		}
	}
	return false
}

// SessionMode resolves the mode in force for a session: the session's own
// choice, else the user's Modes.Default, else the provider default; a choice
// the providers no longer offer falls through to the next. It returns "" when
// no provider offers modes, which keeps a plain Pando unchanged.
func SessionMode(ctx context.Context, sessionID string) string {
	modes, def := Modes(ctx)
	if len(modes) == 0 {
		return ""
	}
	if v, ok := sessionModes.Load(strings.TrimSpace(sessionID)); ok {
		if id, _ := v.(string); offered(modes, id) {
			return id
		}
	}
	if cfg := config.Get(); cfg != nil && offered(modes, cfg.Modes.Default) {
		return cfg.Modes.Default
	}
	return def
}

// SetSessionMode records the mode a session picked. An id that is not on offer
// is refused so a stale client cannot store a mode nobody can resolve. An empty
// id clears the choice.
func SetSessionMode(ctx context.Context, sessionID, id string) bool {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return false
	}
	id = strings.TrimSpace(id)
	if id == "" {
		sessionModes.Delete(sessionID)
		return true
	}
	modes, _ := Modes(ctx)
	if !offered(modes, id) {
		return false
	}
	sessionModes.Store(sessionID, id)
	return true
}

// ResetSessionModesForTests clears the per-session selections.
func ResetSessionModesForTests() {
	sessionModes.Range(func(k, _ any) bool { sessionModes.Delete(k); return true })
}

// SetModeProvidersForTests replaces the provider set.
func SetModeProvidersForTests(p []extension.ModeProvider) {
	modesMu.Lock()
	modesProvider = p
	modesMu.Unlock()
}

// ModeLabel returns the end-user label of the mode in force for a session, or
// "" when no provider offers modes.
func ModeLabel(ctx context.Context, sessionID string) string {
	id := SessionMode(ctx, sessionID)
	if id == "" {
		return ""
	}
	modes, _ := Modes(ctx)
	for _, m := range modes {
		if m.ID == id {
			return m.Label
		}
	}
	return ""
}

// CoderModelPath is the configuration path whose visibility decides whether
// surfaces show models at all (CORE-19).
const CoderModelPath = "agents.coder.model"

// ModelHidden reports whether the UI policy hides the coder model. When it
// does, chat surfaces drop the model switcher and every model name.
func ModelHidden(ctx context.Context) bool {
	return CurrentUIPolicy(ctx).IsHidden(CoderModelPath)
}
