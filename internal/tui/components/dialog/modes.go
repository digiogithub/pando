package dialog

import (
	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/digiogithub/pando/internal/tui/layout"
	"github.com/digiogithub/pando/internal/tui/styles"
	"github.com/digiogithub/pando/internal/tui/theme"
	"github.com/digiogithub/pando/internal/tui/util"
	"github.com/digiogithub/pando/pkg/extension"
)

// ModeSelectedMsg is sent when the user picks an operating mode.
type ModeSelectedMsg struct {
	ID    string
	Label string
}

// CloseModeDialogMsg is sent when the mode dialog is dismissed.
type CloseModeDialogMsg struct{}

// ModeDialog is the operating-mode picker. It replaces the model dialog when an
// extension offers modes: it lists names and one-line descriptions only, so the
// user never learns which model serves a mode.
type ModeDialog interface {
	tea.Model
	layout.Bindings
	// SetModes fills the list and marks the mode currently in force.
	SetModes(modes []extension.Mode, selected string)
}

type modeDialogCmp struct {
	modes    []extension.Mode
	selected string
	idx      int
}

type modeKeyMap struct {
	Enter, Escape, Up, Down key.Binding
}

var modeKeys = modeKeyMap{
	Enter:  key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "select mode")),
	Escape: key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "close")),
	Up:     key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑/k", "previous mode")),
	Down:   key.NewBinding(key.WithKeys("down", "j"), key.WithHelp("↓/j", "next mode")),
}

// NewModeDialogCmp creates the mode picker.
func NewModeDialogCmp() ModeDialog { return &modeDialogCmp{} }

func (d *modeDialogCmp) Init() tea.Cmd { return nil }

func (d *modeDialogCmp) SetModes(modes []extension.Mode, selected string) {
	d.modes, d.selected, d.idx = modes, selected, 0
	for i, m := range modes {
		if m.ID == selected {
			d.idx = i
		}
	}
}

func (d *modeDialogCmp) BindingKeys() []key.Binding { return layout.KeyMapToSlice(modeKeys) }

func (d *modeDialogCmp) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	km, ok := msg.(tea.KeyMsg)
	if !ok {
		return d, nil
	}
	switch {
	case key.Matches(km, modeKeys.Enter):
		if len(d.modes) == 0 {
			return d, nil
		}
		m := d.modes[d.idx]
		return d, util.CmdHandler(ModeSelectedMsg{ID: m.ID, Label: m.Label})
	case key.Matches(km, modeKeys.Escape):
		return d, util.CmdHandler(CloseModeDialogMsg{})
	case key.Matches(km, modeKeys.Up):
		if d.idx > 0 {
			d.idx--
		}
	case key.Matches(km, modeKeys.Down):
		if d.idx < len(d.modes)-1 {
			d.idx++
		}
	}
	return d, nil
}

func (d *modeDialogCmp) View() string {
	t := theme.CurrentTheme()
	base := styles.BaseStyle()
	title := base.Foreground(t.Primary()).Bold(true).Padding(0, 1).Render("Select mode")

	width := 40
	for _, m := range d.modes {
		width = max(width, lipgloss.Width(m.Label)+4, lipgloss.Width(m.Description)+4)
	}
	var lines []string
	if len(d.modes) == 0 {
		lines = append(lines, base.Width(width).Padding(0, 1).Render("No modes available"))
	}
	for i, m := range d.modes {
		mark := "  "
		if m.ID == d.selected {
			mark = "• "
		}
		item := base.Width(width).Padding(0, 1)
		name := base.Foreground(t.Text()).Render(mark + m.Label)
		desc := base.Foreground(t.TextMuted()).Render("  " + m.Description)
		if i == d.idx {
			item = item.Background(t.SelectionBackground()).Foreground(t.SelectionForeground()).Bold(true)
			name = base.Foreground(t.SelectionForeground()).Bold(true).Render(mark + m.Label)
			desc = base.Foreground(t.SelectionForeground()).Render("  " + m.Description)
		}
		body := name
		if m.Description != "" {
			body = lipgloss.JoinVertical(lipgloss.Left, name, desc)
		}
		lines = append(lines, item.Render(body))
	}
	content := lipgloss.JoinVertical(lipgloss.Left, title, base.Width(width).Render(""),
		lipgloss.JoinVertical(lipgloss.Left, lines...))
	return base.Padding(1, 2).
		Border(lipgloss.RoundedBorder()).
		BorderBackground(t.Background()).
		BorderForeground(t.TextMuted()).
		Width(lipgloss.Width(content) + 4).
		Render(content)
}
