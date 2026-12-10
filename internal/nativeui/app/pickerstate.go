package app

import (
	"context"
	"sync"
	"time"

	"github.com/digiogithub/pando/internal/nativeui/client"
)

// What the chat offers in place of a model (MD-3, CORE-19).
//
// When an extension offers operating modes the chat shows a mode picker (names
// and one-line descriptions) instead of the model picker; when the UI policy
// hides the coder model and no modes exist, it shows neither the picker nor
// any model name. Both answers come from the server and may change while the
// app runs, so they are cached per context and refreshed in the background,
// like the hidden routes (see RouteHidden). A plain Pando answers "model".

// PickerKind says which selector the chat offers.
type PickerKind int

const (
	// PickerModel is the ordinary model picker.
	PickerModel PickerKind = iota
	// PickerMode is the operating mode picker.
	PickerMode
	// PickerNone offers no selector: the coder model is hidden.
	PickerNone
)

// PickerState is a snapshot of what the chat offers.
type PickerState struct {
	Kind  PickerKind
	Modes []client.ModeItem
	// Selected is the id of the mode in force for the asked session.
	Selected string
	// Label is the name of the selected mode ("" for other kinds).
	Label string
	// Pending is true until the first UI-policy and modes answers (success or
	// failure) are in, so the chat draws no model name that a managed
	// deployment would hide a moment later. A context with no client is never
	// pending.
	Pending bool
}

// ShowModelNames reports whether answers and chips may name a model.
func (p PickerState) ShowModelNames() bool { return p.Kind == PickerModel && !p.Pending }

// pickerCache is one context's cached answers.
type pickerCache struct {
	mu          sync.Mutex
	hidden      bool
	modes       client.ModesResponse
	policyAt    time.Time
	modesAt     map[string]time.Time // per session id ("" = no session)
	selected    map[string]string
	policyDone  bool // the first policy fetch has answered, well or not
	fetchingPol bool
	fetchingMod map[string]bool
}

// pickerCaches holds the cache per context: a project workspace's child
// context talks to another server.
var pickerCaches sync.Map // *Context -> *pickerCache

func (a *Context) pickerCache() *pickerCache {
	v, _ := pickerCaches.LoadOrStore(a, &pickerCache{
		modesAt: map[string]time.Time{}, selected: map[string]string{}, fetchingMod: map[string]bool{},
	})
	return v.(*pickerCache)
}

// Picker returns what the chat offers for a session ("" = none open). It never
// blocks: a stale cache schedules a refresh and answers from what it has, and
// a context with no client (tests, start-up) answers the model picker.
func (a *Context) Picker(sessionID string) PickerState {
	st := a.pickerCache()
	st.mu.Lock()
	refreshPol := a.Client != nil && !st.fetchingPol && time.Since(st.policyAt) > routePolicyTTL
	if refreshPol {
		st.fetchingPol = true
	}
	refreshMod := a.Client != nil && !st.fetchingMod[sessionID] && time.Since(st.modesAt[sessionID]) > routePolicyTTL
	if refreshMod {
		st.fetchingMod[sessionID] = true
	}
	st.mu.Unlock()

	if refreshPol {
		a.Go(func(ctx context.Context) {
			pol, err := a.Client.UIPolicy(ctx)
			st.mu.Lock()
			st.fetchingPol = false
			st.policyAt = time.Now()
			firstAnswer := !st.policyDone
			st.policyDone = true
			changed := firstAnswer || err == nil && st.hidden != pol.IsHidden(client.CoderModelPath)
			if err == nil {
				st.hidden = pol.IsHidden(client.CoderModelPath)
			}
			st.mu.Unlock()
			if changed {
				a.Invalidate()
			}
		})
	}
	if refreshMod {
		a.Go(func(ctx context.Context) {
			resp, err := a.Client.Modes(ctx, sessionID)
			st.mu.Lock()
			st.fetchingMod[sessionID] = false
			_, seen := st.selected[sessionID]
			st.modesAt[sessionID] = time.Now()
			if err != nil {
				st.selected[sessionID] = st.selected[sessionID] // mark the session answered
			}
			changed := !seen || err == nil && (st.selected[sessionID] != resp.Selected || len(st.modes.Modes) != len(resp.Modes) || st.modes.Available != resp.Available)
			if err == nil {
				st.modes, st.selected[sessionID] = resp, resp.Selected
			}
			st.mu.Unlock()
			if changed {
				a.Invalidate()
			}
		})
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	pk := st.snapshot(sessionID)
	_, modesSeen := st.selected[sessionID]
	pk.Pending = a.Client != nil && (!st.policyDone || !modesSeen)
	return pk
}

// snapshot builds the answer from the cache; the caller holds mu.
func (st *pickerCache) snapshot(sessionID string) PickerState {
	if st.modes.Available && len(st.modes.Modes) > 0 {
		sel := st.selected[sessionID]
		if sel == "" {
			sel = firstNonEmpty(st.modes.UserDefault, st.modes.Default, st.modes.Modes[0].ID)
		}
		p := PickerState{Kind: PickerMode, Modes: append([]client.ModeItem(nil), st.modes.Modes...), Selected: sel}
		for _, m := range p.Modes {
			if m.ID == sel {
				p.Label = m.Label
			}
		}
		if p.Label == "" {
			p.Label = p.Modes[0].Label
			p.Selected = p.Modes[0].ID
		}
		return p
	}
	if st.hidden {
		return PickerState{Kind: PickerNone}
	}
	return PickerState{Kind: PickerModel}
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// SelectMode switches the mode of a session (or the user's default when no
// session is open) and updates the cache so the chip follows at once. onDone
// runs on the UI goroutine with the error, if any.
func (a *Context) SelectMode(sessionID, mode string, onDone func(error)) {
	if a.Client == nil {
		return
	}
	a.Go(func(ctx context.Context) {
		var (
			resp client.ModesResponse
			err  error
		)
		if sessionID != "" {
			resp, err = a.Client.SetSessionMode(ctx, sessionID, mode)
		} else {
			resp, err = a.Client.SetDefaultMode(ctx, mode)
		}
		a.Update(func() {
			if err == nil {
				st := a.pickerCache()
				st.mu.Lock()
				st.modes = resp
				st.selected[sessionID] = resp.Selected
				if sessionID == "" {
					st.selected[sessionID] = mode
				}
				st.mu.Unlock()
			}
			if onDone != nil {
				onDone(err)
			}
		})
	})
}
