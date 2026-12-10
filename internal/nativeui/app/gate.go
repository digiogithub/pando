package app

import (
	"context"
	"sync"
	"time"

	"github.com/digiogithub/pando/internal/nativeui/client"
	"github.com/digiogithub/pando/internal/nativeui/kit"
	"github.com/egoist/mygo/ui"
)

// The start-up gate screen (CORE-27).
//
// While an extension keeps the host closed the window shows what the extension
// says (title, message, link, the step it offers) instead of the application,
// and the start hooks do not run: nothing the application would ask the server
// at start-up is asked until the gate opens. The state is read in the
// background like the route policy: the frame never blocks on the server.

const (
	// gatePollClosed is how often a closed gate is asked again, so the
	// application takes over soon after it opens.
	gatePollClosed = 2 * time.Second
	// gatePollOpen is how often an open gate is asked, to notice one that
	// closes while the app runs (a session ending). The route is trivial.
	gatePollOpen = 10 * time.Second
)

// gateCache is one context's cached gate state.
type gateCache struct {
	mu        sync.Mutex
	state     client.GateState
	known     bool // an answer (or a decision that there is no gate) exists
	fetchedAt time.Time
	fetching  bool
	busy      bool   // the step is running
	errMsg    string // why the last step failed
}

// gates holds the cache per context: a project workspace's child context talks
// to another server.
var gates sync.Map // *Context -> *gateCache

// gateFirstTimeout bounds the one blocking read of the gate, made by the first
// frame (see Gate). The server is in this process or on the same machine, so it
// answers at once; the bound only protects the window from one that does not.
const gateFirstTimeout = 300 * time.Millisecond

// Gate returns the gate state. A closed gate means the window shows the gate
// screen instead of the application.
//
// The first call reads the server once, synchronously and with a short bound,
// so the first frame already knows: building the application first and
// replacing it when the answer arrives would let its views ask the server what
// a closed host refuses, and they would stay in the failed state after the gate
// opens. Every later call answers from the cache and never blocks: a stale
// cache schedules a refresh in the background. A context with no client (tests,
// start-up) and a server that cannot be asked are open: the host refuses
// guarded requests itself, and the next answer brings the screen up.
func (a *Context) Gate() client.GateState {
	if a.Client == nil {
		return client.GateState{Ready: true}
	}
	v, _ := gates.LoadOrStore(a, &gateCache{})
	g := v.(*gateCache)

	g.mu.Lock()
	if !g.known && !g.fetching {
		g.fetching = true
		g.mu.Unlock()
		ctx, cancel := context.WithTimeout(a.Ctx, gateFirstTimeout)
		st, err := a.Client.GateStatus(ctx)
		cancel()
		a.storeGate(g, st, err)
		g.mu.Lock()
	}
	state := g.state
	ttl := gatePollOpen
	if g.known && !state.Ready {
		ttl = gatePollClosed
	}
	refresh := g.known && !g.fetching && time.Since(g.fetchedAt) > ttl
	if refresh {
		g.fetching = true
	}
	g.mu.Unlock()

	if refresh {
		a.Go(func(ctx context.Context) {
			st, err := a.Client.GateStatus(ctx)
			if a.storeGate(g, st, err) {
				a.redrawGate()
			}
		})
	}
	return state
}

// storeGate records an answer and reports whether the state changed. A failed
// read keeps what is known; with nothing known it opens the gate, because a
// host that predates the gate has no such route and one that cannot be reached
// is not a gate's business.
func (a *Context) storeGate(g *gateCache, st client.GateState, err error) (changed bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fetching = false
	g.fetchedAt = time.Now()
	switch {
	case err == nil:
		changed = !g.known || g.state != st
		g.state, g.known = st, true
	case !g.known:
		g.state, g.known = client.GateState{Ready: true}, true
		changed = true
	}
	return changed
}

// redrawGate asks for a redraw through Update rather than Invalidate: a headless
// dispatcher (QueueDispatcher, which the area tests drive) counts the work it
// is handed through Update only, and the window redraws after either.
func (a *Context) redrawGate() { a.Update(func() {}) }

// startGateAction runs the step the gate offers and asks the gate again.
func (a *Context) startGateAction(action client.GateAction) {
	v, _ := gates.LoadOrStore(a, &gateCache{})
	g := v.(*gateCache)
	g.mu.Lock()
	if g.busy {
		g.mu.Unlock()
		return
	}
	g.busy, g.errMsg = true, ""
	g.mu.Unlock()

	a.Go(func(ctx context.Context) {
		err := a.Client.RunGateAction(ctx, action)
		g.mu.Lock()
		g.busy = false
		if err != nil {
			g.errMsg = a.T("gate.actionFailed")
			a.Log.Warn("Gate action failed", "route", action.Route, "error", err)
		}
		g.fetchedAt = time.Time{} // ask again now
		g.mu.Unlock()
		a.redrawGate()
	})
}

// gateFrame draws a full-window frame for the gate: the theme, the window
// controls on a frameless window, and body in the middle.
func (r *Root) gateFrame(c *ui.Context, body func(t *kit.Tokens)) {
	a := r.App
	t := kit.Apply(c, a.Theme)
	a.Toasts.Flush(c)
	ui.Column(c).Fill().AlignItems(ui.Stretch).Background(t.Bg).Children(func() {
		if r.windowControlsActive() {
			ui.Row(c).Height(48).Shrink(0).Padding(0, 0, 0, 16).AlignItems(ui.Center).DragWindow().Children(func() {
				ui.Text(c, "Pando").FontSize(t.TextMD).FontWeight(600).Grow(1)
				r.windowControls(c)
			})
		}
		body(t)
	})
	kit.ToastViewport(c)
}

// gateScreen draws the gate: what the extension says, the link, the button.
func (r *Root) gateScreen(c *ui.Context, st client.GateState) {
	a := r.App
	r.gateFrame(c, func(t *kit.Tokens) {
		ui.Column(c).Grow(1).AlignItems(ui.Center).Justify(ui.Center).Padding(32).Children(func() {
			kit.Card(c, func() {
				title := st.Title
				if title == "" {
					title = a.T("gate.defaultTitle")
				}
				ui.Text(c, title).FontSize(t.TextLG).FontWeight(600).TextAlign(ui.Center)
				if st.Message != "" {
					ui.Text(c, st.Message).FontSize(t.TextSM).TextColor(t.FgMuted).TextAlign(ui.Center).MaxWidth(380)
				}
				if link := client.SafeGateLink(st.Link); link != "" {
					if kit.Button(c, kit.ButtonOpts{Variant: kit.Outline, Label: a.T("gate.openLink")}).Clicked() {
						c.OpenURL(link)
					}
				}
				v, _ := gates.Load(a)
				var busy bool
				var errMsg string
				if g, ok := v.(*gateCache); ok {
					g.mu.Lock()
					busy, errMsg = g.busy, g.errMsg
					g.mu.Unlock()
				}
				if st.Action != nil {
					label := st.Action.Label
					if busy {
						label += "…"
					}
					if kit.Button(c, kit.ButtonOpts{Variant: kit.Primary, Label: label, Disabled: busy}).Clicked() {
						a.startGateAction(*st.Action)
					}
				}
				if errMsg != "" {
					ui.Text(c, errMsg).FontSize(t.TextSM).TextColor(t.Danger).TextAlign(ui.Center)
				}
				ui.Text(c, a.T("gate.hint")).FontSize(t.TextXS).TextColor(t.FgFaint).TextAlign(ui.Center)
			}).Width(420).AlignItems(ui.Center)
		})
	})
}
