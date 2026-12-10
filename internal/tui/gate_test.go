package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/digiogithub/pando/pkg/extension"
)

func closedGate() gateModel {
	g := newGateModel()
	g.check = func() extension.GateState { return extension.GateState{Reason: "signin_required"} }
	g.state = extension.GateState{
		Reason:  "signin_required",
		Title:   "Sign in",
		Message: "Sign in with your organisation account to use this application.",
		Action:  &extension.GateAction{Label: "Sign in", Route: "/api/ext/control/login"},
	}
	g.width, g.height = 100, 30
	return g
}

func gateKey(s string) tea.KeyMsg {
	switch s {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "ctrl+c":
		return tea.KeyMsg{Type: tea.KeyCtrlC}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

// TestGateScreenShowsWhatTheExtensionSays: title, message, the step offered and
// the way out.
func TestGateScreenShowsWhatTheExtensionSays(t *testing.T) {
	view := closedGate().View()
	for _, want := range []string{"Sign in", "organisation account", "enter", "ctrl+c"} {
		if !strings.Contains(view, want) {
			t.Errorf("view does not contain %q:\n%s", want, view)
		}
	}
}

// TestGateScreenSwallowsInputWhileClosed: nothing the person types reaches the
// application, and a mouse event does not either.
func TestGateScreenSwallowsInputWhileClosed(t *testing.T) {
	g := closedGate()
	for _, k := range []string{"x", "a", "ctrl+p", "tab"} {
		var msg tea.Msg = gateKey(k)
		if k == "ctrl+p" {
			msg = tea.KeyMsg{Type: tea.KeyCtrlP}
		}
		if k == "tab" {
			msg = tea.KeyMsg{Type: tea.KeyTab}
		}
		if _, _, handled := g.Update(msg); !handled {
			t.Errorf("key %q reached the application with the gate closed", k)
		}
	}
	if _, _, handled := g.Update(tea.MouseMsg{}); !handled {
		t.Error("a mouse event reached the application with the gate closed")
	}
}

// TestGateScreenLetsThroughWhatItDoesNotOwnWhenOpen: an open gate hands every
// message back, so the application behaves exactly as before.
func TestGateScreenLetsThroughWhatItDoesNotOwnWhenOpen(t *testing.T) {
	g := newGateModel()
	g.state = extension.GateState{Ready: true}
	for _, msg := range []tea.Msg{gateKey("x"), tea.MouseMsg{}, tea.KeyMsg{Type: tea.KeyEnter}} {
		if _, _, handled := g.Update(msg); handled {
			t.Errorf("%T was swallowed with the gate open", msg)
		}
	}
	if g.closed() {
		t.Error("an open gate reports closed")
	}
}

// TestGateScreenWindowSizeIsRecordedAndPassedOn: the application still needs
// the size to lay itself out when the gate opens.
func TestGateScreenWindowSizeIsRecordedAndPassedOn(t *testing.T) {
	g := closedGate()
	g, _, handled := g.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	if handled {
		t.Error("the window size was swallowed")
	}
	if g.width != 80 || g.height != 24 {
		t.Errorf("size = %dx%d, want 80x24", g.width, g.height)
	}
}

// TestGateScreenStartsTheStepOnEnter: Enter runs the extension's route once,
// reports a failure, and asks the gate again afterwards.
func TestGateScreenStartsTheStepOnEnter(t *testing.T) {
	g := closedGate()
	var ran []string
	g.runAction = func(_ context.Context, route string) error {
		ran = append(ran, route)
		return errors.New("Control is not reachable")
	}

	g, cmd, handled := g.Update(gateKey("enter"))
	if !handled || cmd == nil || !g.busy {
		t.Fatalf("enter: handled=%v cmd=%v busy=%v, want the step started", handled, cmd != nil, g.busy)
	}
	// A second Enter while it runs starts nothing.
	if _, again, _ := g.Update(gateKey("enter")); again != nil {
		t.Error("a second enter started the step again while busy")
	}

	done := cmd()
	if len(ran) != 1 || ran[0] != "/api/ext/control/login" {
		t.Fatalf("ran = %v, want the extension's login route once", ran)
	}
	g, next, _ := g.Update(done)
	if g.busy || !strings.Contains(g.errMsg, "not reachable") {
		t.Errorf("busy=%v err=%q, want idle and the failure shown", g.busy, g.errMsg)
	}
	if next == nil {
		t.Error("no refresh of the gate after the step")
	}
	if !strings.Contains(g.View(), "not reachable") {
		t.Error("the failure is not on screen")
	}
}

// TestGateScreenEnterDoesNothingWithoutAnAction: a gate that offers no step has
// no button.
func TestGateScreenEnterDoesNothingWithoutAnAction(t *testing.T) {
	g := closedGate()
	g.state.Action = nil
	if _, cmd, handled := g.Update(gateKey("enter")); !handled || cmd != nil {
		t.Errorf("enter: handled=%v cmd=%v, want swallowed with nothing started", handled, cmd != nil)
	}
}

// TestGateScreenOpensOnlyHttpLinks: the link comes from an extension and goes
// to the operating system's opener.
func TestGateScreenOpensOnlyHttpLinks(t *testing.T) {
	var opened []string
	open := func(link string) error { opened = append(opened, link); return nil }

	g := closedGate()
	g.openLink = open
	g.state.Link = "https://control.example/device?user_code=ABCD"
	_, cmd, _ := g.Update(gateKey("o"))
	if cmd == nil {
		t.Fatal("no command for a safe link")
	}
	cmd()
	if len(opened) != 1 || opened[0] != "https://control.example/device?user_code=ABCD" {
		t.Errorf("opened = %v", opened)
	}
	if !strings.Contains(g.View(), "open the page") {
		t.Error("the open hint is not shown for a safe link")
	}

	for _, bad := range []string{"javascript:alert(1)", "file:///etc/passwd", "not a url", ""} {
		g.state.Link = bad
		if _, cmd, _ := g.Update(gateKey("o")); cmd != nil {
			t.Errorf("link %q was opened", bad)
		}
		if strings.Contains(g.View(), "open the page") {
			t.Errorf("link %q is offered", bad)
		}
	}
}

// TestGateScreenQuits: the way out.
func TestGateScreenQuits(t *testing.T) {
	for _, k := range []string{"ctrl+c", "q", "esc"} {
		_, cmd, handled := closedGate().Update(gateKey(k))
		if !handled || cmd == nil {
			t.Fatalf("%s: handled=%v cmd=%v", k, handled, cmd != nil)
		}
		if _, ok := cmd().(tea.QuitMsg); !ok {
			t.Errorf("%s did not quit", k)
		}
	}
}

// TestGateScreenFollowsTheGate: a fresh state opens the screen's hold, and the
// periodic poll re-arms itself while the one-shot refresh does not.
func TestGateScreenFollowsTheGate(t *testing.T) {
	g := closedGate()
	g, cmd, handled := g.Update(gateStateMsg{state: extension.GateState{Ready: true}})
	if !handled || g.closed() {
		t.Fatalf("handled=%v closed=%v, want the gate open after a ready state", handled, g.closed())
	}
	if cmd != nil {
		t.Error("a one-shot state re-armed the poll")
	}
	if _, _, handled := g.Update(gateKey("x")); handled {
		t.Error("input is still swallowed after the gate opened")
	}

	g = closedGate()
	if _, cmd, _ := g.Update(gateStateMsg{state: g.state, rearm: true}); cmd == nil {
		t.Error("the periodic poll did not re-arm while the gate is closed")
	}
}

// TestAppShowsTheGateInsteadOfThePagesAndDropsInput: at the application level a
// closed gate replaces the view and no key reaches a page or a dialog (a zero
// appModel has no pages, so reaching one would panic).
func TestAppShowsTheGateInsteadOfThePagesAndDropsInput(t *testing.T) {
	m := appModel{gate: closedGate()}
	if got := m.View(); !strings.Contains(got, "organisation account") {
		t.Fatalf("View = %q, want the gate screen", got)
	}
	for _, k := range []string{"x", "enter"} {
		out, _ := m.Update(gateKey(k))
		if _, ok := out.(appModel); !ok {
			t.Fatalf("Update(%q) returned %T", k, out)
		}
	}
}
