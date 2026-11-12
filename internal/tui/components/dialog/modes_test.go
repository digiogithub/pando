package dialog

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/digiogithub/pando/pkg/extension"
)

func TestModeDialogSelectsByKeyboard(t *testing.T) {
	d := NewModeDialogCmp()
	d.SetModes([]extension.Mode{{ID: "code", Label: "Code"}, {ID: "write", Label: "Write", Description: "Draft"}}, "code")
	d.Update(tea.KeyMsg{Type: tea.KeyDown})
	_, cmd := d.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("no command on enter")
	}
	got, ok := cmd().(ModeSelectedMsg)
	if !ok || got.ID != "write" || got.Label != "Write" {
		t.Fatalf("msg = %#v", cmd())
	}
	if v := d.View(); v == "" {
		t.Fatal("empty view")
	}
	_, cmd = d.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if _, ok := cmd().(CloseModeDialogMsg); !ok {
		t.Fatal("esc must close")
	}
}
