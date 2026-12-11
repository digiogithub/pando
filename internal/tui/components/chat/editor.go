package chat

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"unicode"

	"github.com/atotto/clipboard"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/digiogithub/pando/internal/app"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/session"
	"github.com/digiogithub/pando/internal/tui/components/dialog"
	"github.com/digiogithub/pando/internal/tui/layout"
	"github.com/digiogithub/pando/internal/tui/styles"
	"github.com/digiogithub/pando/internal/tui/theme"
	"github.com/digiogithub/pando/internal/tui/util"
	tuizone "github.com/digiogithub/pando/internal/tui/zone"
)

const maxEditorLines = 10

type editorCmp struct {
	width        int
	height       int
	app          *app.App
	session      session.Session
	goal         *GoalState
	textarea     textarea.Model
	attachments  []message.Attachment
	deleteMode   bool
	inputHistory []string // sent messages for this session, oldest first
	historyIdx   int      // -1 = not navigating; 0..len-1 = index in history
	savedInput   string   // draft saved when entering history navigation mode
	currentLines int      // last emitted line count (for change detection)
	mouseDown    bool
	selectionOn  bool
	selectStartX int
	selectEndX   int
	selectStartY int
	selectEndY   int
}

type EditorKeyMaps struct {
	Send        key.Binding
	NewLine     key.Binding
	OpenEditor  key.Binding
	HistoryPrev key.Binding
	HistoryNext key.Binding
}

type bluredEditorKeyMaps struct {
	Send       key.Binding
	Focus      key.Binding
	OpenEditor key.Binding
}
type DeleteAttachmentKeyMaps struct {
	AttachmentDeleteMode key.Binding
	Escape               key.Binding
	DeleteAllAttachments key.Binding
}

var editorMaps = EditorKeyMaps{
	Send: key.NewBinding(
		key.WithKeys("enter"),
		key.WithHelp("enter", "send message"),
	),
	NewLine: key.NewBinding(
		key.WithKeys("ctrl+enter", "shift+enter", "ctrl+j"),
		key.WithHelp("ctrl+j", "new line"),
	),
	OpenEditor: key.NewBinding(
		key.WithKeys("ctrl+i"),
		key.WithHelp("ctrl+i", "open editor"),
	),
	HistoryPrev: key.NewBinding(
		key.WithKeys("up"),
		key.WithHelp("↑", "previous input"),
	),
	HistoryNext: key.NewBinding(
		key.WithKeys("down"),
		key.WithHelp("↓", "next input"),
	),
}

var DeleteKeyMaps = DeleteAttachmentKeyMaps{
	AttachmentDeleteMode: key.NewBinding(
		key.WithKeys("ctrl+shift+r"),
		key.WithHelp("ctrl+shift+r+{i}", "delete attachment at index i"),
	),
	Escape: key.NewBinding(
		key.WithKeys("esc"),
		key.WithHelp("esc", "cancel delete mode"),
	),
	DeleteAllAttachments: key.NewBinding(
		key.WithKeys("r"),
		key.WithHelp("ctrl+r+r", "delete all attchments"),
	),
}

const (
	maxAttachments = 5
)

func (m *editorCmp) openEditor() tea.Cmd {
	editor := os.Getenv("EDITOR")
	if editor == "" {
		editor = "nvim"
	}

	tmpfile, err := os.CreateTemp("", "msg_*.md")
	if err != nil {
		return util.ReportError(err)
	}
	tmpfile.Close()
	c := exec.Command(editor, tmpfile.Name()) //nolint:gosec
	c.Stdin = os.Stdin
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr
	return tea.ExecProcess(c, func(err error) tea.Msg {
		if err != nil {
			return util.ReportError(err)
		}
		content, err := os.ReadFile(tmpfile.Name())
		if err != nil {
			return util.ReportError(err)
		}
		if len(content) == 0 {
			return util.ReportWarn("Message is empty")
		}
		os.Remove(tmpfile.Name())
		attachments := m.attachments
		m.attachments = nil
		return SendMsg{
			Text:        string(content),
			Attachments: attachments,
		}
	})
}

func (m *editorCmp) Init() tea.Cmd {
	m.currentLines = 3
	return tea.Batch(
		textarea.Blink,
		util.CmdHandler(EditorHeightChangedMsg{Lines: 3}),
	)
}

func (m *editorCmp) contentLines() int {
	n := strings.Count(m.textarea.Value(), "\n") + 1
	if n < 3 {
		return 3
	}
	if n > maxEditorLines {
		return maxEditorLines
	}
	return n
}

func (m *editorCmp) heightChangeCmd() tea.Cmd {
	lines := m.contentLines()
	if lines == m.currentLines {
		return nil
	}
	m.currentLines = lines
	return util.CmdHandler(EditorHeightChangedMsg{Lines: lines})
}

func (m *editorCmp) send() tea.Cmd {
	// Note: we intentionally do NOT reject sending while the agent is busy. When a
	// run is active the message is routed as steering feedback (see
	// ChatPageModel.sendMessage) and injected into the loop at the next safe
	// boundary instead of starting a new run.
	value := m.textarea.Value()
	m.textarea.Reset()
	attachments := m.attachments
	m.attachments = nil
	if value == "" {
		return nil
	}
	// Append to in-memory input history and reset navigation state.
	m.inputHistory = append(m.inputHistory, value)
	m.historyIdx = -1
	m.savedInput = ""
	m.currentLines = 0 // force re-emit on next heightChangeCmd call
	return tea.Batch(
		util.CmdHandler(SendMsg{
			Text:        value,
			Attachments: attachments,
		}),
		util.CmdHandler(EditorHeightChangedMsg{Lines: 3}),
	)
}

// loadSessionHistory retrieves the user messages already sent in the current
// session from the database, oldest first, to pre-populate input history.
func (m *editorCmp) loadSessionHistory() []string {
	if m.session.ID == "" {
		return nil
	}
	msgs, err := m.app.Messages.List(context.Background(), m.session.ID)
	if err != nil || len(msgs) == 0 {
		return nil
	}
	var history []string
	for _, msg := range msgs {
		if msg.Role != message.User || msg.IsSystemUpdate() {
			continue
		}
		if text := msg.Content().Text; text != "" {
			history = append(history, formatUserInput(text))
		}
	}
	return history
}

// FocusChatEditorMsg is sent to the chat editor to request textarea focus.
type FocusChatEditorMsg struct{}

// BlurChatEditorMsg is sent to the chat editor to relinquish textarea focus.
type BlurChatEditorMsg struct{}

// ShowSlashCompletionMsg is emitted when "/" is typed at the start of an empty editor.
type ShowSlashCompletionMsg struct{}

func (m *editorCmp) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch msg := msg.(type) {
	case FocusChatEditorMsg:
		m.textarea.Focus()
		return m, textarea.Blink
	case BlurChatEditorMsg:
		m.textarea.Blur()
		return m, nil
	case dialog.ThemeChangedMsg:
		m.textarea = CreateTextArea(&m.textarea)
	case dialog.CompletionSelectedMsg:
		existingValue := m.textarea.Value()
		searchValue := msg.SearchString
		replacementValue := msg.CompletionValue
		if strings.HasPrefix(searchValue, "/") && strings.HasPrefix(replacementValue, "/") && strings.Contains(existingValue, "//") {
			replacementValue = strings.TrimPrefix(replacementValue, "/")
		}
		modifiedValue := strings.Replace(existingValue, searchValue, replacementValue, 1)
		m.textarea.SetValue(modifiedValue)
		// SetValue calls Reset() internally which moves the viewport to the top.
		// Trigger repositionView by running a no-op Update so the viewport scrolls
		// to follow the cursor.
		m.textarea, cmd = m.textarea.Update(nil)
		return m, cmd
	case SessionSelectedMsg:
		if msg.ID != m.session.ID {
			m.session = msg
			m.goal = nil
			m.inputHistory = m.loadSessionHistory()
			m.historyIdx = -1
			m.savedInput = ""
		}
		return m, nil
	case GoalUpdatedMsg:
		if msg.SessionID == m.session.ID {
			m.goal = msg.Goal
			if m.goalRunning() {
				m.textarea.Blur()
				return m, nil
			}
		}
	case dialog.AttachmentAddedMsg:
		if m.goalRunning() {
			return m, nil
		}
		if len(m.attachments) >= maxAttachments {
			logging.ErrorPersist(fmt.Sprintf("cannot add more than %d images", maxAttachments))
			return m, cmd
		}
		m.attachments = append(m.attachments, msg.Attachment)
	case tea.MouseMsg:
		if m.goalRunning() {
			return m, nil
		}
		if msg.Button == tea.MouseButtonLeft {
			zone := tuizone.Manager.Get(tuizone.ChatEditorViewport)
			if zone != nil && zone.InBounds(msg) {
				relX, relY := zone.Pos(msg)
				switch msg.Action {
				case tea.MouseActionPress:
					m.mouseDown = true
					m.selectionOn = false
					m.selectStartX = relX
					m.selectEndX = relX
					m.selectStartY = relY
					m.selectEndY = relY
				case tea.MouseActionMotion:
					if m.mouseDown {
						m.selectEndX = relX
						m.selectEndY = relY
						if m.selectStartX != m.selectEndX || m.selectStartY != m.selectEndY {
							m.selectionOn = true
						}
					}
				case tea.MouseActionRelease:
					m.mouseDown = false
					m.selectEndX = relX
					m.selectEndY = relY
					if m.selectStartX != m.selectEndX || m.selectStartY != m.selectEndY {
						m.selectionOn = true
						if text := m.selectedPromptText(); text != "" {
							_ = clipboard.WriteAll(text)
						}
					}
				}
			}
		}
	case tea.KeyMsg:
		if m.goalRunning() {
			return m, nil
		}
		if key.Matches(msg, DeleteKeyMaps.AttachmentDeleteMode) {
			m.deleteMode = true
			return m, nil
		}
		if key.Matches(msg, DeleteKeyMaps.DeleteAllAttachments) && m.deleteMode {
			m.deleteMode = false
			m.attachments = nil
			return m, nil
		}
		if m.deleteMode && len(msg.Runes) > 0 && unicode.IsDigit(msg.Runes[0]) {
			num := int(msg.Runes[0] - '0')
			m.deleteMode = false
			if num < 10 && len(m.attachments) > num {
				if num == 0 {
					m.attachments = m.attachments[num+1:]
				} else {
					m.attachments = slices.Delete(m.attachments, num, num+1)
				}
				return m, nil
			}
		}
		if key.Matches(msg, messageKeys.PageUp) || key.Matches(msg, messageKeys.PageDown) ||
			key.Matches(msg, messageKeys.HalfPageUp) || key.Matches(msg, messageKeys.HalfPageDown) {
			return m, nil
		}
		if key.Matches(msg, editorMaps.OpenEditor) {
			if m.app.CoderAgent.IsSessionBusy(m.session.ID) {
				return m, util.ReportWarn("Agent is working, please wait...")
			}
			return m, m.openEditor()
		}
		if key.Matches(msg, DeleteKeyMaps.Escape) {
			m.deleteMode = false
			return m, nil
		}
		if m.textarea.Focused() && key.Matches(msg, editorMaps.NewLine) {
			m.textarea.InsertString("\n")
			// Do NOT return early: fall through to m.textarea.Update(msg) below so
			// that repositionView() is called and the viewport scrolls to the new
			// cursor position. ctrl+j / shift+enter have no printable Runes, so
			// the textarea.Update call is a no-op for content but does trigger
			// the viewport reposition.
		}
		if m.textarea.Focused() && key.Matches(msg, editorMaps.Send) {
			return m, m.send()
		}
		// Slash command completion: "/" at the start of an empty textarea
		if m.textarea.Focused() && len(msg.Runes) == 1 && msg.Runes[0] == '/' && m.textarea.Value() == "" {
			m.textarea, cmd = m.textarea.Update(msg)
			return m, tea.Batch(cmd, util.CmdHandler(ShowSlashCompletionMsg{}))
		}
		// History navigation: Up navigates to older sent messages.
		// Only activate when the cursor is on the first line so normal
		// cursor movement within multiline text is not affected.
		if m.textarea.Focused() && key.Matches(msg, editorMaps.HistoryPrev) {
			if m.textarea.Line() == 0 && len(m.inputHistory) > 0 {
				if m.historyIdx == -1 {
					m.savedInput = m.textarea.Value()
					m.historyIdx = len(m.inputHistory) - 1
				} else if m.historyIdx > 0 {
					m.historyIdx--
				}
				m.textarea.SetValue(m.inputHistory[m.historyIdx])
				m.textarea.CursorEnd()
				// SetValue+CursorEnd don't call repositionView internally.
				// Run a no-op Update so the viewport scrolls to show the cursor.
				m.textarea, cmd = m.textarea.Update(nil)
				return m, tea.Batch(cmd, m.heightChangeCmd())
			}
		}
		// History navigation: Down navigates toward newer messages.
		// When the newest entry is reached, the saved draft is restored.
		// Only active while already navigating history.
		if m.textarea.Focused() && key.Matches(msg, editorMaps.HistoryNext) && m.historyIdx != -1 {
			if m.historyIdx < len(m.inputHistory)-1 {
				m.historyIdx++
				m.textarea.SetValue(m.inputHistory[m.historyIdx])
				m.textarea.CursorEnd()
			} else {
				m.historyIdx = -1
				m.textarea.SetValue(m.savedInput)
				m.textarea.CursorEnd()
			}
			// SetValue+CursorEnd don't call repositionView internally.
			// Run a no-op Update so the viewport scrolls to show the cursor.
			m.textarea, cmd = m.textarea.Update(nil)
			return m, tea.Batch(cmd, m.heightChangeCmd())
		}

	}
	m.textarea, cmd = m.textarea.Update(msg)
	return m, tea.Batch(cmd, m.heightChangeCmd())
}

func (m *editorCmp) View() string {
	t := theme.CurrentTheme()

	// Style the prompt with theme colors
	style := lipgloss.NewStyle().
		Padding(0, 0, 0, 1).
		Bold(true).
		Foreground(t.Primary()).
		Background(t.Background())

	if m.goalRunning() {
		disabled := styles.BaseStyle().
			Foreground(t.TextMuted()).
			Render("Goal in progress — input disabled. Press Ctrl+C to cancel.")
		return tuizone.MarkChatEditorViewport(lipgloss.JoinHorizontal(lipgloss.Top, style.Render(">"), disabled))
	}

	if len(m.attachments) == 0 {
		return tuizone.MarkChatEditorViewport(lipgloss.JoinHorizontal(lipgloss.Top, style.Render(">"), m.textarea.View()))
	}
	m.textarea.SetHeight(m.height - 1)
	return tuizone.MarkChatEditorViewport(lipgloss.JoinVertical(lipgloss.Top,
		m.attachmentsContent(),
		lipgloss.JoinHorizontal(lipgloss.Top, style.Render(">"),
			m.textarea.View()),
	))
}

func (m *editorCmp) selectedPromptText() string {
	lines := strings.Split(m.textarea.Value(), "\n")
	if len(lines) == 0 {
		return ""
	}

	startY, endY := m.selectStartY, m.selectEndY
	startX, endX := m.selectStartX, m.selectEndX
	if startY > endY || (startY == endY && startX > endX) {
		startY, endY = endY, startY
		startX, endX = endX, startX
	}

	startY = clampSelectionColumn(startY, len(lines)-1)
	endY = clampSelectionColumn(endY, len(lines)-1)
	if startY > endY {
		return ""
	}

	selected := make([]string, 0, endY-startY+1)
	for lineIdx := startY; lineIdx <= endY; lineIdx++ {
		line := []rune(lines[lineIdx])
		lineStart := 0
		lineEnd := len(line)

		switch {
		case startY == endY:
			lineStart = clampSelectionColumn(startX-1, len(line))
			lineEnd = clampSelectionColumn(endX-1, len(line))
		case lineIdx == startY:
			lineStart = clampSelectionColumn(startX-1, len(line))
		case lineIdx == endY:
			lineEnd = clampSelectionColumn(endX-1, len(line))
		}

		if lineStart > lineEnd {
			lineStart, lineEnd = lineEnd, lineStart
		}
		selected = append(selected, string(line[lineStart:lineEnd]))
	}

	return strings.TrimRight(strings.Join(selected, "\n"), "\n")
}

func (m *editorCmp) SetSize(width, height int) tea.Cmd {
	m.width = width
	m.height = height
	m.textarea.SetWidth(width - 3) // account for the ">" prompt and padding
	m.textarea.SetHeight(height)
	return nil
}

func (m *editorCmp) GetSize() (int, int) {
	return m.textarea.Width(), m.textarea.Height()
}

func (m *editorCmp) attachmentsContent() string {
	var styledAttachments []string
	t := theme.CurrentTheme()
	attachmentStyles := styles.BaseStyle().
		MarginLeft(1).
		Background(t.TextMuted()).
		Foreground(t.Text())
	for i, attachment := range m.attachments {
		var filename string
		if len(attachment.FileName) > 10 {
			filename = fmt.Sprintf(" %s %s...", styles.DocumentIcon, attachment.FileName[0:7])
		} else {
			filename = fmt.Sprintf(" %s %s", styles.DocumentIcon, attachment.FileName)
		}
		if m.deleteMode {
			filename = fmt.Sprintf("%d%s", i, filename)
		}
		styledAttachments = append(styledAttachments, attachmentStyles.Render(filename))
	}
	content := lipgloss.JoinHorizontal(lipgloss.Left, styledAttachments...)
	return content
}

func (m *editorCmp) BindingKeys() []key.Binding {
	bindings := []key.Binding{}
	bindings = append(bindings, layout.KeyMapToSlice(editorMaps)...)
	bindings = append(bindings, layout.KeyMapToSlice(DeleteKeyMaps)...)
	return bindings
}

func CreateTextArea(existing *textarea.Model) textarea.Model {
	t := theme.CurrentTheme()
	bgColor := t.Background()
	textColor := t.Text()
	textMutedColor := t.TextMuted()

	ta := textarea.New()
	ta.BlurredStyle.Base = styles.BaseStyle().Background(bgColor).Foreground(textColor)
	ta.BlurredStyle.CursorLine = styles.BaseStyle().Background(bgColor)
	ta.BlurredStyle.Placeholder = styles.BaseStyle().Background(bgColor).Foreground(textMutedColor)
	ta.BlurredStyle.Text = styles.BaseStyle().Background(bgColor).Foreground(textColor)
	ta.FocusedStyle.Base = styles.BaseStyle().Background(bgColor).Foreground(textColor)
	ta.FocusedStyle.CursorLine = styles.BaseStyle().Background(bgColor)
	ta.FocusedStyle.Placeholder = styles.BaseStyle().Background(bgColor).Foreground(textMutedColor)
	ta.FocusedStyle.Text = styles.BaseStyle().Background(bgColor).Foreground(textColor)

	ta.Prompt = " "
	ta.ShowLineNumbers = false
	ta.CharLimit = -1

	if existing != nil {
		ta.SetValue(existing.Value())
		ta.SetWidth(existing.Width())
		ta.SetHeight(existing.Height())
	}

	ta.Focus()
	return ta
}

func NewEditorCmp(app *app.App) tea.Model {
	ta := CreateTextArea(nil)
	return &editorCmp{
		app:        app,
		textarea:   ta,
		historyIdx: -1,
	}
}

func (m *editorCmp) goalRunning() bool {
	return m.goal != nil && m.goal.IsRunning()
}
