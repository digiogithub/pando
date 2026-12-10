package settings

import (
	"testing"
	"time"
)

// until frames the page until cond holds: a redraw request alone queues no
// update, so the harness's wait would never re-render on the picker answers.
func (h *harness) until(cond func() bool) {
	h.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		h.q.Drain()
		h.tt.Frame()
		if cond() {
			return
		}
	}
	h.t.Fatalf("timed out; texts %q", h.tt.Texts())
}

const modesDoc = `{"available":true,"modes":[
	{"id":"code","label":"Programming","description":"Write and change code"},
	{"id":"write","label":"Writing","description":"Draft documents"}],
	"default":"code","userDefault":"","selected":"code"}`

// MD-3: with operating modes offered, General shows the default mode by name
// in place of the default model row, and choosing one PUTs the user default.
func TestGeneralOffersDefaultModeInPlaceOfModel(t *testing.T) {
	h := newHarness(t)
	h.srv.docs["/api/v1/modes"] = modesDoc
	h.tt.Frame()
	sec := h.s.section("general").(*docPage)
	h.until(func() bool { return sec.loaded && h.tt.HasText("Default operating mode") })
	if h.tt.HasText("Default Model") {
		t.Fatalf("model row still shown: %q", h.tt.Texts())
	}
	if !h.tt.HasText("Programming") {
		t.Fatalf("current mode not shown: %q", h.tt.Texts())
	}
	h.s.app.SelectMode("", "write", nil)
	h.wait(func() bool { return h.srv.put("/api/v1/modes/default") != nil })
	if got := h.srv.put("/api/v1/modes/default")["mode"]; got != "write" {
		t.Errorf("default mode PUT = %v", got)
	}
}

// A plain Pando (no modes) keeps the default model row and shows no mode row.
func TestGeneralKeepsDefaultModelWithoutModes(t *testing.T) {
	h := newHarness(t)
	h.tt.Frame()
	sec := h.s.section("general").(*docPage)
	h.until(func() bool { return sec.loaded && h.tt.HasText("Default Model") })
	if h.tt.HasText("Default operating mode") {
		t.Fatalf("mode row shown without modes: %q", h.tt.Texts())
	}
}
