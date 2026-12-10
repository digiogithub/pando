package tui

import (
	"context"
	"net/url"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/digiogithub/pando/internal/auth"
	"github.com/digiogithub/pando/internal/extensions"
	"github.com/digiogithub/pando/internal/tui/theme"
	"github.com/digiogithub/pando/pkg/extension"
)

// The start-up gate screen (CORE-27). While an extension keeps the host closed
// the TUI shows what the extension says (title, message, link, the step it
// offers) instead of the application, and swallows every key but the ones that
// act on the gate. The agent and the model providers refuse work on their own;
// this is the part a person sees. It polls the gate in this process, so the
// application takes over by itself when it opens.

// gatePollInterval is how often the gate is asked while the TUI runs.
const gatePollInterval = 2 * time.Second

// gateActionTimeout bounds the step a person starts from the gate screen.
const gateActionTimeout = 30 * time.Second

// gateStateMsg carries a fresh gate state. rearm is true for the periodic poll
// and false for the one-shot refresh after an action.
type gateStateMsg struct {
	state extension.GateState
	rearm bool
}

// gateActionDoneMsg reports the end of the step a person started.
type gateActionDoneMsg struct{ err error }

// gateModel is the gate screen. It is separate from appModel so its behaviour
// is testable without building the whole application.
type gateModel struct {
	state         extension.GateState
	width, height int
	busy          bool
	errMsg        string

	// check, runAction and openLink are the host's own by default and replaced
	// in tests.
	check     func() extension.GateState
	runAction func(ctx context.Context, route string) error
	openLink  func(link string) error
}

func newGateModel() gateModel {
	g := gateModel{
		check:     extensions.CurrentGate,
		runAction: extensions.RunGateAction,
		openLink:  auth.OpenBrowser,
	}
	g.state = g.check()
	return g
}

// closed reports whether the gate screen is up.
func (g gateModel) closed() bool { return !g.state.Ready }

// pollCmd asks the gate again after the poll interval. It returns nil on a host
// with no gate, so a plain TUI starts no timer.
func (g gateModel) pollCmd() tea.Cmd {
	if !extensions.HasGate() && g.state.Ready {
		return nil
	}
	check := g.check
	return tea.Tick(gatePollInterval, func(time.Time) tea.Msg {
		return gateStateMsg{state: check(), rearm: true}
	})
}

// refreshCmd asks the gate once, now.
func (g gateModel) refreshCmd() tea.Cmd {
	check := g.check
	return func() tea.Msg { return gateStateMsg{state: check()} }
}

// Update handles the gate's own messages and, while it is closed, every key
// and mouse event. handled reports that the application must not see msg.
func (g gateModel) Update(msg tea.Msg) (gateModel, tea.Cmd, bool) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		g.width, g.height = msg.Width, msg.Height
		return g, nil, false

	case gateStateMsg:
		g.state = msg.state
		var next tea.Cmd
		if msg.rearm {
			next = g.pollCmd()
		}
		return g, next, true

	case gateActionDoneMsg:
		g.busy = false
		g.errMsg = ""
		if msg.err != nil {
			g.errMsg = msg.err.Error()
		}
		return g, g.refreshCmd(), true
	}

	if !g.closed() {
		return g, nil, false
	}

	switch msg := msg.(type) {
	case tea.MouseMsg:
		return g, nil, true
	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c", "q", "esc":
			return g, tea.Quit, true
		case "enter", " ":
			if g.state.Action == nil || g.busy {
				return g, nil, true
			}
			g.busy = true
			g.errMsg = ""
			run, route := g.runAction, g.state.Action.Route
			return g, func() tea.Msg {
				ctx, cancel := context.WithTimeout(context.Background(), gateActionTimeout)
				defer cancel()
				return gateActionDoneMsg{err: run(ctx, route)}
			}, true
		case "o":
			if link := safeGateLink(g.state.Link); link != "" {
				open := g.openLink
				return g, func() tea.Msg {
					_ = open(link)
					return nil
				}, true
			}
			return g, nil, true
		}
		return g, nil, true
	}
	return g, nil, false
}

// safeGateLink returns link when it is an http or https address and "" for
// anything else: the link comes from an extension and is handed to the
// operating system's opener.
func safeGateLink(link string) string {
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return u.String()
}

// View renders the gate screen, centred.
func (g gateModel) View() string {
	t := theme.CurrentTheme()
	width := 60
	if g.width > 0 && g.width-6 < width {
		width = max(20, g.width-6)
	}
	box := lipgloss.NewStyle().Width(width)

	title := g.state.Title
	if title == "" {
		title = "Not available yet"
	}
	lines := []string{
		lipgloss.NewStyle().Bold(true).Foreground(t.Primary()).Render(title),
	}
	if g.state.Message != "" {
		lines = append(lines, "", box.Render(g.state.Message))
	}
	if g.state.Link != "" && safeGateLink(g.state.Link) != "" {
		lines = append(lines, "", box.Foreground(t.TextMuted()).Render(g.state.Link),
			lipgloss.NewStyle().Foreground(t.TextMuted()).Render("o  open the page"))
	}
	if a := g.state.Action; a != nil {
		label := a.Label
		if g.busy {
			label += "…"
		}
		lines = append(lines, "", lipgloss.NewStyle().Bold(true).Foreground(t.Primary()).Render("enter  "+label))
	}
	if g.errMsg != "" {
		lines = append(lines, "", box.Foreground(t.Error()).Render(g.errMsg))
	}
	lines = append(lines, "", lipgloss.NewStyle().Foreground(t.TextMuted()).Render("ctrl+c  quit"))

	panel := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(t.BorderNormal()).
		Padding(1, 3).
		Render(strings.Join(lines, "\n"))
	if g.width > 0 && g.height > 0 {
		return lipgloss.Place(g.width, g.height, lipgloss.Center, lipgloss.Center, panel)
	}
	return panel
}
