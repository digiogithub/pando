package chat

import (
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/nativeui/client"
)

const modesFixture = `{"available":true,"modes":[
	{"id":"code","label":"Programming","description":"Write and change code"},
	{"id":"write","label":"Writing","description":"Draft documents"}],
	"default":"code","userDefault":"","selected":"code"}`

func openSession(h *harness) *Conversation {
	cv := h.ch.conv()
	cv.ID = "s1"
	h.ch.convs["s1"], h.ch.current, h.ch.draftConv = cv, "s1", nil
	return cv
}

// MD-3: modes replace the model chip and picker; the model is never named.
func TestModePickerReplacesModel(t *testing.T) {
	h := newHarnessWith(t, modesFixture, `{}`)
	cv := openSession(h)
	h.ch.model.models = []client.Model{{ID: "m1", Name: "Secret Model", Provider: "p"}}
	h.settle(func() bool { return h.tt.HasText("Programming") })
	if h.tt.HasText("Claude Sonnet 4.6") {
		t.Fatalf("model chip still shown: %q", h.tt.Texts())
	}
	h.ch.openModels()
	h.tt.Frame()
	if !h.tt.HasText("Switch mode") || !h.tt.HasText("Draft documents") || h.tt.HasText("Secret Model") || h.tt.HasText("Switch Model") {
		t.Fatalf("mode dialog wrong: %q", h.tt.Texts())
	}
	if err := h.tt.Click("Writing"); err != nil {
		t.Fatal(err)
	}
	h.settle(func() bool { return h.a.called("PUT /api/v1/modes/active") })
	if !h.a.called(`"sessionId":"s1"`) || !h.a.called(`"mode":"write"`) {
		t.Errorf("selection not session scoped: %v", h.a.calls)
	}
	if h.a.called("/api/v1/models/active") {
		t.Errorf("model endpoint called: %v", h.a.calls)
	}
	_ = cv
}

// CORE-19: with the coder model hidden and no modes there is no chip, no
// picker and no model name on answers.
func TestHiddenModelDropsSwitcher(t *testing.T) {
	h := newHarnessWith(t, `{}`, `{"hiddenSections":["agents.coder.model"]}`)
	cv := openSession(h)
	cv.Items = append(cv.Items, &Item{Kind: ItemAssistant, Done: true, Model: "claude-secret-9", Key: 1, Time: time.Now(), Parts: []*Part{{Key: 1, Kind: PText, Text: "hello there"}}})
	h.settle(func() bool { return h.ch.app.Picker("s1").Kind != 0 })
	h.tt.Frame()
	if h.tt.HasText("claude-secret-9") || h.tt.HasText("Claude Sonnet 4.6") {
		t.Fatalf("model named: %q", h.tt.Texts())
	}
	h.ch.openModels()
	h.tt.Frame()
	if h.ch.model.open || h.ch.model.modeOpen || h.tt.HasText("Switch Model") {
		t.Fatalf("picker opened: %q", h.tt.Texts())
	}
}

// Plain Pando: nothing offered, nothing hidden, the model chip stays.
func TestPlainPandoKeepsModelChip(t *testing.T) {
	h := newHarness(t)
	openSession(h)
	h.settle(func() bool { return h.tt.HasText("Claude Sonnet 4.6") })
}
