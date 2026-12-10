package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/nativeui/client"
	"github.com/egoist/mygo/ui"
)

// gateServer is a stand-in Pando host with a start-up gate.
type gateServer struct {
	mu     sync.Mutex
	state  client.GateState
	status int // status route answer; 0 means 200
	posted atomic.Int32
	srv    *httptest.Server
}

func newGateServer(t *testing.T, st client.GateState) *gateServer {
	t.Helper()
	g := &gateServer{state: st}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == client.PathGateStatus:
			g.mu.Lock()
			st, code := g.state, g.status
			g.mu.Unlock()
			if code != 0 {
				http.Error(w, "not found", code)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(st)
		case r.URL.Path == "/api/ext/control/login" && r.Method == http.MethodPost:
			g.posted.Add(1)
			// The step issues a code: the gate now carries the link.
			g.set(client.GateState{Reason: "signin_required", Title: "Sign in",
				Message: "Open the page and enter the code ABCD.", Link: "https://control.example/device?user_code=ABCD"})
			w.WriteHeader(http.StatusNoContent)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *gateServer) set(st client.GateState) {
	g.mu.Lock()
	g.state = st
	g.mu.Unlock()
}

var registerGateArea sync.Once

// gateRoot builds a root over the stand-in host with one area that prints
// "app body", and a start hook that counts the starts of this context.
func gateRoot(t *testing.T, g *gateServer) (*Context, *ui.Tester, *atomic.Int32) {
	t.Helper()
	registerGateArea.Do(func() {
		Register(Area{ID: "zz-gatearea", Path: "/zz-gate", Patterns: []string{"/zz-gate"}, TitleKey: "nav.logs",
			Section: SectionTools, Order: 98, New: func(*Context) View { return gateBody{} }})
	})
	c, err := client.New(client.Options{BaseURL: g.srv.URL, Token: "t"})
	if err != nil {
		t.Fatal(err)
	}
	a := NewContext(context.Background(), c)
	a.Router.Replace("/zz-gate")
	var started atomic.Int32
	OnStart(func(ctx *Context) {
		if ctx == a {
			started.Add(1)
		}
	})
	return a, ui.NewTester(NewRoot(a).View, 1100, 700), &started
}

type gateBody struct{}

func (gateBody) Build(c *ui.Context, _ *ui.Route) { ui.Text(c, "app body") }

// until draws frames until cond holds: the gate is read in the background, and
// the next frame reads what the goroutine stored.
func until(t *testing.T, tt *ui.Tester, what string, cond func() bool) {
	t.Helper()
	for range 300 {
		tt.Frame()
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s; on screen: %q", what, tt.Texts())
}

// TestAClosedGateShowsTheScreenAndStartsNothing: the window shows what the
// extension says, none of the application is drawn, and the start hooks (which
// ask the server things) do not run while it is closed.
func TestAClosedGateShowsTheScreenAndStartsNothing(t *testing.T) {
	g := newGateServer(t, client.GateState{Reason: "signin_required", Title: "Sign in",
		Message: "Sign in with your organisation account.",
		Action:  &client.GateAction{Label: "Sign in now", Route: "/api/ext/control/login"}})
	_, tt, started := gateRoot(t, g)

	until(t, tt, "the gate screen", func() bool { return tt.HasText("Sign in with your organisation account.") })
	if !tt.HasText("Sign in now") {
		t.Errorf("the extension's button is not shown: %q", tt.Texts())
	}
	if tt.HasText("app body") {
		t.Error("the application is drawn behind a closed gate")
	}
	if started.Load() != 0 {
		t.Errorf("start hooks ran %d times with the gate closed", started.Load())
	}
}

// TestTheGateButtonStartsTheStepAndShowsTheLink: a click posts to the
// extension's route once, and the next answer carries the link.
func TestTheGateButtonStartsTheStepAndShowsTheLink(t *testing.T) {
	g := newGateServer(t, client.GateState{Reason: "signin_required", Title: "Sign in",
		Message: "Sign in with your organisation account.",
		Action:  &client.GateAction{Label: "Sign in now", Route: "/api/ext/control/login"}})
	_, tt, _ := gateRoot(t, g)
	until(t, tt, "the button", func() bool { return tt.HasText("Sign in now") })

	if err := tt.Click("Sign in now"); err != nil {
		t.Fatalf("Click: %v", err)
	}
	until(t, tt, "the link", func() bool { return tt.HasText("Open the page") })
	if got := g.posted.Load(); got != 1 {
		t.Errorf("the step was posted %d times, want once", got)
	}
}

// TestTheApplicationTakesOverWhenTheGateOpens: it is drawn and its start hooks
// run once, after the gate opens.
func TestTheApplicationTakesOverWhenTheGateOpens(t *testing.T) {
	g := newGateServer(t, client.GateState{Reason: "signin_required", Title: "Sign in", Message: "Sign in please."})
	_, tt, started := gateRoot(t, g)
	until(t, tt, "the gate screen", func() bool { return tt.HasText("Sign in please.") })

	g.set(client.GateState{Ready: true})
	until(t, tt, "the application", func() bool { return tt.HasText("app body") })
	if started.Load() != 1 {
		t.Errorf("start hooks ran %d times, want once after the gate opened", started.Load())
	}
	if tt.HasText("Sign in please.") {
		t.Error("the gate screen is still drawn after it opened")
	}
}

// TestAHostWithoutTheGateRouteIsOpen: a host that predates the gate has no such
// route; it must not lock anybody out.
func TestAHostWithoutTheGateRouteIsOpen(t *testing.T) {
	g := newGateServer(t, client.GateState{})
	g.mu.Lock()
	g.status = http.StatusNotFound
	g.mu.Unlock()
	_, tt, started := gateRoot(t, g)
	until(t, tt, "the application", func() bool { return tt.HasText("app body") })
	if started.Load() != 1 {
		t.Errorf("start hooks ran %d times, want once", started.Load())
	}
}

// TestAContextWithNoClientIsOpen: tests and start-up have no server to ask.
func TestAContextWithNoClientIsOpen(t *testing.T) {
	a := NewContext(context.Background(), nil)
	if st := a.Gate(); !st.Ready {
		t.Errorf("Gate = %+v, want open", st)
	}
}
