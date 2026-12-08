package chat

import (
	"fmt"
	"strings"
	"sync/atomic"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/tui/theme"
)

// minimalMode switches the TUI to the scrollback-native layout (`pando
// --minimal`): finished messages are printed once into the terminal's own
// scrollback with tea.Println, and only a small live region (streaming tail,
// working line, editor, status bar) is redrawn by bubbletea. There is no alt
// screen, no mouse capture and no viewport scrolling.
var minimalMode atomic.Bool

// SetMinimalMode enables or disables the scrollback-native chat rendering.
func SetMinimalMode(on bool) { minimalMode.Store(on) }

// IsMinimalMode reports whether the scrollback-native chat rendering is active.
func IsMinimalMode() bool { return minimalMode.Load() }

// minimalMinLiveRows is the smallest cap of the live tail, in rows.
const minimalMinLiveRows = 3

// printScrollback returns a command that prints text once into the terminal
// scrollback, followed by a blank spacer line. Empty text prints nothing.
func printScrollback(text string) tea.Cmd {
	if strings.TrimSpace(ansi.Strip(text)) == "" {
		return nil
	}
	return tea.Println(text + "\n")
}

// minimalSeparator renders a dim, full-width separator line with a label.
func minimalSeparator(label string, width int) string {
	fill := "─"
	if IsPlainMode() {
		fill = "-"
	}
	text := fill + fill + " " + label + " "
	if pad := width - lipgloss.Width(text); pad > 0 {
		text += strings.Repeat(fill, pad)
	}
	if IsPlainMode() {
		return text
	}
	return lipgloss.NewStyle().Foreground(theme.CurrentTheme().TextMuted()).Render(text)
}

// cleanBlock strips the background-fill padding that lipgloss/markdown add to
// reach the full width, so the scrollback text is clean when copied or scraped.
func cleanBlock(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		visible := strings.TrimRight(ansi.Strip(line), " ")
		if visible == "" {
			lines[i] = ""
			continue
		}
		w := lipgloss.Width(visible)
		if lipgloss.Width(line) > w {
			line = ansi.Truncate(line, w, "")
			if strings.Contains(line, "\x1b") {
				line += "\x1b[m"
			}
		}
		lines[i] = line
	}
	return strings.Join(lines, "\n")
}

// resetCommitted forgets everything printed so far. header, when not empty, is
// printed before the next commit.
func (m *messagesCmp) resetCommitted(header string) {
	m.committed = make(map[string]bool)
	m.commitCursor = 0
	m.liveContent = ""
	m.pendingHeader = header
}

// messagesService returns the message service, or nil when there is no app
// (unit tests).
func (m *messagesCmp) messagesService() message.Service {
	if m.app == nil {
		return nil
	}
	return m.app.Messages
}

// sessionBusy reports whether the session's agent is running.
func (m *messagesCmp) sessionBusy() bool {
	if m.busyFn != nil {
		return m.busyFn()
	}
	if m.app == nil || m.app.CoderAgent == nil {
		return false
	}
	return m.app.CoderAgent.IsSessionBusy(m.session.ID)
}

// isCommittable reports whether messages[idx] is final and can be printed to
// the scrollback. While the agent is busy: user and tool messages are always
// final; an assistant message is final once it is finished and every tool call
// it made has a result (so nothing is still pending, e.g. a permission prompt).
// When the agent is idle everything is final.
func (m *messagesCmp) isCommittable(idx int, busy bool) bool {
	if !busy {
		return true
	}
	msg := m.messages[idx]
	if msg.Role != message.Assistant {
		return true
	}
	if !msg.IsFinished() {
		return false
	}
	for _, tc := range msg.ToolCalls() {
		if findToolResponse(tc.ID, m.messages[idx+1:]) == nil {
			return false
		}
	}
	return true
}

// renderCommitted renders messages[idx] for the scrollback (no focus styling).
func (m *messagesCmp) renderCommitted(idx int) string {
	msg := m.messages[idx]
	switch msg.Role {
	case message.User:
		return renderUserMessage(msg, false, m.width, 0).content
	case message.Assistant:
		svc := m.messagesService()
		isSummary := m.session.SummaryMessageID == msg.ID
		parts := renderAssistantMessage(msg, idx, m.messages, svc, "", isSummary, m.width, 0)
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			out = append(out, p.content)
		}
		return strings.Join(out, "\n\n")
	}
	// Tool results render inside the assistant message that made the call.
	return ""
}

// commitFrontier advances the commit cursor over the leading run of committable
// messages and returns the text to print: the pending header plus every newly
// committed block, joined into one string so a single Println keeps the order.
// A message ID is never emitted twice.
func (m *messagesCmp) commitFrontier() string {
	if m.width <= 0 {
		return ""
	}
	if m.committed == nil {
		m.committed = make(map[string]bool)
	}
	busy := m.sessionBusy()
	var blocks []string
	if m.pendingHeader != "" {
		blocks = append(blocks, m.pendingHeader)
		m.pendingHeader = ""
	}
	for m.commitCursor < len(m.messages) {
		idx := m.commitCursor
		id := m.messages[idx].ID
		if m.committed[id] {
			m.commitCursor++
			continue
		}
		if !m.isCommittable(idx, busy) {
			break
		}
		if block := cleanBlock(m.renderCommitted(idx)); strings.TrimSpace(ansi.Strip(block)) != "" {
			blocks = append(blocks, block)
		}
		m.committed[id] = true
		m.commitCursor++
	}
	return strings.Join(blocks, "\n\n")
}

// flushCmd commits what can be committed and returns the Println command (nil
// when there is nothing new). The live tail is re-rendered after a commit.
func (m *messagesCmp) flushCmd() tea.Cmd {
	cursor := m.commitCursor
	text := m.commitFrontier()
	if m.commitCursor != cursor {
		m.renderView()
	}
	return printScrollback(text)
}

// joinLive joins the rendered uncommitted messages into the live tail.
func (m *messagesCmp) joinLive() string {
	parts := make([]string, 0, len(m.uiMessages))
	for _, u := range m.uiMessages {
		parts = append(parts, u.content)
	}
	return cleanBlock(strings.Join(parts, "\n\n"))
}

// liveMaxRows is the row cap of the live tail: about half of the height given
// to the messages area, never below minimalMinLiveRows.
func (m *messagesCmp) liveMaxRows() int {
	return max(minimalMinLiveRows, m.height/2)
}

// capTail keeps at most maxRows rows of s. When s is taller, the last
// maxRows-1 rows are shown under a dim "… N lines above" hint.
func capTail(s string, maxRows int) string {
	lines := strings.Split(s, "\n")
	if maxRows < 2 || len(lines) <= maxRows {
		return s
	}
	keep := maxRows - 1
	hidden := len(lines) - keep
	hint := fmt.Sprintf("… %d lines above", hidden)
	if IsPlainMode() {
		hint = fmt.Sprintf("... %d lines above", hidden)
	} else {
		hint = lipgloss.NewStyle().Foreground(theme.CurrentTheme().TextMuted()).Render(hint)
	}
	return hint + "\n" + strings.Join(lines[len(lines)-keep:], "\n")
}

// LiveView renders the live region of the messages: the capped streaming tail
// followed by the working line. It is empty when there is nothing to show.
func (m *messagesCmp) LiveView() string {
	var parts []string
	if tail := strings.Trim(m.liveContent, "\n"); strings.TrimSpace(ansi.Strip(tail)) != "" {
		parts = append(parts, capTail(tail, m.liveMaxRows()))
	}
	if w := cleanBlock(m.working()); strings.TrimSpace(ansi.Strip(w)) != "" {
		parts = append(parts, w)
	}
	return strings.Join(parts, "\n")
}
