package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/digiogithub/pando/internal/app"
	"github.com/digiogithub/pando/internal/auth"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/cronjob"
	"github.com/digiogithub/pando/internal/design"
	"github.com/digiogithub/pando/internal/evaluator"
	"github.com/digiogithub/pando/internal/extensions"
	"github.com/digiogithub/pando/internal/llm/agent"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/lsp/protocol"
	"github.com/digiogithub/pando/internal/notify"
	"github.com/digiogithub/pando/internal/permission"
	"github.com/digiogithub/pando/internal/project"
	"github.com/digiogithub/pando/internal/pubsub"
	"github.com/digiogithub/pando/internal/session"
	"github.com/digiogithub/pando/internal/skills"
	"github.com/digiogithub/pando/internal/tui/components/chat"
	"github.com/digiogithub/pando/internal/tui/components/core"
	"github.com/digiogithub/pando/internal/tui/components/dialog"
	"github.com/digiogithub/pando/internal/tui/components/editor"
	"github.com/digiogithub/pando/internal/tui/components/filetree"
	"github.com/digiogithub/pando/internal/tui/components/terminal"
	"github.com/digiogithub/pando/internal/tui/layout"
	"github.com/digiogithub/pando/internal/tui/page"
	"github.com/digiogithub/pando/internal/tui/theme"
	"github.com/digiogithub/pando/internal/tui/util"
	tuizone "github.com/digiogithub/pando/internal/tui/zone"
	"github.com/digiogithub/pando/internal/userinput"
	"github.com/digiogithub/pando/pkg/product"
	"go.dalton.dog/bubbleup"
)

type startCompactSessionMsg struct{}

// evaluateSessionMsg asks the model to evaluate the currently selected session.
type evaluateSessionMsg struct{}

// feedbackSessionMsg records explicit good/bad feedback for the selected session.
type feedbackSessionMsg struct{ rating string }

type originalWindowTitleMsg struct {
	title string
}

type designAutoOpenedMsg struct {
	url string
	err error
}

const pandoWindowTitleBase = "木 Pando"

func sessionWindowTitle(title string) string {
	if title == "" || title == "New Session" {
		return pandoWindowTitleBase
	}
	runes := []rune(title)
	if len(runes) > 40 {
		return pandoWindowTitleBase + " | " + string(runes[:37]) + "..."
	}
	return pandoWindowTitleBase + " | " + title
}

func sessionWindowTitleRunning(title string) string {
	const runningPrefix = "⟳ " + pandoWindowTitleBase
	if title == "" || title == "New Session" {
		return runningPrefix
	}
	runes := []rune(title)
	if len(runes) > 40 {
		return runningPrefix + " | " + string(runes[:37]) + "..."
	}
	return runningPrefix + " | " + title
}

// terminalFocusChangedMsg updates terminal focus on the live app model copy
// stored by Bubble Tea. The terminal panel itself is mutated through a shared
// pointer, but appModel.terminalFocused must be updated via a message because
// appModel.Update uses a value receiver.
type terminalFocusChangedMsg struct {
	focused bool
}

type appModel struct {
	// gate is the start-up gate screen (CORE-27): while an extension keeps the
	// host closed it replaces the application and swallows its input.
	gate            gateModel
	width, height   int
	currentPage     page.PageID
	previousPage    page.PageID
	pages           map[page.PageID]tea.Model
	loadedPages     map[page.PageID]bool
	keys            KeyMap
	status          core.StatusCmp
	app             *app.App
	selectedSession session.Session
	// autoApproveOverride remembers a user-driven auto-approve ("auto mode")
	// choice made before a session exists (sessions are created lazily on the
	// first message). nil = no override, fall back to the config default. When
	// the session is finally created it is seeded from this value.
	autoApproveOverride *bool
	originalWindowTitle string
	chatPage            *page.ChatPageModel
	fileTree            filetree.Component
	viewer              editor.FileViewerComponent
	tabBar              *editor.TabBar
	layoutMode          page.ChatLayoutMode

	showPermissions bool
	permissions     dialog.PermissionDialogCmp

	showAskQuestion bool
	askQuestion     dialog.AskQuestionDialogCmp

	showHelp bool
	help     dialog.HelpCmp

	showQuit bool
	quit     dialog.QuitDialog

	showSessionDialog bool
	sessionDialog     dialog.SessionDialog

	showCommandDialog bool
	commandDialog     dialog.CommandDialog
	commands          []dialog.Command

	showModelDialog bool
	modelDialog     dialog.ModelDialog
	// modeDialog replaces the model dialog while an extension offers
	// operating modes (extension.ModeProvider).
	showModeDialog bool
	modeDialog     dialog.ModeDialog

	showInitDialog bool
	initDialog     dialog.InitDialogCmp

	showFilepicker bool
	filepicker     dialog.FilepickerCmp
	filepickerMode string // "attach" or "edit"

	showThemeDialog bool
	themeDialog     dialog.ThemeDialog

	showPersonaDialog bool
	personaDialog     dialog.PersonaDialog

	showProjectsDialog    bool
	projectsDialog        dialog.ProjectsDialog
	showProjectInitDialog bool
	projectInitDialog     dialog.ProjectInitConfirmDialog

	showCronJobsDialog bool
	cronJobsDialog     dialog.CronJobsDialog

	showMultiArgumentsDialog bool
	multiArgumentsDialog     dialog.MultiArgumentsDialogCmp

	showInfoDialog bool
	infoDialog     dialog.InfoDialogCmp

	isCompacting      bool
	compactingMessage string

	isAgentRunning bool

	terminalPanel   *terminal.TerminalPanel
	terminalFocused bool
	designEventsCh  <-chan pubsub.Event[design.Event]
	designAutoOpen  *design.BrowserAutoOpener

	alert bubbleup.AlertModel
}

func currentWindowTitle() tea.Msg {
	return originalWindowTitleMsg{title: os.Getenv("TERM_TITLE")}
}

func RestoreWindowTitle(title string) {
	if title == "" {
		return
	}
	fmt.Printf("\033]2;%s\a", title)
}

func OriginalWindowTitle(model tea.Model) string {
	titledModel, ok := model.(interface{ originalWindowTitleValue() string })
	if !ok {
		return ""
	}
	return titledModel.originalWindowTitleValue()
}

// CurrentSessionID returns the session open in the TUI model, or "" when none
// is selected. It is used after the program exits to evaluate that session.
func CurrentSessionID(model tea.Model) string {
	m, ok := model.(interface{ currentSessionIDValue() string })
	if !ok {
		return ""
	}
	return m.currentSessionIDValue()
}

func (a appModel) currentSessionIDValue() string {
	return a.selectedSession.ID
}

// completeSession asks the evaluator to score a session the user is leaving.
// Sessions whose agent run is still active are skipped: they are not finished,
// and the idle sweeper picks them up later.
func (a *appModel) completeSession(id, reason string) {
	if id == "" || a.app == nil || a.app.Evaluator == nil {
		return
	}
	if a.app.CoderAgent != nil && a.app.CoderAgent.IsSessionBusy(id) {
		return
	}
	_ = session.MarkCompleted(context.Background(), id, reason)
}

func (a appModel) originalWindowTitleValue() string {
	return a.originalWindowTitle
}

func (a appModel) currentSessionWindowTitle() string {
	if a.isAgentRunning {
		return sessionWindowTitleRunning(a.selectedSession.Title)
	}
	return sessionWindowTitle(a.selectedSession.Title)
}

// evaluatorHealthCheck warns in the status bar, once, when the evaluator is
// enabled but nothing was evaluated among the recent sessions or a pattern is
// broken. It waits for the startup backfill so a fresh start does not warn
// about work that is about to happen.
func (a appModel) evaluatorHealthCheck() tea.Cmd {
	if a.app == nil || a.app.Evaluator == nil || !a.app.Evaluator.IsEnabled() {
		return nil
	}
	svc := a.app.Evaluator
	return func() tea.Msg {
		time.Sleep(75 * time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		rep, err := svc.Diagnose(ctx)
		if err != nil || rep == nil {
			return nil
		}
		if line := rep.ProblemLine(); line != "" {
			return util.InfoMsg{Type: util.InfoTypeWarn, Msg: line, TTL: 15 * time.Second}
		}
		return nil
	}
}

func (a appModel) Init() tea.Cmd {
	var cmds []tea.Cmd
	cmds = append(cmds, tea.SetWindowTitle(pandoWindowTitleBase))
	cmds = append(cmds, currentWindowTitle)
	cmd := a.pages[a.currentPage].Init()
	a.loadedPages[a.currentPage] = true
	cmds = append(cmds, cmd)
	cmd = a.status.Init()
	cmds = append(cmds, cmd)
	// Seed the status-bar auto-approve chip from the config default so "auto
	// mode" is visible before any session exists (sessions are created lazily on
	// the first message).
	cmds = append(cmds, util.CmdHandler(core.AutoApproveMsg{Enabled: a.autoApproveDesired()}))
	cmd = a.alert.Init()
	cmds = append(cmds, cmd)
	cmd = a.quit.Init()
	cmds = append(cmds, cmd)
	cmd = a.waitForDesignEvent()
	cmds = append(cmds, cmd)
	cmds = append(cmds, waitForRestartRequired())
	cmds = append(cmds, a.gate.pollCmd())
	cmds = append(cmds, pendingProposalsHintCmd())
	cmd = a.help.Init()
	cmds = append(cmds, cmd)
	cmd = a.sessionDialog.Init()
	cmds = append(cmds, cmd)
	cmd = a.commandDialog.Init()
	cmds = append(cmds, cmd)
	cmd = a.modelDialog.Init()
	cmds = append(cmds, cmd)
	cmd = a.initDialog.Init()
	cmds = append(cmds, cmd)
	cmd = a.filepicker.Init()
	cmds = append(cmds, cmd)
	cmd = a.themeDialog.Init()
	cmds = append(cmds, cmd)
	cmd = a.personaDialog.Init()
	cmds = append(cmds, cmd)
	cmd = a.projectsDialog.Init()
	cmds = append(cmds, cmd)
	cmd = a.projectInitDialog.Init()
	cmds = append(cmds, cmd)
	cmds = append(cmds, a.evaluatorHealthCheck())

	// Check if we should show the init dialog.
	// If .pando/ already exists but .pando.toml is missing, skip the dialog and
	// auto-generate the config file, then navigate to settings.
	cmds = append(cmds, func() tea.Msg {
		if config.HasPandoDirectory() && config.ShouldGenerateLocalConfig() {
			// Pre-initialised project: silently generate config and open settings.
			if err := config.GenerateLocalConfigFile(config.DefaultConfigTemplate); err != nil {
				return util.InfoMsg{Type: util.InfoTypeError, Msg: "Failed to generate config: " + err.Error()}
			}
			return dialog.ConfigGeneratedMsg{Path: product.ConfigFileName("toml")}
		}

		shouldShow, err := config.ShouldShowInitDialog()
		if err != nil {
			return util.InfoMsg{
				Type: util.InfoTypeError,
				Msg:  "Failed to check init status: " + err.Error(),
			}
		}
		return dialog.ShowInitDialogMsg{Show: shouldShow}
	})

	// Show model selector if the configured model is not yet available
	cmds = append(cmds, func() tea.Msg {
		cfg := config.Get()
		if cfg == nil {
			return nil
		}
		agentCfg, ok := cfg.Agents[config.AgentCoder]
		if !ok {
			return dialog.OpenModelDialogMsg{}
		}
		if _, modelOK := models.SupportedModels()[agentCfg.Model]; !modelOK {
			return dialog.OpenModelDialogMsg{}
		}
		return nil
	})
	if !chat.IsMinimalMode() {
		cmds = append(cmds, tea.EnableMouseCellMotion)
	}

	// Fetch MCP gateway favorites count if the gateway is active.
	if a.app != nil && a.app.MCPGateway != nil {
		gw := a.app.MCPGateway
		cmds = append(cmds, func() tea.Msg {
			favorites, err := gw.GetFavorites(context.Background())
			if err != nil {
				return nil
			}
			return core.MCPGatewayMsg{FavoritesCount: len(favorites)}
		})
	}

	return tea.Batch(cmds...)
}

func (a *appModel) waitForDesignEvent() tea.Cmd {
	if a.designEventsCh == nil {
		a.designEventsCh = design.Events().Subscribe(context.Background())
	}
	ch := a.designEventsCh
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return nil
		}
		return ev
	}
}

// designSessionID is the session the design canvas is scoped to. An empty id
// (no session selected yet) means the canvas covers the whole project, which is
// the right answer rather than an error.
func (a *appModel) designSessionID() string { return a.selectedSession.ID }

func (a *appModel) autoOpenDesignArtifact(artifactID string) tea.Cmd {
	return func() tea.Msg {
		presentation, err := design.ResolveCreatedArtifactPresentation(context.Background(), artifactID)
		if err != nil {
			if errors.Is(err, design.ErrNoProvider) {
				return nil
			}
			return designAutoOpenedMsg{err: err}
		}
		// The canvas is the window that opens: one surface per session, showing
		// this artifact being built alongside the ones already there.
		key, url, err := design.AutoOpenTarget(context.Background(), a.designSessionID(), artifactID)
		if err != nil {
			key, url = artifactID, presentation.URL
		}
		if err := a.designAutoOpen.Open(key, url); err != nil {
			return designAutoOpenedMsg{url: url, err: err}
		}
		return designAutoOpenedMsg{url: url}
	}
}

func (a appModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	var cmd tea.Cmd
	// The start-up gate sees every message first: while it is closed the
	// application gets no key or mouse event.
	gate, gateCmd, gateHandled := a.gate.Update(msg)
	a.gate = gate
	if gateHandled {
		return a, gateCmd
	}
	switch msg := msg.(type) {
	case tea.MouseMsg:
		if cmd, handled := a.handleMouse(msg); handled {
			return a, cmd
		}
	case tea.WindowSizeMsg:
		msg.Height -= 1 // Make space for the status bar
		a.width, a.height = msg.Width, msg.Height

		// Resize terminal panel and adjust available height for main content.
		terminalPanelCmd := a.terminalPanel.SetSize(a.width, a.height)
		cmds = append(cmds, terminalPanelCmd)

		// Reduce available height for main content when terminal panel is visible.
		mainMsg := msg
		mainMsg.Height -= a.terminalPanel.PanelHeight()

		s, _ := a.status.Update(msg)
		a.status = s.(core.StatusCmp)
		a.pages[a.currentPage], cmd = a.pages[a.currentPage].Update(mainMsg)
		cmds = append(cmds, cmd)

		prm, permCmd := a.permissions.Update(msg)
		a.permissions = prm.(dialog.PermissionDialogCmp)
		cmds = append(cmds, permCmd)

		aq, aqCmd := a.askQuestion.Update(msg)
		a.askQuestion = aq.(dialog.AskQuestionDialogCmp)
		cmds = append(cmds, aqCmd)

		help, helpCmd := a.help.Update(msg)
		a.help = help.(dialog.HelpCmp)
		cmds = append(cmds, helpCmd)

		session, sessionCmd := a.sessionDialog.Update(msg)
		a.sessionDialog = session.(dialog.SessionDialog)
		cmds = append(cmds, sessionCmd)

		command, commandCmd := a.commandDialog.Update(msg)
		a.commandDialog = command.(dialog.CommandDialog)
		cmds = append(cmds, commandCmd)

		filepicker, filepickerCmd := a.filepicker.Update(msg)
		a.filepicker = filepicker.(dialog.FilepickerCmp)
		cmds = append(cmds, filepickerCmd)

		a.initDialog.SetSize(msg.Width, msg.Height)

		if a.showMultiArgumentsDialog {
			a.multiArgumentsDialog.SetSize(msg.Width, msg.Height)
			args, argsCmd := a.multiArgumentsDialog.Update(msg)
			a.multiArgumentsDialog = args.(dialog.MultiArgumentsDialogCmp)
			cmds = append(cmds, argsCmd, a.multiArgumentsDialog.Init())
		}

		return a, tea.Batch(cmds...)
	// Status
	case util.InfoMsg:
		// Error messages go to bubbleup alert overlay instead of status bar
		if msg.Type == util.InfoTypeError {
			cmds = append(cmds, a.alert.NewAlertCmd(bubbleup.ErrorKey, msg.Msg))
			outAlert, outCmd := a.alert.Update(msg)
			a.alert = outAlert.(bubbleup.AlertModel)
			cmds = append(cmds, outCmd)
			return a, tea.Batch(cmds...)
		}
		s, cmd := a.status.Update(msg)
		a.status = s.(core.StatusCmp)
		cmds = append(cmds, cmd)
		return a, tea.Batch(cmds...)
	case util.AlertMsg:
		if msg.Persist {
			// Persistent alerts last 10 minutes and are dismissed with Esc.
			// Replace a.alert so the command is tied to the long-duration model.
			a.alert = bubbleup.NewAlertModel(60, false, 10*time.Minute).
				WithPosition(bubbleup.TopRightPosition).
				WithMinWidth(20).
				WithUnicodePrefix().
				WithAllowEscToClose()
		}
		cmds = append(cmds, a.alert.NewAlertCmd(msg.Type, msg.Msg))
		outAlert, outCmd := a.alert.Update(msg)
		a.alert = outAlert.(bubbleup.AlertModel)
		cmds = append(cmds, outCmd)
		return a, tea.Batch(cmds...)

	// A Copilot provider account was just added - auto-start the device-code
	// login flow so the verification code is shown immediately.
	case dialog.StartCopilotLoginMsg:
		return a, copilotLoginCommand()

	// Copilot device code received - show persistent alert and start polling.
	case copilotDeviceCodeMsg:
		cmds = append(cmds, util.AlertPersist(bubbleup.WarnKey, msg.instructions))
		cmds = append(cmds, copilotPollCommand(msg.deviceCode))
		return a, tea.Batch(cmds...)

	// Copilot login flow completed - restore default alert duration and show result.
	case copilotLoginDoneMsg:
		a.alert = bubbleup.NewAlertModel(60, false, 5*time.Second).
			WithPosition(bubbleup.TopRightPosition).
			WithMinWidth(20).
			WithUnicodePrefix().
			WithAllowEscToClose()
		if msg.err != nil {
			cmds = append(cmds, a.alert.NewAlertCmd(bubbleup.ErrorKey, fmt.Sprintf("Copilot login failed: %v", msg.err)))
		} else {
			status := auth.GetCopilotAuthStatus()
			cmds = append(cmds, a.alert.NewAlertCmd(bubbleup.InfoKey, status.Message))
		}
		outAlert, outCmd := a.alert.Update(msg)
		a.alert = outAlert.(bubbleup.AlertModel)
		cmds = append(cmds, outCmd)
		return a, tea.Batch(cmds...)

	case dialog.ShowInfoDialogMsg:
		a.infoDialog.SetContent(msg.Title, msg.Content)
		a.showInfoDialog = true
		return a, nil

	case dialog.CloseInfoDialogMsg:
		a.showInfoDialog = false
		return a, nil

	case pubsub.Event[logging.LogMessage]:
		if msg.Payload.Persist {
			switch msg.Payload.Level {
			case "error":
				// Show errors as bubbleup overlay alerts
				cmds = append(cmds, a.alert.NewAlertCmd(bubbleup.ErrorKey, msg.Payload.Message))
				outAlert, outCmd := a.alert.Update(msg)
				a.alert = outAlert.(bubbleup.AlertModel)
				cmds = append(cmds, outCmd)
			case "info":
				s, cmd := a.status.Update(util.InfoMsg{
					Type: util.InfoTypeInfo,
					Msg:  msg.Payload.Message,
					TTL:  msg.Payload.PersistTime,
				})
				a.status = s.(core.StatusCmp)
				cmds = append(cmds, cmd)

			case "warn":
				// Show warnings as bubbleup overlay alerts (top-right toast style)
				cmds = append(cmds, a.alert.NewAlertCmd(bubbleup.WarnKey, msg.Payload.Message))
				outAlert, outCmd := a.alert.Update(msg)
				a.alert = outAlert.(bubbleup.AlertModel)
				cmds = append(cmds, outCmd)
			default:
				s, cmd := a.status.Update(util.InfoMsg{
					Type: util.InfoTypeInfo,
					Msg:  msg.Payload.Message,
					TTL:  msg.Payload.PersistTime,
				})
				a.status = s.(core.StatusCmp)
				cmds = append(cmds, cmd)
			}
		}
	case pubsub.Event[notify.Notification]:
		n := msg.Payload
		switch n.Level {
		case notify.LevelError:
			cmds = append(cmds, a.alert.NewAlertCmd(bubbleup.ErrorKey, n.Message))
			outAlert, outCmd := a.alert.Update(msg)
			a.alert = outAlert.(bubbleup.AlertModel)
			cmds = append(cmds, outCmd)
		case notify.LevelWarn:
			cmds = append(cmds, a.alert.NewAlertCmd(bubbleup.WarnKey, n.Message))
			outAlert, outCmd := a.alert.Update(msg)
			a.alert = outAlert.(bubbleup.AlertModel)
			cmds = append(cmds, outCmd)
		case notify.LevelInfo:
			s, cmd := a.status.Update(util.InfoMsg{
				Type: util.InfoTypeInfo,
				Msg:  n.Message,
				TTL:  n.TTL,
			})
			a.status = s.(core.StatusCmp)
			cmds = append(cmds, cmd)
		}
		return a, tea.Batch(cmds...)

	case pubsub.Event[design.Event]:
		cmds = append(cmds, a.waitForDesignEvent())
		if msg.Type != pubsub.EventType(design.EventCreated) || msg.Payload.Kind != design.EventCreated || msg.Payload.ArtifactID == "" {
			return a, tea.Batch(cmds...)
		}
		cmds = append(cmds, a.autoOpenDesignArtifact(msg.Payload.ArtifactID))
		return a, tea.Batch(cmds...)

	case designAutoOpenedMsg:
		if msg.err != nil {
			logging.Warn("tui: failed to auto-open design preview", "url", msg.url, "error", msg.err)
		}
		return a, nil

	case util.ClearStatusMsg:
		s, _ := a.status.Update(msg)
		a.status = s.(core.StatusCmp)

	// Permission
	case pubsub.Event[permission.PermissionRequest]:
		a.showPermissions = true
		return a, a.permissions.SetPermissions(msg.Payload)
	case dialog.PermissionResponseMsg:
		var cmd tea.Cmd
		switch msg.Action {
		case dialog.PermissionAllow:
			a.app.Permissions.Grant(msg.Permission)
		case dialog.PermissionAllowForSession:
			a.app.Permissions.GrantPersistant(msg.Permission)
		case dialog.PermissionDeny:
			a.app.Permissions.Deny(msg.Permission)
		}
		a.showPermissions = false
		return a, cmd

	// AskUserQuestion
	case pubsub.Event[userinput.QuestionRequest]:
		a.showAskQuestion = true
		return a, a.askQuestion.SetRequest(msg.Payload)
	case dialog.QuestionResponseMsg:
		if msg.Cancelled {
			a.app.UserInput.Cancel(msg.RequestID)
		} else {
			a.app.UserInput.Respond(msg.RequestID, userinput.AskResponse{Answers: msg.Answers})
		}
		a.showAskQuestion = false
		return a, nil

	case page.PageChangeMsg:
		return a, a.moveToPage(msg.ID)

	case page.OrchestratorFilterMsg:
		if filterable, ok := a.pages[page.OrchestratorPage].(page.TagFilterable); ok {
			filterable.SetFilterTag(msg.Tag)
		}
		return a, a.moveToPage(page.OrchestratorPage)

	case dialog.CloseQuitMsg:
		a.showQuit = false
		return a, nil

	case dialog.CloseSessionDialogMsg:
		a.showSessionDialog = false
		return a, nil

	case dialog.CloseCommandDialogMsg:
		a.showCommandDialog = false
		return a, nil

	case terminalFocusChangedMsg:
		logging.Info("tui: terminal focus changed", "focused", msg.focused)
		a.terminalFocused = msg.focused
		if msg.focused {
			a.terminalPanel.Focus()
		} else {
			a.terminalPanel.Blur()
		}
		return a, nil

	case originalWindowTitleMsg:
		if msg.title != "" {
			a.originalWindowTitle = msg.title
		}
		return a, tea.SetWindowTitle(a.currentSessionWindowTitle())

	case chat.CompactSessionMsg:
		// Start compacting the current session (triggered from page via /compact)
		return a, util.CmdHandler(startCompactSessionMsg{})
	case startCompactSessionMsg:
		// Start compacting the current session
		a.isCompacting = true
		a.compactingMessage = "Starting summarization..."

		if a.selectedSession.ID == "" {
			a.isCompacting = false
			return a, util.ReportWarn("No active session to summarize")
		}

		// Start the summarization process
		return a, func() tea.Msg {
			ctx := context.Background()
			a.app.CoderAgent.Summarize(ctx, a.selectedSession.ID)
			return nil
		}

	case pubsub.Event[agent.AgentEvent]:
		payload := msg.Payload
		if payload.Error != nil {
			a.isCompacting = false
			if payload.SessionID == a.selectedSession.ID {
				a.isAgentRunning = false
				cmds = append(cmds, tea.SetWindowTitle(sessionWindowTitle(a.selectedSession.Title)))
			}
			return a, tea.Batch(append(cmds, util.ReportError(payload.Error))...)
		}

		a.compactingMessage = payload.Progress

		// Live context-window token updates: forward to the status bar so the
		// counter reflects consumption as the agent loop runs (tools, file output).
		if payload.Type == agent.AgentEventTypeTokenUsage && payload.TokenUsage != nil {
			tokenMsg := core.TokenUsageMsg{
				SessionID:           payload.SessionID,
				PromptTokens:        payload.TokenUsage.PromptTokens,
				CompletionTokens:    payload.TokenUsage.CompletionTokens,
				ContextWindow:       payload.TokenUsage.ContextWindow,
				Estimated:           payload.TokenUsage.Estimated,
				CacheReadTokens:     payload.TokenUsage.CacheReadTokens,
				CacheCreationTokens: payload.TokenUsage.CacheCreationTokens,
				ReasoningTokens:     payload.TokenUsage.ReasoningTokens,
				Cost:                payload.TokenUsage.Cost,
			}
			s, sCmd := a.status.Update(tokenMsg)
			a.status = s.(core.StatusCmp)
			cmds = append(cmds, sCmd)
			return a, tea.Batch(cmds...)
		}

		// Auto model mode routing notice / failover: a compact status-bar notice.
		if payload.Type == agent.AgentEventTypeSystemMessage && payload.Routing != nil {
			if payload.SessionID == a.selectedSession.ID {
				text := strings.TrimSpace(payload.SystemMessage)
				if payload.Routing.Kind == "routed" {
					cmds = append(cmds, util.ReportInfo(text))
				} else {
					cmds = append(cmds, util.ReportWarn(text))
				}
			}
			return a, tea.Batch(cmds...)
		}

		// Context relevance filter notice: informational status-bar line.
		if payload.Type == agent.AgentEventTypeSystemMessage && payload.ContextFilter != nil {
			if payload.SessionID == a.selectedSession.ID {
				cmds = append(cmds, util.ReportInfo(strings.TrimSpace(payload.SystemMessage)))
			}
			return a, tea.Batch(cmds...)
		}

		if payload.Type == agent.AgentEventTypeTodosUpdated && len(payload.Todos) > 0 {
			// Forward plan updates to all pages so the sidebar can re-render.
			todosMsg := chat.TodosUpdatedMsg{SessionID: payload.SessionID, Todos: payload.Todos}
			for id, p := range a.pages {
				updated, cmd := p.Update(todosMsg)
				a.pages[id] = updated
				cmds = append(cmds, cmd)
			}
			return a, tea.Batch(cmds...)
		}

		// Track agent running state for the selected session and update window title.
		if payload.SessionID == a.selectedSession.ID {
			if payload.Done {
				if a.isAgentRunning {
					a.isAgentRunning = false
					cmds = append(cmds, tea.SetWindowTitle(sessionWindowTitle(a.selectedSession.Title)))
				}
			} else if !a.isAgentRunning {
				a.isAgentRunning = true
				cmds = append(cmds, tea.SetWindowTitle(sessionWindowTitleRunning(a.selectedSession.Title)))
			}
		}

		if payload.Done && payload.Type == agent.AgentEventTypeSummarize {
			a.isCompacting = false
			return a, tea.Batch(append(cmds, util.ReportInfo("Session summarization complete"))...)
		} else if payload.Done && payload.Type == agent.AgentEventTypeResponse && a.selectedSession.ID != "" {
			model := a.app.CoderAgent.Model()
			contextWindow := model.ContextWindow
			tokens := a.selectedSession.CompletionTokens + a.selectedSession.PromptTokens
			if (tokens >= int64(float64(contextWindow)*0.95)) && config.ResolveAutoCompact(config.AgentCoder, config.Get().AutoCompact, config.Get().Agents[config.AgentCoder]) {
				return a, tea.Batch(append(cmds, util.CmdHandler(startCompactSessionMsg{}))...)
			}
		}
		// Continue listening for events
		if len(cmds) > 0 {
			return a, tea.Batch(cmds...)
		}
		return a, nil

	case filetree.SetShowHiddenMsg:
		// Broadcast to all pages so the chat page's file tree reloads live when
		// the hidden-files setting changes from the settings page.
		for id, p := range a.pages {
			updated, pcmd := p.Update(msg)
			a.pages[id] = updated
			cmds = append(cmds, pcmd)
		}
		return a, tea.Batch(cmds...)

	case chat.ChatSidebarConfigChangedMsg:
		// Broadcast to all pages so the chat page rebuilds its layout live when
		// the chat info sidebar setting changes from the settings page.
		for id, p := range a.pages {
			updated, pcmd := p.Update(msg)
			a.pages[id] = updated
			cmds = append(cmds, pcmd)
		}
		return a, tea.Batch(cmds...)

	case dialog.CloseThemeDialogMsg:
		a.showThemeDialog = false
		return a, nil

	case dialog.ClosePersonaDialogMsg:
		a.showPersonaDialog = false
		return a, nil

	case dialog.ThemeChangedMsg:
		a.pages[a.currentPage], cmd = a.pages[a.currentPage].Update(msg)
		a.showThemeDialog = false
		return a, tea.Batch(cmd, util.ReportInfo("Theme changed to: "+msg.ThemeName))

	case dialog.CloseModelDialogMsg:
		a.showModelDialog = false
		return a, nil

	case dialog.CloseModeDialogMsg:
		a.showModeDialog = false
		return a, nil

	case dialog.ModeSelectedMsg:
		a.showModeDialog = false
		// A session that exists keeps the choice for itself; before the first
		// prompt there is no session, so it becomes the user's default.
		if sessionID := a.selectedSession.ID; sessionID != "" {
			if !extensions.SetSessionMode(context.Background(), sessionID, msg.ID) {
				return a, util.ReportWarn("That mode is no longer available")
			}
		} else if err := config.SetModesDefault(msg.ID); err != nil {
			return a, util.ReportError(err)
		}
		return a, util.ReportInfo("Mode: " + msg.Label)

	case dialog.ModelSelectedMsg:
		a.showModelDialog = false

		// The dialog selects the model of the current session only. The coder
		// model persisted in the configuration (the default of every session)
		// is changed from the settings page. Before a session exists the
		// selection is kept as a draft and adopted by the session the first
		// prompt creates.
		sessionID := a.selectedSession.ID
		if sessionID == "" {
			sessionID = agent.DraftSessionID
		}

		if err := config.ErrIfModelSelectionLocked(); err != nil {
			return a, util.ReportError(err)
		}
		if string(msg.Model.ID) == config.AutoModelID {
			agent.SetSessionAutoMode(sessionID, true)
			return a, modelChangeReport(util.ReportInfo, "Model changed to Auto for this session")
		}

		// Without a configured coder model there is no default to fall back to,
		// so the first selection has to be persisted.
		if cfg := config.Get(); cfg == nil || cfg.Agents[config.AgentCoder].Model == "" {
			model, err := a.app.CoderAgent.Update(config.AgentCoder, msg.Model.ID)
			if err != nil {
				return a, modelChangeReport(func(t string) tea.Cmd { return util.ReportError(errors.New(t)) }, err.Error())
			}
			return a, modelChangeReport(util.ReportInfo, fmt.Sprintf("Model changed to %s (id: %s)", model.Name, model.ID))
		}

		if err := config.ValidateAgentModel(config.AgentCoder, msg.Model.ID); err != nil {
			return a, modelChangeReport(func(t string) tea.Cmd { return util.ReportError(errors.New(t)) }, err.Error())
		}
		agent.SetSessionModelOverride(sessionID, models.NormalizeModelID(string(msg.Model.ID)))

		name := msg.Model.Name
		if name == "" {
			name = string(msg.Model.ID)
		}
		return a, modelChangeReport(util.ReportInfo, fmt.Sprintf("Model changed to %s for this session (id: %s)", name, msg.Model.ID))

	case dialog.ShowInitDialogMsg:
		a.showInitDialog = msg.Show
		return a, nil

	case dialog.CloseInitDialogMsg:
		a.showInitDialog = false
		var cmds []tea.Cmd

		// Mark the project as initialized (prevents the dialog from reappearing).
		if err := config.MarkProjectInitialized(); err != nil {
			cmds = append(cmds, util.ReportError(err))
		}

		// Generate .pando.toml when the user opted in.
		if msg.GenerateConfig {
			if err := config.GenerateLocalConfigFile(config.DefaultConfigTemplate); err != nil {
				cmds = append(cmds, util.ReportError(err))
			} else {
				cmds = append(cmds, util.CmdHandler(dialog.ConfigGeneratedMsg{Path: product.ConfigFileName("toml")}))
			}
		}

		if msg.Initialize {
			// Run the initialization command (creates AGENTS.md).
			for _, cmd := range a.commands {
				if cmd.ID == "init" {
					cmds = append(cmds, cmd.Handler(cmd))
					break
				}
			}
		}

		return a, tea.Batch(cmds...)

	case evaluateSessionMsg:
		id, svc := a.selectedSession.ID, a.app.Evaluator
		if svc == nil || !svc.IsEnabled() {
			return a, util.ReportWarn("Evaluator is not enabled")
		}
		if id == "" {
			return a, util.ReportWarn("No session selected")
		}
		return a, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			res, err := svc.EvaluateNow(ctx, id, evaluator.EvaluateOptions{Force: true})
			if err != nil {
				return util.InfoMsg{Type: util.InfoTypeError, Msg: err.Error()}
			}
			return util.InfoMsg{Type: util.InfoTypeInfo, Msg: res.Summary()}
		}

	case feedbackSessionMsg:
		id, svc := a.selectedSession.ID, a.app.Evaluator
		if svc == nil || !svc.IsEnabled() {
			return a, util.ReportWarn("Evaluator is not enabled")
		}
		if id == "" {
			return a, util.ReportWarn("No session selected")
		}
		return a, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			res, err := svc.RecordFeedback(ctx, id, msg.rating, "")
			if err != nil {
				return util.InfoMsg{Type: util.InfoTypeError, Msg: err.Error()}
			}
			return util.InfoMsg{Type: util.InfoTypeInfo, Msg: "Feedback recorded. " + res.Summary()}
		}

	case chat.SessionClearedMsg:
		// New session requested: the one being left is complete.
		a.completeSession(a.selectedSession.ID, "tui_new_session")
		// Display-only hint about skill proposals filed since the user last
		// reviewed them; never part of the model prompt.
		cmds = append(cmds, pendingProposalsHintCmd())

	case chat.SessionSelectedMsg:
		if prev := a.selectedSession.ID; prev != "" && prev != msg.ID {
			a.completeSession(prev, "tui_session_switch")
		}
		a.selectedSession = msg
		// A draft model selection is adopted when its session is created (see
		// ChatPageModel.ensureSession); one left behind must not leak into a
		// later session.
		agent.SetSessionLLMOverrides(agent.DraftSessionID, agent.SessionLLMOverrides{})
		a.sessionDialog.SetSelectedSession(msg.ID)
		a.isAgentRunning = a.app.CoderAgent.IsSessionBusy(msg.ID)
		cmds = append(cmds, tea.SetWindowTitle(a.currentSessionWindowTitle()))
		cmds = append(cmds, a.applyDefaultAutoApprove(msg.ID))

	case dialog.ConfigGeneratedMsg:
		// .pando.toml has been generated — navigate to Settings so the user can
		// configure providers, models, and API keys.
		return a, tea.Batch(
			util.ReportInfo(fmt.Sprintf("Config file generated at %s — configure your settings below.", msg.Path)),
			a.moveToPage(page.SettingsPage),
		)

	case pubsub.Event[session.Session]:
		if msg.Type == pubsub.UpdatedEvent && msg.Payload.ID == a.selectedSession.ID {
			a.selectedSession = msg.Payload
			cmds = append(cmds, tea.SetWindowTitle(a.currentSessionWindowTitle()))
		}
	case dialog.SessionSelectedMsg:
		a.showSessionDialog = false
		if a.currentPage == page.ChatPage {
			return a, util.CmdHandler(chat.SessionSelectedMsg(msg.Session))
		}
		return a, nil

	case dialog.CommandRunExtensionMsg:
		// Only the chat page knows the session the command belongs to, so it
		// runs the command whichever page is showing.
		var cmd tea.Cmd
		a.pages[page.ChatPage], cmd = a.pages[page.ChatPage].Update(msg)
		a.syncChatState()
		return a, cmd

	case dialog.CommandSelectedMsg:
		a.showCommandDialog = false
		// Execute the command handler if available
		if msg.Command.Handler != nil {
			return a, msg.Command.Handler(msg.Command)
		}
		return a, util.ReportInfo("Command selected: " + msg.Command.Title)

	case dialog.OpenSessionDialogMsg:
		if a.currentPage == page.ChatPage && !a.showQuit && !a.showPermissions && !a.showCommandDialog {
			return a, a.openSessionDialog()
		}
		return a, nil

	case dialog.OpenModelDialogMsg:
		if a.currentPage == page.ChatPage && !a.showQuit && !a.showPermissions && !a.showSessionDialog && !a.showCommandDialog {
			return a, a.openModelDialog()
		}
		return a, nil

	case dialog.OpenThemeDialogMsg:
		if !a.showQuit && !a.showPermissions && !a.showSessionDialog && !a.showCommandDialog {
			return a, a.openThemeDialog()
		}
		return a, nil

	case dialog.ToggleHelpMsg:
		a.showHelp = !a.showHelp
		return a, nil

	case dialog.OpenPersonaDialogMsg:
		if !a.showQuit && !a.showPermissions && !a.showSessionDialog && !a.showCommandDialog {
			return a, a.openPersonaDialog()
		}
		return a, nil

	case dialog.PersonaSelectedMsg:
		if err := agent.SetAndPersistActivePersona(msg.Name); err != nil {
			return a, util.ReportWarn("Persona error: " + err.Error())
		}
		a.showPersonaDialog = false
		return a, util.ReportInfo("Persona: " + msg.Name)

	case dialog.PersonaClearedMsg:
		_ = agent.SetAndPersistActivePersona("")
		a.showPersonaDialog = false
		return a, util.ReportInfo("Persona cleared (auto-select)")

	case dialog.OpenProjectsDialogMsg:
		if !a.showQuit && !a.showPermissions {
			return a, a.openProjectsDialog()
		}
		return a, nil

	case dialog.CloseProjectsDialogMsg:
		a.showProjectsDialog = false

	case dialog.ProjectActivatedMsg:
		a.showProjectsDialog = false
		return a, a.activateProject(msg.ProjectID, msg.Path)

	case dialog.ProjectAddConfirmMsg:
		a.showProjectsDialog = false
		return a, a.registerProject(msg.Path, msg.Name)

	case dialog.ProjectRemoveMsg:
		return a, a.unregisterProject(msg.ProjectID)

	case dialog.ProjectStopMsg:
		return a, a.stopProject(msg.ProjectID, msg.Path)

	case refreshProjectsDialogMsg:
		var cmds []tea.Cmd
		if msg.info != "" {
			cmds = append(cmds, util.ReportInfo(msg.info))
		}
		if a.showProjectsDialog && a.app.ProjectManager != nil {
			if projects, err := a.listProjectsEnriched(); err == nil {
				a.projectsDialog.SetProjects(projects, a.app.ProjectManager.ActiveID())
			}
		}
		return a, tea.Batch(cmds...)

	case dialog.ProjectRenameMsg:
		return a, a.renameProject(msg.ProjectID, msg.NewName)

	case showProjectInitConfirmMsg:
		a.projectInitDialog.SetProject(msg.ProjectID, msg.Path)
		a.showProjectInitDialog = true
		return a, a.projectInitDialog.Init()

	case dialog.ProjectInitYesMsg:
		a.showProjectInitDialog = false
		return a, a.completeProjectInit(msg.ProjectID, msg.Path)

	case dialog.ProjectInitNoMsg:
		a.showProjectInitDialog = false

	// CronJobs dialog messages
	case dialog.OpenCronJobsDialogMsg:
		if !a.showQuit && !a.showPermissions {
			return a, a.openCronJobsDialog()
		}
		return a, nil

	case dialog.CloseCronJobsDialogMsg:
		a.showCronJobsDialog = false

	case dialog.CronJobRunNowMsg:
		a.showCronJobsDialog = false
		return a, a.runCronJobNow(msg.Name)

	case dialog.CronJobViewTasksMsg:
		a.showCronJobsDialog = false
		return a, a.viewCronJobTasks(msg.Name)

	case pubsub.Event[cronjob.CronJobFiredPayload]:
		notification := fmt.Sprintf("CronJob fired: %s (task %s)", msg.Payload.JobName, msg.Payload.TaskID)
		cmds = append(cmds, a.alert.NewAlertCmd(bubbleup.InfoKey, notification))
		outAlert, outCmd := a.alert.Update(msg)
		a.alert = outAlert.(bubbleup.AlertModel)
		cmds = append(cmds, outCmd)
		return a, tea.Batch(cmds...)

	case core.ProjectActiveMsg:
		s, sCmd := a.status.Update(msg)
		a.status = s.(core.StatusCmp)
		cmds = append(cmds, sCmd)
		if msg.Name != "" {
			cmds = append(cmds, util.ReportInfo("Project activated: "+msg.Name))
		}
		return a, tea.Batch(cmds...)

	case dialog.OpenFilepickerMsg:
		if !a.showQuit && !a.showPermissions && !a.showSessionDialog && !a.showCommandDialog {
			a.filepickerMode = "attach"
			return a, a.openFilepicker()
		}
		return a, nil

	case dialog.AttachmentAddedMsg:
		// Intercept when filepicker is in edit mode: open file inline instead of attaching
		if a.filepickerMode == "edit" {
			a.filepickerMode = ""
			a.showFilepicker = false
			a.filepicker.ToggleFilepicker(false)
			return a, util.CmdHandler(editor.OpenEditableFileMsg{Path: msg.Attachment.FileName})
		}
		// Fall through to normal attachment handling below

	case dialog.ShowMultiArgumentsDialogMsg:
		// Show multi-arguments dialog
		a.multiArgumentsDialog = dialog.NewMultiArgumentsDialogCmp(msg.CommandID, msg.Content, msg.ArgNames)
		a.showMultiArgumentsDialog = true
		return a, a.multiArgumentsDialog.Init()

	case dialog.CloseMultiArgumentsDialogMsg:
		// Close multi-arguments dialog
		a.showMultiArgumentsDialog = false

		// If submitted, replace all named arguments and run the command
		if msg.Submit {
			content := msg.Content

			// Replace each named argument with its value
			for name, value := range msg.Args {
				placeholder := "$" + name
				content = strings.ReplaceAll(content, placeholder, value)
			}

			// Execute the command with arguments
			return a, util.CmdHandler(dialog.CommandRunCustomMsg{
				Content: content,
				Args:    msg.Args,
			})
		}
		return a, nil

	case tea.KeyMsg:
		// If a bubbleup alert is active, let it handle Esc to dismiss
		if msg.String() == "esc" && a.alert.HasActiveAlert() {
			outAlert, outCmd := a.alert.Update(msg)
			a.alert = outAlert.(bubbleup.AlertModel)
			return a, outCmd
		}

		// If multi-arguments dialog is open, let it handle the key press first
		if a.showMultiArgumentsDialog {
			args, cmd := a.multiArgumentsDialog.Update(msg)
			a.multiArgumentsDialog = args.(dialog.MultiArgumentsDialogCmp)
			return a, cmd
		}

		// Ctrl+Alt+Y: show/hide terminal panel.
		if key.Matches(msg, a.keys.Global.ToggleTerminal) {
			return a, a.toggleTerminalPanel()
		}

		// Ctrl+Y: open a new terminal tab (panel becomes visible and focused).
		if key.Matches(msg, a.keys.Global.NewTerminal) {
			return a, a.openNewTerminalTab()
		}

		// Ctrl+Shift+Y: cycle to next terminal tab.
		if key.Matches(msg, a.keys.Global.NextTerminal) {
			return a, a.nextTerminalTab()
		}

		// When terminal is focused, route all key input to the terminal panel.
		if a.terminalFocused && a.terminalPanel.IsVisible() {
			newPanel, panelCmd := a.terminalPanel.Update(msg)
			a.terminalPanel = newPanel
			// Auto-close panel if all terminals closed.
			if !a.terminalPanel.HasTerminals() {
				a.terminalFocused = false
				a.terminalPanel.Blur()
			}
			return a, panelCmd
		}

		switch {

		case key.Matches(msg, a.keys.Global.ToggleAutoApprove):
			if a.currentPage == page.ChatPage &&
				!a.showQuit && !a.showPermissions && !a.showSessionDialog && !a.showCommandDialog &&
				!(a.tabBar != nil && a.tabBar.IsActiveEditable()) {
				return a, a.toggleAutoApprove()
			}
		case key.Matches(msg, a.keys.Global.Quit) && !(a.tabBar != nil && a.tabBar.IsActiveEditable()):
			if a.currentPage == page.ChatPage {
				if goalPage, ok := a.pages[a.currentPage].(interface{ HasRunningGoal() bool }); ok && goalPage.HasRunningGoal() {
					a.pages[a.currentPage], cmd = a.pages[a.currentPage].Update(msg)
					a.syncChatState()
					return a, cmd
				}
			}
			if a.showQuit {
				// Second Ctrl+C confirms the quit dialog without waiting for interaction.
				return a, tea.Quit
			}
			a.showQuit = true
			if a.showHelp {
				a.showHelp = false
			}
			if a.showSessionDialog {
				a.showSessionDialog = false
			}
			if a.showCommandDialog {
				a.showCommandDialog = false
			}
			if a.showFilepicker {
				a.showFilepicker = false
				a.filepicker.ToggleFilepicker(a.showFilepicker)
			}
			if a.showModelDialog {
				a.showModelDialog = false
			}
			if a.showMultiArgumentsDialog {
				a.showMultiArgumentsDialog = false
			}
			if a.showInfoDialog {
				a.showInfoDialog = false
			}
			return a, nil
		case key.Matches(msg, a.keys.Editor.EditExternal):
			if a.currentPage == page.ChatPage && !a.showQuit && !a.showPermissions {
				if a.tabBar != nil && a.tabBar.ActivePath() != "" {
					// Open current file in inline editable editor
					return a, util.CmdHandler(editor.OpenEditableFileMsg{Path: a.tabBar.ActivePath()})
				}
				// No file open: open filepicker in edit mode
				a.filepickerMode = "edit"
				a.showFilepicker = true
				a.filepicker.ToggleFilepicker(a.showFilepicker)
				return a, nil
			}
		case key.Matches(msg, a.keys.Chat.SwitchSession) && a.currentPage == page.ChatPage && !(a.tabBar != nil && a.tabBar.IsActiveEditable()):
			if !a.showQuit && !a.showPermissions && !a.showCommandDialog {
				return a, a.openSessionDialog()
			}
			return a, nil
		case key.Matches(msg, a.keys.Chat.Commands):
			if a.currentPage == page.ChatPage && !a.showQuit && !a.showPermissions && !a.showSessionDialog && !a.showThemeDialog && !a.showFilepicker {
				return a, a.openCommandDialog()
			}
			return a, nil
		case key.Matches(msg, a.keys.Chat.Models):
			if a.showModelDialog {
				a.showModelDialog = false
				return a, nil
			}
			if a.currentPage == page.ChatPage && !a.showQuit && !a.showPermissions && !a.showSessionDialog && !a.showCommandDialog {
				return a, a.openModelDialog()
			}
			return a, nil
		case key.Matches(msg, a.keys.Global.SwitchTheme):
			if !a.showQuit && !a.showPermissions && !a.showSessionDialog && !a.showCommandDialog {
				return a, a.openThemeDialog()
			}
			return a, nil
		case key.Matches(msg, a.keys.Global.Settings):
			if !a.showQuit && !a.showPermissions && !a.showSessionDialog && !a.showCommandDialog {
				return a, a.moveToPage(page.SettingsPage)
			}
			return a, nil
		case key.Matches(msg, a.keys.Global.Orchestrator):
			if !a.showQuit && !a.showPermissions && !a.showSessionDialog && !a.showCommandDialog {
				return a, a.moveToPage(page.OrchestratorPage)
			}
			return a, nil
		case key.Matches(msg, returnKey) || key.Matches(msg):
			if msg.String() == quitKey {
				if a.currentPage == page.LogsPage {
					return a, a.moveToPage(page.ChatPage)
				}
			} else if !a.filepicker.IsCWDFocused() {
				if a.showQuit {
					a.showQuit = !a.showQuit
					return a, nil
				}
				if a.showHelp {
					a.showHelp = !a.showHelp
					return a, nil
				}
				if a.showInitDialog {
					a.showInitDialog = false
					// Mark the project as initialized without running the command
					if err := config.MarkProjectInitialized(); err != nil {
						return a, util.ReportError(err)
					}
					return a, nil
				}
				if a.showFilepicker {
					a.showFilepicker = false
					a.filepicker.ToggleFilepicker(a.showFilepicker)
					return a, nil
				}
				if a.currentPage == page.LogsPage {
					return a, a.moveToPage(page.ChatPage)
				}
				if a.currentPage == page.SettingsPage {
					// If the settings page has an active modal (e.g. skills catalog dialog),
					// forward Esc to it so the dialog can close instead of navigating away.
					if mp, ok := a.pages[a.currentPage].(page.ModalPage); ok && mp.HasActiveModal() {
						a.pages[a.currentPage], cmd = a.pages[a.currentPage].Update(msg)
						return a, cmd
					}
					return a, a.moveToPage(page.ChatPage)
				}
				if a.currentPage == page.OrchestratorPage {
					return a, a.moveToPage(page.ChatPage)
				}
				if a.currentPage == page.SnapshotsPage {
					return a, a.moveToPage(page.ChatPage)
				}
				if a.currentPage == page.EvaluatorPage {
					return a, a.moveToPage(page.ChatPage)
				}
				if a.currentPage == page.DesignPage {
					return a, a.moveToPage(page.ChatPage)
				}
				if a.currentPage == page.InstancesPage {
					return a, a.moveToPage(page.ChatPage)
				}
			}
		case key.Matches(msg, a.keys.Global.Logs):
			return a, a.moveToPage(page.LogsPage)
		case key.Matches(msg, a.keys.Global.Snapshots):
			return a, a.moveToPage(page.SnapshotsPage)
		case key.Matches(msg, a.keys.Global.Evaluator):
			if !a.showQuit && !a.showPermissions && !a.showSessionDialog && !a.showCommandDialog {
				return a, a.moveToPage(page.EvaluatorPage)
			}
			return a, nil
		case key.Matches(msg, a.keys.Global.Design):
			if !a.showQuit && !a.showPermissions && !a.showSessionDialog && !a.showCommandDialog {
				return a, a.moveToPage(page.DesignPage)
			}
			return a, nil
		case key.Matches(msg, a.keys.Global.Projects):
			if !a.showQuit && !a.showPermissions && !a.showSessionDialog && !a.showCommandDialog {
				return a, a.openProjectsDialog()
			}
			return a, nil
		case key.Matches(msg, a.keys.Global.CronJobs):
			if !a.showQuit && !a.showPermissions && !a.showSessionDialog && !a.showCommandDialog {
				return a, a.openCronJobsDialog()
			}
			return a, nil
		case key.Matches(msg, a.keys.Global.InstancesBrowser):
			if !a.showQuit && !a.showPermissions && !a.showSessionDialog && !a.showCommandDialog {
				return a, a.moveToPage(page.InstancesPage)
			}
			return a, nil
		case key.Matches(msg, a.keys.Global.Help):
			if a.showQuit {
				return a, nil
			}
			a.showHelp = !a.showHelp
			return a, nil
		case key.Matches(msg, helpEsc):
			if a.app.CoderAgent.IsBusy() {
				if a.showQuit {
					return a, nil
				}
				a.showHelp = !a.showHelp
				return a, nil
			}
		case key.Matches(msg, a.keys.Global.Filepicker):
			if a.showFilepicker {
				a.showFilepicker = false
				a.filepicker.ToggleFilepicker(a.showFilepicker)
				return a, nil
			}
			return a, a.openFilepicker()
		}
	default:
		f, filepickerCmd := a.filepicker.Update(msg)
		a.filepicker = f.(dialog.FilepickerCmp)
		cmds = append(cmds, filepickerCmd)

		// Forward all non-key messages to the terminal panel (e.g. tick msgs).
		if a.terminalPanel.IsVisible() {
			logging.Debug("tui.Update default: forwarding to terminal panel",
				"msg_type", fmt.Sprintf("%T", msg),
				"terminalFocused", a.terminalFocused,
				"has_terminals", a.terminalPanel.HasTerminals())
			newPanel, panelCmd := a.terminalPanel.Update(msg)
			a.terminalPanel = newPanel
			cmds = append(cmds, panelCmd)
			if !a.terminalPanel.HasTerminals() {
				a.terminalFocused = false
				a.terminalPanel.Blur()
			}
		}

	}

	if a.showFilepicker {
		f, filepickerCmd := a.filepicker.Update(msg)
		a.filepicker = f.(dialog.FilepickerCmp)
		cmds = append(cmds, filepickerCmd)
		// Only block key messages send all other messages down
		if _, ok := msg.(tea.KeyMsg); ok {
			return a, tea.Batch(cmds...)
		}
	}

	if a.showQuit {
		q, quitCmd := a.quit.Update(msg)
		a.quit = q.(dialog.QuitDialog)
		cmds = append(cmds, quitCmd)
		// Only block key messages send all other messages down
		if _, ok := msg.(tea.KeyMsg); ok {
			return a, tea.Batch(cmds...)
		}
	}
	if a.showPermissions {
		d, permissionsCmd := a.permissions.Update(msg)
		a.permissions = d.(dialog.PermissionDialogCmp)
		cmds = append(cmds, permissionsCmd)
		// Only block key messages send all other messages down
		if _, ok := msg.(tea.KeyMsg); ok {
			return a, tea.Batch(cmds...)
		}
	}
	if a.showAskQuestion {
		d, askCmd := a.askQuestion.Update(msg)
		a.askQuestion = d.(dialog.AskQuestionDialogCmp)
		cmds = append(cmds, askCmd)
		// Only block key messages send all other messages down
		if _, ok := msg.(tea.KeyMsg); ok {
			return a, tea.Batch(cmds...)
		}
	}

	if a.showSessionDialog {
		d, sessionCmd := a.sessionDialog.Update(msg)
		a.sessionDialog = d.(dialog.SessionDialog)
		cmds = append(cmds, sessionCmd)
		// Only block key messages send all other messages down
		if _, ok := msg.(tea.KeyMsg); ok {
			return a, tea.Batch(cmds...)
		}
	}

	if a.showCommandDialog {
		d, commandCmd := a.commandDialog.Update(msg)
		a.commandDialog = d.(dialog.CommandDialog)
		cmds = append(cmds, commandCmd)
		// Only block key messages send all other messages down
		if _, ok := msg.(tea.KeyMsg); ok {
			return a, tea.Batch(cmds...)
		}
	}

	if a.showModelDialog {
		d, modelCmd := a.modelDialog.Update(msg)
		a.modelDialog = d.(dialog.ModelDialog)
		cmds = append(cmds, modelCmd)
		// Only block key messages send all other messages down
		if _, ok := msg.(tea.KeyMsg); ok {
			return a, tea.Batch(cmds...)
		}
	}

	if a.showInitDialog {
		d, initCmd := a.initDialog.Update(msg)
		a.initDialog = d.(dialog.InitDialogCmp)
		cmds = append(cmds, initCmd)
		// Only block key messages send all other messages down
		if _, ok := msg.(tea.KeyMsg); ok {
			return a, tea.Batch(cmds...)
		}
	}

	if a.showThemeDialog {
		d, themeCmd := a.themeDialog.Update(msg)
		a.themeDialog = d.(dialog.ThemeDialog)
		cmds = append(cmds, themeCmd)
		// Only block key messages send all other messages down
		if _, ok := msg.(tea.KeyMsg); ok {
			return a, tea.Batch(cmds...)
		}
	}

	if a.showModeDialog {
		d, modeCmd := a.modeDialog.Update(msg)
		a.modeDialog = d.(dialog.ModeDialog)
		cmds = append(cmds, modeCmd)
		if _, ok := msg.(tea.KeyMsg); ok {
			return a, tea.Batch(cmds...)
		}
	}

	if a.showPersonaDialog {
		d, personaCmd := a.personaDialog.Update(msg)
		a.personaDialog = d.(dialog.PersonaDialog)
		cmds = append(cmds, personaCmd)
		// Only block key messages send all other messages down
		if _, ok := msg.(tea.KeyMsg); ok {
			return a, tea.Batch(cmds...)
		}
	}

	if a.showProjectsDialog {
		d, projCmd := a.projectsDialog.Update(msg)
		a.projectsDialog = d.(dialog.ProjectsDialog)
		cmds = append(cmds, projCmd)
		if _, ok := msg.(tea.KeyMsg); ok {
			return a, tea.Batch(cmds...)
		}
	}

	if a.showCronJobsDialog {
		d, cronCmd := a.cronJobsDialog.Update(msg)
		a.cronJobsDialog = d.(dialog.CronJobsDialog)
		cmds = append(cmds, cronCmd)
		if _, ok := msg.(tea.KeyMsg); ok {
			return a, tea.Batch(cmds...)
		}
	}

	if a.showProjectInitDialog {
		d, initCmd := a.projectInitDialog.Update(msg)
		a.projectInitDialog = d.(dialog.ProjectInitConfirmDialog)
		cmds = append(cmds, initCmd)
		if _, ok := msg.(tea.KeyMsg); ok {
			return a, tea.Batch(cmds...)
		}
	}

	if a.showInfoDialog {
		d, infoCmd := a.infoDialog.Update(msg)
		a.infoDialog = d.(dialog.InfoDialogCmp)
		cmds = append(cmds, infoCmd)
		// Only block key messages send all other messages down
		if _, ok := msg.(tea.KeyMsg); ok {
			return a, tea.Batch(cmds...)
		}
	}

	if a.showHelp {
		h, helpCmd := a.help.Update(msg)
		a.help = h.(dialog.HelpCmp)
		cmds = append(cmds, helpCmd)
		if _, ok := msg.(tea.KeyMsg); ok {
			return a, tea.Batch(cmds...)
		}
	}

	s, _ := a.status.Update(msg)
	a.status = s.(core.StatusCmp)
	a.pages[a.currentPage], cmd = a.pages[a.currentPage].Update(msg)
	a.syncChatState()
	cmds = append(cmds, cmd)

	// Update bubbleup alert model (handles ticks, dismiss, etc.)
	outAlert, alertCmd := a.alert.Update(msg)
	a.alert = outAlert.(bubbleup.AlertModel)
	cmds = append(cmds, alertCmd)

	return a, tea.Batch(cmds...)
}

// RegisterCommand adds a command to the command dialog
func (a *appModel) RegisterCommand(cmd dialog.Command) {
	a.commands = append(a.commands, cmd)
}

func (a *appModel) openCommandDialog() tea.Cmd {
	if len(a.commands) == 0 {
		return util.ReportWarn("No commands available")
	}

	a.commandDialog.SetCommands(a.commands)
	a.showCommandDialog = true
	return a.commandDialog.Init()
}

func (a *appModel) openSessionDialog() tea.Cmd {
	sessions, err := a.app.Sessions.List(context.Background())
	if err != nil {
		return util.ReportError(err)
	}
	if len(sessions) == 0 {
		return util.ReportWarn("No sessions available")
	}

	slices.SortStableFunc(sessions, func(a, b session.Session) int {
		if a.UpdatedAt == b.UpdatedAt {
			switch {
			case a.CreatedAt > b.CreatedAt:
				return -1
			case a.CreatedAt < b.CreatedAt:
				return 1
			default:
				return 0
			}
		}
		if a.UpdatedAt > b.UpdatedAt {
			return -1
		}
		return 1
	})

	a.sessionDialog.SetSessions(sessions)
	a.showSessionDialog = true
	return nil
}

func (a *appModel) openModelDialog() tea.Cmd {
	// CORE-19: with the coder model hidden by the UI policy there is nothing
	// to switch, and modes (when offered) replace the model choice.
	if modes, _ := extensions.Modes(context.Background()); len(modes) > 0 {
		sessionID := a.selectedSession.ID
		a.modeDialog.SetModes(modes, extensions.SessionMode(context.Background(), sessionID))
		a.showModeDialog = true
		return nil
	}
	if extensions.ModelHidden(context.Background()) {
		return nil
	}
	a.showModelDialog = true
	return a.modelDialog.Init()
}

func (a *appModel) openThemeDialog() tea.Cmd {
	a.showThemeDialog = true
	return a.themeDialog.Init()
}

func (a *appModel) openPersonaDialog() tea.Cmd {
	personas := agent.ListAvailablePersonas()
	active := agent.GetActivePersona()
	a.personaDialog.SetPersonas(personas, active)
	applied := ""
	if active == "" {
		applied, _ = agent.AppliedAutoPersona(a.selectedSession.ID)
	}
	a.personaDialog.SetAutoApplied(applied)
	a.showPersonaDialog = true
	return a.personaDialog.Init()
}

func (a *appModel) openProjectsDialog() tea.Cmd {
	if a.app.ProjectManager == nil {
		return util.ReportWarn("Project manager not available")
	}
	projects, err := a.listProjectsEnriched()
	if err != nil {
		return util.ReportError(err)
	}
	a.projectsDialog.SetProjects(projects, a.app.ProjectManager.ActiveID())
	a.showProjectsDialog = true
	return a.projectsDialog.Init()
}

// listProjectsEnriched lists registered projects and reconciles each one's
// persisted status with its live runtime state: it flags instances launched by
// another application as External and corrects a stale "running" status when no
// live instance is actually serving the path.
func (a *appModel) listProjectsEnriched() ([]project.Project, error) {
	projects, err := a.app.ProjectManager.List(context.Background())
	if err != nil {
		return nil, err
	}
	for i := range projects {
		running, external, _ := a.app.ProjectManager.Runtime(projects[i].ID, projects[i].Path)
		projects[i].External = external
		switch {
		case running:
			projects[i].Status = project.StatusRunning
		case projects[i].Status == project.StatusRunning:
			projects[i].Status = project.StatusStopped
		}
		// Surface warm-delegation state (in-flight loops, auto-started) per row.
		inflight, spawned, _ := a.app.ProjectManager.DelegationInfo(projects[i].ID)
		projects[i].Delegations = inflight
		projects[i].DelegationSpawned = spawned
	}
	return projects, nil
}

// refreshProjectsDialogMsg re-populates the open projects dialog after a
// lifecycle action and optionally reports an info message.
type refreshProjectsDialogMsg struct {
	info string
}

func (a *appModel) openCronJobsDialog() tea.Cmd {
	if a.app.CronService == nil {
		return util.ReportWarn("CronJob service not enabled")
	}
	jobs := a.app.CronService.ListJobs()
	a.cronJobsDialog.SetJobs(jobs)
	a.showCronJobsDialog = true
	return a.cronJobsDialog.Init()
}

func (a *appModel) runCronJobNow(name string) tea.Cmd {
	return func() tea.Msg {
		if a.app.CronService == nil {
			return util.InfoMsg{Type: util.InfoTypeWarn, Msg: "CronJob service not enabled"}
		}
		task, err := a.app.CronService.RunNow(context.Background(), name)
		if err != nil {
			return util.InfoMsg{Type: util.InfoTypeError, Msg: "Failed to run cronjob: " + err.Error()}
		}
		return util.InfoMsg{Type: util.InfoTypeInfo, Msg: fmt.Sprintf("CronJob %q started (task %s)", name, task.ID)}
	}
}

func (a *appModel) viewCronJobTasks(name string) tea.Cmd {
	return func() tea.Msg {
		return page.OrchestratorFilterMsg{Tag: "cronjob:" + name}
	}
}

// toggleAutoApprove flips the "auto mode" for the selected session, updating the
// permission service and the status-bar indicator. Sessions are created lazily on
// the first message, so when none exists yet the choice is remembered in
// autoApproveOverride and applied by applyDefaultAutoApprove once the session is
// created — the status chip and feedback still update immediately.
func (a *appModel) toggleAutoApprove() tea.Cmd {
	sessionID := a.selectedSession.ID
	var enabled bool
	if sessionID != "" {
		enabled = !a.app.Permissions.IsAutoApproveSession(sessionID)
		if enabled {
			a.app.Permissions.AutoApproveSession(sessionID)
		} else {
			a.app.Permissions.RemoveAutoApproveSession(sessionID)
		}
	} else {
		enabled = !a.autoApproveDesired()
	}
	// Remember the intent so it carries into freshly created sessions this run.
	a.autoApproveOverride = &enabled

	status := "off"
	if enabled {
		status = "on"
	}
	return tea.Batch(
		util.CmdHandler(core.AutoApproveMsg{SessionID: sessionID, Enabled: enabled}),
		util.ReportInfo("Auto-approve: "+status),
	)
}

// autoApproveDesired reports the auto-approve state that should apply, preferring
// a user override (set via toggleAutoApprove) over the config default.
func (a *appModel) autoApproveDesired() bool {
	if a.autoApproveOverride != nil {
		return *a.autoApproveOverride
	}
	if cfg := config.Get(); cfg != nil {
		return cfg.Permissions.AutoApproveTools
	}
	return false
}

// applyDefaultAutoApprove seeds a session's auto-approve state from the user
// override (if any) or the Permissions.AutoApproveTools config default, and syncs
// the status-bar indicator.
func (a *appModel) applyDefaultAutoApprove(sessionID string) tea.Cmd {
	if sessionID == "" {
		return nil
	}
	enabled := a.autoApproveDesired()
	if enabled {
		a.app.Permissions.AutoApproveSession(sessionID)
	} else {
		a.app.Permissions.RemoveAutoApproveSession(sessionID)
	}
	return util.CmdHandler(core.AutoApproveMsg{SessionID: sessionID, Enabled: enabled})
}

// showProjectInitConfirmMsg is an internal message to trigger the project init confirmation dialog.
type showProjectInitConfirmMsg struct {
	ProjectID string
	Path      string
}

func (a *appModel) activateProject(projectID, path string) tea.Cmd {
	return func() tea.Msg {
		err := a.app.ProjectManager.Activate(context.Background(), projectID)
		if errors.Is(err, project.ErrProjectNeedsInit) {
			return showProjectInitConfirmMsg{ProjectID: projectID, Path: path}
		}
		if err != nil {
			return util.InfoMsg{Type: util.InfoTypeError, Msg: "Failed to activate project: " + err.Error()}
		}
		return core.ProjectActiveMsg{Name: filepath.Base(path)}
	}
}

func (a *appModel) registerProject(path, name string) tea.Cmd {
	return func() tea.Msg {
		if path == "" {
			return util.InfoMsg{Type: util.InfoTypeWarn, Msg: "Path cannot be empty"}
		}
		_, err := a.app.ProjectManager.Register(context.Background(), name, path)
		if err != nil {
			return util.InfoMsg{Type: util.InfoTypeError, Msg: "Failed to register project: " + err.Error()}
		}
		return util.InfoMsg{Type: util.InfoTypeInfo, Msg: "Project registered: " + path}
	}
}

func (a *appModel) unregisterProject(projectID string) tea.Cmd {
	return func() tea.Msg {
		err := a.app.ProjectManager.Unregister(context.Background(), projectID)
		if err != nil {
			return util.InfoMsg{Type: util.InfoTypeError, Msg: "Failed to remove project: " + err.Error()}
		}
		return util.InfoMsg{Type: util.InfoTypeInfo, Msg: "Project removed"}
	}
}

func (a *appModel) stopProject(projectID, path string) tea.Cmd {
	return func() tea.Msg {
		cancelled, err := a.app.ProjectManager.StopReport(context.Background(), projectID)
		if errors.Is(err, project.ErrExternalInstance) {
			return util.InfoMsg{
				Type: util.InfoTypeWarn,
				Msg:  "This instance was launched externally (e.g. from an editor in ACP mode) and cannot be stopped here. Close it from the application that started it.",
			}
		}
		if err != nil {
			return util.InfoMsg{Type: util.InfoTypeError, Msg: "Failed to stop project: " + err.Error()}
		}
		info := "Project " + filepath.Base(path) + " stopped"
		if cancelled > 0 {
			label := "delegated loop"
			if cancelled != 1 {
				label = "delegated loops"
			}
			info += fmt.Sprintf(" (cancelled %d %s)", cancelled, label)
		}
		return refreshProjectsDialogMsg{info: info}
	}
}

func (a *appModel) renameProject(projectID, newName string) tea.Cmd {
	return func() tea.Msg {
		err := a.app.ProjectManager.Rename(context.Background(), projectID, newName)
		if err != nil {
			return util.InfoMsg{Type: util.InfoTypeError, Msg: "Failed to rename project: " + err.Error()}
		}
		return util.InfoMsg{Type: util.InfoTypeInfo, Msg: "Project renamed to: " + newName}
	}
}

func (a *appModel) completeProjectInit(projectID, path string) tea.Cmd {
	return func() tea.Msg {
		err := a.app.ProjectManager.CompleteInit(context.Background(), projectID)
		if err != nil {
			return util.InfoMsg{Type: util.InfoTypeError, Msg: "Init failed: " + err.Error()}
		}
		return core.ProjectActiveMsg{Name: filepath.Base(path)}
	}
}

func (a *appModel) openFilepicker() tea.Cmd {
	a.showFilepicker = true
	a.filepicker.ToggleFilepicker(a.showFilepicker)
	return nil
}

func (a *appModel) setTerminalFocus(focused bool) tea.Cmd {
	return func() tea.Msg {
		return terminalFocusChangedMsg{focused: focused}
	}
}

// triggerResize emits a synthetic WindowSizeMsg so all components re-layout
// after the terminal panel is shown or hidden.
func (a *appModel) triggerResize() tea.Cmd {
	w := a.width
	h := a.height + 1 // +1 because the handler subtracts 1 for the status bar
	return func() tea.Msg {
		return tea.WindowSizeMsg{Width: w, Height: h}
	}
}

// toggleTerminalPanel implements Ctrl+Alt+Y behaviour:
//   - No terminals: open terminal, show panel, give focus
//   - Panel visible + focused: blur (return focus to chat)
//   - Panel visible + not focused: focus terminal
//   - Panel hidden: show panel, don't auto-focus
func (a *appModel) toggleTerminalPanel() tea.Cmd {
	logging.Info("tui: toggle-terminal invoked",
		"panel_visible", a.terminalPanel.IsVisible(),
		"has_terminals", a.terminalPanel.HasTerminals(),
		"focused", a.terminalFocused,
	)

	// Open a new terminal if none exist yet.
	if !a.terminalPanel.HasTerminals() {
		logging.Info("tui: opening first terminal",
			"panel_width", a.width, "panel_height", a.height)
		initCmd := a.terminalPanel.OpenNewTerminal()
		if initCmd == nil {
			logging.Error("tui: OpenNewTerminal returned nil initCmd — terminal creation failed")
			return nil
		}
		return tea.Batch(initCmd, a.setTerminalFocus(true), a.triggerResize())
	}

	// Show panel if hidden.
	if !a.terminalPanel.IsVisible() {
		a.terminalPanel.Show()
		return a.triggerResize()
	}

	// Panel visible: toggle focus.
	if a.terminalFocused {
		return tea.Batch(a.setTerminalFocus(false), a.triggerResize())
	}
	// Panel visible but not focused: hide panel.
	a.terminalPanel.Toggle()
	return tea.Batch(a.setTerminalFocus(false), a.triggerResize())
}

// openNewTerminalTab opens a new terminal tab, makes the panel visible and focuses it.
func (a *appModel) openNewTerminalTab() tea.Cmd {
	logging.Info("tui: open-new-terminal-tab invoked",
		"panel_visible", a.terminalPanel.IsVisible(),
		"tab_count", a.terminalPanel.HasTerminals(),
	)
	initCmd := a.terminalPanel.OpenNewTerminal()
	return tea.Batch(initCmd, a.setTerminalFocus(true), a.triggerResize())
}

// nextTerminalTab cycles to the next terminal tab, showing the panel and focusing it.
func (a *appModel) nextTerminalTab() tea.Cmd {
	if !a.terminalPanel.HasTerminals() {
		return nil
	}
	a.terminalPanel.NextTab()
	if !a.terminalPanel.IsVisible() {
		a.terminalPanel.Show()
	}
	return tea.Batch(a.setTerminalFocus(true), a.triggerResize())
}

func (a *appModel) findCommand(id string) (dialog.Command, bool) {
	for _, cmd := range a.commands {
		if cmd.ID == id {
			return cmd, true
		}
	}
	return dialog.Command{}, false
}

// pageHiddenByPolicy reports whether the UI policy's hidden routes cover a
// page (CORE-14). Page ids are the route names the other surfaces use
// ("orchestrator", "logs"), so one policy hides the same page everywhere. The
// chat page is never hidden: it is where every other navigation returns to,
// and a terminal with no page left to show is not a policy anyone meant.
func pageHiddenByPolicy(a *app.App, pageID page.PageID) bool {
	if pageID == page.ChatPage || a == nil || a.UIPolicy == nil {
		return false
	}
	return a.UIPolicy(context.Background()).IsRouteHidden(string(pageID))
}

func (a *appModel) moveToPage(pageID page.PageID) tea.Cmd {
	if a.app.CoderAgent.IsBusy() {
		// For now we don't move to any page if the agent is busy
		return util.ReportWarn("Agent is busy, please wait...")
	}
	// A goal keeps the agent looping across multiple runs; between iterations
	// IsBusy() is briefly false, so guard navigation on the goal too. Leaving
	// the chat page mid-goal abandons the only view that tracks it.
	if goalPage, ok := a.pages[page.ChatPage].(interface{ HasRunningGoal() bool }); ok && goalPage.HasRunningGoal() {
		return util.ReportWarn("A goal is running. Press Ctrl+C to cancel it first.")
	}

	if pageHiddenByPolicy(a.app, pageID) {
		return util.ReportWarn("This page is not available on this installation.")
	}

	var cmds []tea.Cmd
	if _, ok := a.loadedPages[pageID]; !ok {
		cmd := a.pages[pageID].Init()
		cmds = append(cmds, cmd)
		a.loadedPages[pageID] = true
	} else if refreshable, ok := a.pages[pageID].(page.Refreshable); ok {
		cmds = append(cmds, refreshable.Refresh())
	}
	// Clear any active modals on the page being navigated away from.
	if a.currentPage != pageID {
		if mp, ok := a.pages[a.currentPage].(page.ModalPage); ok {
			mp.ClearModals()
		}
	}
	a.previousPage = a.currentPage
	a.currentPage = pageID
	if sizable, ok := a.pages[a.currentPage].(layout.Sizeable); ok {
		cmd := sizable.SetSize(a.width, a.height)
		cmds = append(cmds, cmd)
	}
	a.syncChatState()

	return tea.Batch(cmds...)
}

func (a *appModel) syncChatState() {
	chatPage, ok := a.pages[page.ChatPage].(*page.ChatPageModel)
	if !ok {
		return
	}
	a.chatPage = chatPage
	a.fileTree = chatPage.FileTree()
	a.viewer = chatPage.Viewer()
	a.tabBar = chatPage.TabBar()
	a.layoutMode = chatPage.LayoutMode()
}

func (a appModel) helpSections() []dialog.HelpSection {
	globalBindings := append([]key.Binding{}, a.keys.Global.Bindings()...)
	if !a.app.CoderAgent.IsBusy() {
		globalBindings = append(globalBindings, helpEsc)
	}

	sections := []dialog.HelpSection{
		{Title: "Global", Bindings: globalBindings},
	}

	sections = append(sections, a.pageHelpSections()...)
	sections = append(sections, a.dialogHelpSections()...)
	return sections
}

func (a appModel) pageHelpSections() []dialog.HelpSection {
	switch a.currentPage {
	case page.ChatPage:
		a.syncChatState()
		pageBindings := a.pageBindings(a.pages[a.currentPage])
		chatBindings := []key.Binding{
			a.keys.Chat.SwitchSession,
			a.keys.Chat.NewSession,
			a.keys.Chat.Commands,
			a.keys.Chat.Models,
			a.keys.Chat.ShowCompletionDialog,
			a.keys.Chat.ToggleSidebar,
			a.keys.Chat.NextPanel,
			a.keys.Chat.Cancel,
		}
		editorBindings := []key.Binding{
			a.keys.Chat.Send,
			a.keys.Chat.NewLine,
		}
		navigationBindings := []key.Binding{
			a.keys.Chat.PageUp,
			a.keys.Chat.PageDown,
			a.keys.Chat.HalfPageUp,
			a.keys.Chat.HalfPageDown,
		}

		extraEditorBindings := a.excludeBindings(
			pageBindings,
			a.keys.Global.Bindings(),
			chatBindings,
			editorBindings,
			navigationBindings,
			a.keys.FileTree.Bindings(),
			a.keys.Editor.Bindings(),
		)

		sections := []dialog.HelpSection{
			{Title: "Chat", Bindings: chatBindings},
			{Title: "Editor", Bindings: append(editorBindings, extraEditorBindings...)},
			{Title: "Navigation", Bindings: navigationBindings},
		}
		if a.layoutMode != page.ChatOnly {
			sections = append(sections,
				dialog.HelpSection{Title: "File tree", Bindings: a.keys.FileTree.Bindings()},
				dialog.HelpSection{Title: "Layout", Bindings: filterHelpBindings(
					a.keys.Chat.ToggleSidebar,
					a.keys.Chat.NextPanel,
					key.NewBinding(key.WithKeys("ctrl+r"), key.WithHelp("ctrl+r", "toggle editor+chat layout")),
				)},
			)
		}
		if a.layoutMode == page.SidebarEditor || a.layoutMode == page.SidebarChat {
			sections = append(sections, dialog.HelpSection{Title: "File", Bindings: filterHelpBindings(
				a.keys.Editor.EditExternal,
				a.keys.Editor.Save,
			)})
		}
		return sections
	case page.LogsPage:
		return []dialog.HelpSection{{
			Title:    "Logs",
			Bindings: append(a.pageBindings(a.pages[a.currentPage]), logsKeyReturnKey),
		}}
	case page.OrchestratorPage:
		return []dialog.HelpSection{{
			Title:    "Orchestrator",
			Bindings: a.pageBindings(a.pages[a.currentPage]),
		}}
	case page.SettingsPage:
		return []dialog.HelpSection{{
			Title:    "Settings",
			Bindings: a.pageBindings(a.pages[a.currentPage]),
		}}
	case page.SnapshotsPage:
		return []dialog.HelpSection{{
			Title:    "Snapshots",
			Bindings: a.pageBindings(a.pages[a.currentPage]),
		}}
	case page.EvaluatorPage:
		return []dialog.HelpSection{{
			Title:    "Self-Improvement",
			Bindings: a.pageBindings(a.pages[a.currentPage]),
		}}
	case page.DesignPage:
		return []dialog.HelpSection{{
			Title:    "Design",
			Bindings: a.pageBindings(a.pages[a.currentPage]),
		}}
	case page.InstancesPage:
		return []dialog.HelpSection{{
			Title:    "Instances Browser",
			Bindings: a.pageBindings(a.pages[a.currentPage]),
		}}
	default:
		return nil
	}
}

func (a appModel) dialogHelpSections() []dialog.HelpSection {
	var sections []dialog.HelpSection

	if a.showPermissions {
		sections = append(sections, dialog.HelpSection{
			Title:    "Permission dialog",
			Bindings: a.permissions.BindingKeys(),
		})
	}
	if a.showAskQuestion {
		sections = append(sections, dialog.HelpSection{
			Title:    "Question dialog",
			Bindings: a.askQuestion.BindingKeys(),
		})
	}
	if a.showQuit {
		sections = append(sections, dialog.HelpSection{
			Title:    "Quit dialog",
			Bindings: a.quit.BindingKeys(),
		})
	}
	if a.showSessionDialog {
		sections = append(sections, dialog.HelpSection{
			Title:    "Session dialog",
			Bindings: a.sessionDialog.BindingKeys(),
		})
	}
	if a.showCommandDialog {
		sections = append(sections, dialog.HelpSection{
			Title:    "Command dialog",
			Bindings: a.commandDialog.BindingKeys(),
		})
	}
	if a.showModelDialog {
		sections = append(sections, dialog.HelpSection{
			Title:    "Model dialog",
			Bindings: a.modelDialog.BindingKeys(),
		})
	}
	if a.showInitDialog {
		sections = append(sections, dialog.HelpSection{
			Title:    "Initialize dialog",
			Bindings: a.initDialog.Bindings(),
		})
	}
	if a.showThemeDialog {
		sections = append(sections, dialog.HelpSection{
			Title:    "Theme dialog",
			Bindings: a.themeDialog.BindingKeys(),
		})
	}
	if a.showFilepicker {
		sections = append(sections, dialog.HelpSection{
			Title:    "File picker",
			Bindings: a.filepicker.BindingKeys(),
		})
	}
	if a.showMultiArgumentsDialog {
		sections = append(sections, dialog.HelpSection{
			Title:    "Arguments dialog",
			Bindings: a.multiArgumentsDialog.Bindings(),
		})
	}

	return sections
}

func (a appModel) pageBindings(model tea.Model) []key.Binding {
	if bindings, ok := model.(layout.Bindings); ok {
		return bindings.BindingKeys()
	}
	return nil
}

func (a appModel) excludeBindings(bindings []key.Binding, groups ...[]key.Binding) []key.Binding {
	seen := make(map[string]struct{})
	for _, group := range groups {
		for _, binding := range group {
			seen[a.bindingSignature(binding)] = struct{}{}
		}
	}

	filtered := make([]key.Binding, 0, len(bindings))
	for _, binding := range bindings {
		signature := a.bindingSignature(binding)
		if _, ok := seen[signature]; ok {
			continue
		}
		filtered = append(filtered, binding)
		seen[signature] = struct{}{}
	}
	return filtered
}

func (a appModel) bindingSignature(binding key.Binding) string {
	return strings.Join(binding.Keys(), "|")
}

// minimalNeedsFullView reports whether, in minimal mode, an overlay or panel is
// open and the page must render its full-height layout instead of the compact
// live region, so the popup has room (the inline region grows, then shrinks).
func (a appModel) minimalNeedsFullView() bool {
	return a.showPermissions || a.showAskQuestion || a.showFilepicker || a.isCompacting ||
		a.showHelp || a.showQuit || a.showSessionDialog || a.showModelDialog ||
		a.showCommandDialog || a.showInitDialog || a.showThemeDialog || a.showPersonaDialog ||
		a.showProjectsDialog || a.showCronJobsDialog || a.showProjectInitDialog ||
		a.showMultiArgumentsDialog || a.showInfoDialog || a.terminalPanel.IsVisible()
}

func (a appModel) View() string {
	if a.gate.closed() {
		return a.gate.View()
	}
	pageView := a.pages[a.currentPage].View()
	if chat.IsMinimalMode() && a.minimalNeedsFullView() {
		if fv, ok := a.pages[a.currentPage].(interface{ FullView() string }); ok {
			pageView = fv.FullView()
		}
	}

	var components []string
	if a.terminalPanel.IsVisible() {
		components = []string{
			pageView,
			tuizone.MarkTerminalPanel(a.terminalPanel.View()),
		}
	} else {
		components = []string{pageView}
	}

	components = append(components, a.status.View())

	appView := lipgloss.JoinVertical(lipgloss.Top, components...)

	if a.showPermissions {
		overlay := a.permissions.View()
		row := lipgloss.Height(appView) / 2
		row -= lipgloss.Height(overlay) / 2
		col := lipgloss.Width(appView) / 2
		col -= lipgloss.Width(overlay) / 2
		appView = layout.PlaceOverlay(
			col,
			row,
			overlay,
			appView,
			true,
		)
	}

	if a.showAskQuestion {
		overlay := a.askQuestion.View()
		row := lipgloss.Height(appView) / 2
		row -= lipgloss.Height(overlay) / 2
		col := lipgloss.Width(appView) / 2
		col -= lipgloss.Width(overlay) / 2
		appView = layout.PlaceOverlay(
			col,
			row,
			overlay,
			appView,
			true,
		)
	}

	if a.showFilepicker {
		overlay := a.filepicker.View()
		row := lipgloss.Height(appView) / 2
		row -= lipgloss.Height(overlay) / 2
		col := lipgloss.Width(appView) / 2
		col -= lipgloss.Width(overlay) / 2
		appView = layout.PlaceOverlay(
			col,
			row,
			overlay,
			appView,
			true,
		)

	}

	// Show compacting status overlay
	if a.isCompacting {
		t := theme.CurrentTheme()
		style := lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(t.BorderFocused()).
			BorderBackground(t.Background()).
			Padding(1, 2).
			Background(t.Background()).
			Foreground(t.Text())

		overlay := style.Render("Summarizing\n" + a.compactingMessage)
		row := lipgloss.Height(appView) / 2
		row -= lipgloss.Height(overlay) / 2
		col := lipgloss.Width(appView) / 2
		col -= lipgloss.Width(overlay) / 2
		appView = layout.PlaceOverlay(
			col,
			row,
			overlay,
			appView,
			true,
		)
	}

	if a.showHelp {
		a.help.SetSections(a.helpSections())

		overlay := a.help.View()
		row := lipgloss.Height(appView) / 2
		row -= lipgloss.Height(overlay) / 2
		col := lipgloss.Width(appView) / 2
		col -= lipgloss.Width(overlay) / 2
		appView = layout.PlaceOverlay(
			col,
			row,
			overlay,
			appView,
			true,
		)
	}

	if a.showQuit {
		overlay := a.quit.View()
		row := lipgloss.Height(appView) / 2
		row -= lipgloss.Height(overlay) / 2
		col := lipgloss.Width(appView) / 2
		col -= lipgloss.Width(overlay) / 2
		appView = layout.PlaceOverlay(
			col,
			row,
			overlay,
			appView,
			true,
		)
	}

	if a.showSessionDialog {
		overlay := a.sessionDialog.View()
		row := lipgloss.Height(appView) / 2
		row -= lipgloss.Height(overlay) / 2
		col := lipgloss.Width(appView) / 2
		col -= lipgloss.Width(overlay) / 2
		appView = layout.PlaceOverlay(
			col,
			row,
			overlay,
			appView,
			true,
		)
	}

	if a.showModelDialog {
		overlay := a.modelDialog.View()
		row := lipgloss.Height(appView) / 2
		row -= lipgloss.Height(overlay) / 2
		col := lipgloss.Width(appView) / 2
		col -= lipgloss.Width(overlay) / 2
		appView = layout.PlaceOverlay(
			col,
			row,
			overlay,
			appView,
			true,
		)
	}

	if a.showCommandDialog {
		overlay := a.commandDialog.View()
		row := lipgloss.Height(appView) / 2
		row -= lipgloss.Height(overlay) / 2
		col := lipgloss.Width(appView) / 2
		col -= lipgloss.Width(overlay) / 2
		appView = layout.PlaceOverlay(
			col,
			row,
			overlay,
			appView,
			true,
		)
	}

	if a.showInitDialog {
		overlay := a.initDialog.View()
		appView = layout.PlaceOverlay(
			a.width/2-lipgloss.Width(overlay)/2,
			a.height/2-lipgloss.Height(overlay)/2,
			overlay,
			appView,
			true,
		)
	}

	if a.showThemeDialog {
		overlay := a.themeDialog.View()
		row := lipgloss.Height(appView) / 2
		row -= lipgloss.Height(overlay) / 2
		col := lipgloss.Width(appView) / 2
		col -= lipgloss.Width(overlay) / 2
		appView = layout.PlaceOverlay(
			col,
			row,
			overlay,
			appView,
			true,
		)
	}

	if a.showModeDialog {
		overlay := a.modeDialog.View()
		row := lipgloss.Height(appView)/2 - lipgloss.Height(overlay)/2
		col := lipgloss.Width(appView)/2 - lipgloss.Width(overlay)/2
		appView = layout.PlaceOverlay(col, row, overlay, appView, true)
	}

	if a.showPersonaDialog {
		overlay := a.personaDialog.View()
		row := lipgloss.Height(appView) / 2
		row -= lipgloss.Height(overlay) / 2
		col := lipgloss.Width(appView) / 2
		col -= lipgloss.Width(overlay) / 2
		appView = layout.PlaceOverlay(
			col,
			row,
			overlay,
			appView,
			true,
		)
	}

	if a.showProjectsDialog {
		overlay := a.projectsDialog.View()
		row := lipgloss.Height(appView)/2 - lipgloss.Height(overlay)/2
		col := lipgloss.Width(appView)/2 - lipgloss.Width(overlay)/2
		appView = layout.PlaceOverlay(col, row, overlay, appView, true)
	}

	if a.showCronJobsDialog {
		overlay := a.cronJobsDialog.View()
		row := lipgloss.Height(appView)/2 - lipgloss.Height(overlay)/2
		col := lipgloss.Width(appView)/2 - lipgloss.Width(overlay)/2
		appView = layout.PlaceOverlay(col, row, overlay, appView, true)
	}

	if a.showProjectInitDialog {
		overlay := a.projectInitDialog.View()
		row := lipgloss.Height(appView)/2 - lipgloss.Height(overlay)/2
		col := lipgloss.Width(appView)/2 - lipgloss.Width(overlay)/2
		appView = layout.PlaceOverlay(col, row, overlay, appView, true)
	}

	if a.showMultiArgumentsDialog {
		overlay := a.multiArgumentsDialog.View()
		row := lipgloss.Height(appView) / 2
		row -= lipgloss.Height(overlay) / 2
		col := lipgloss.Width(appView) / 2
		col -= lipgloss.Width(overlay) / 2
		appView = layout.PlaceOverlay(
			col,
			row,
			overlay,
			appView,
			true,
		)
	}

	if a.showInfoDialog {
		overlay := a.infoDialog.View()
		row := lipgloss.Height(appView) / 2
		row -= lipgloss.Height(overlay) / 2
		col := lipgloss.Width(appView) / 2
		col -= lipgloss.Width(overlay) / 2
		appView = layout.PlaceOverlay(
			col,
			row,
			overlay,
			appView,
			true,
		)
	}

	// Render bubbleup alert overlay as the final layer
	appView = a.alert.Render(appView)

	return tuizone.Manager.Scan(appView)
}

// buildDiagnosticsSummary returns a human-readable summary of LSP diagnostics.
func (a *appModel) buildDiagnosticsSummary() string {
	if a.app == nil || len(a.app.LSPClients) == 0 {
		return "LSP: No language servers active"
	}

	var errors, warnings, hints, infos int
	var fileCount int
	for _, client := range a.app.LSPClients {
		for _, diags := range client.GetDiagnostics() {
			if len(diags) > 0 {
				fileCount++
			}
			for _, d := range diags {
				switch d.Severity {
				case protocol.SeverityError:
					errors++
				case protocol.SeverityWarning:
					warnings++
				case protocol.SeverityHint:
					hints++
				case protocol.SeverityInformation:
					infos++
				}
			}
		}
	}

	if errors == 0 && warnings == 0 && hints == 0 && infos == 0 {
		return "LSP: No diagnostics"
	}

	var parts []string
	if errors > 0 {
		parts = append(parts, fmt.Sprintf("%d errors", errors))
	}
	if warnings > 0 {
		parts = append(parts, fmt.Sprintf("%d warnings", warnings))
	}
	if hints > 0 {
		parts = append(parts, fmt.Sprintf("%d hints", hints))
	}
	if infos > 0 {
		parts = append(parts, fmt.Sprintf("%d info", infos))
	}
	return fmt.Sprintf("LSP Diagnostics (%d files): %s", fileCount, strings.Join(parts, ", "))
}

func (a *appModel) handleMouse(msg tea.MouseMsg) (tea.Cmd, bool) {
	if a.showQuit || a.showPermissions || a.showAskQuestion || a.showSessionDialog || a.showCommandDialog ||
		a.showModelDialog || a.showModeDialog || a.showInitDialog || a.showFilepicker || a.showThemeDialog ||
		a.showMultiArgumentsDialog {
		return nil, false
	}

	// Mouse wheel: forward to terminal panel for scrollback.
	if msg.Button == tea.MouseButtonWheelUp || msg.Button == tea.MouseButtonWheelDown {
		if a.terminalPanel.IsVisible() && a.terminalPanel.HasTerminals() &&
			tuizone.InBounds(tuizone.TerminalPanel, msg) {
			newPanel, panelCmd := a.terminalPanel.Update(msg)
			a.terminalPanel = newPanel
			return panelCmd, true
		}
		return nil, false
	}

	// Middle-click: close terminal tab.
	if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonMiddle {
		if a.terminalPanel.IsVisible() {
			for i := 0; i < a.terminalPanel.TabCount(); i++ {
				if tuizone.InBounds(tuizone.TerminalTabID(i), msg) {
					a.terminalPanel.CloseTabAt(i)
					if !a.terminalPanel.HasTerminals() {
						a.terminalFocused = false
						a.terminalPanel.Blur()
					}
					logging.Debug("tui: middle-click closed terminal tab", "idx", i)
					return a.triggerResize(), true
				}
			}
		}
		return nil, false
	}

	if msg.Action != tea.MouseActionPress || msg.Button != tea.MouseButtonLeft {
		return nil, false
	}

	if tuizone.InBounds(tuizone.StatusHelp, msg) {
		a.showHelp = !a.showHelp
		return nil, true
	}

	if tuizone.InBounds(tuizone.StatusDiagnostics, msg) {
		summary := a.buildDiagnosticsSummary()
		if summary != "" {
			return util.CmdHandler(util.InfoMsg{
				Type: util.InfoTypeInfo,
				Msg:  summary,
				TTL:  15 * time.Second,
			}), true
		}
		return nil, true
	}

	// Left-click on a workspace header tab → switch the chat page layout mode.
	if a.currentPage == page.ChatPage && a.chatPage != nil {
		for i := 0; i < a.chatPage.MainTabCount(); i++ {
			if tuizone.InBounds(tuizone.MainTabID(i), msg) {
				cmd, handled := a.chatPage.SelectMainTab(i)
				if handled {
					logging.Debug("tui: left-click on main tab → switch layout", "idx", i)
					return cmd, true
				}
			}
		}
	}

	// Left-click on the sidebar repository URL → open it in the browser.
	if tuizone.InBounds(tuizone.SidebarRepo, msg) {
		if err := auth.OpenBrowser(chat.RepoURL); err != nil {
			logging.Debug("tui: failed to open repo URL", "err", err)
		}
		return nil, true
	}

	if a.currentPage == page.ChatPage && tuizone.InBounds(tuizone.StatusSession, msg) {
		return a.openSessionDialog(), true
	}
	if tuizone.InBounds(tuizone.StatusModel, msg) {
		return a.openModelDialog(), true
	}

	// Left-click on a terminal tab → switch to that tab and focus.
	if a.terminalPanel.IsVisible() {
		for i := 0; i < a.terminalPanel.TabCount(); i++ {
			if tuizone.InBounds(tuizone.TerminalTabID(i), msg) {
				a.terminalPanel.SetActiveTab(i)
				a.terminalFocused = true
				a.terminalPanel.Focus()
				logging.Debug("tui: left-click on terminal tab → switch and focus", "idx", i)
				return nil, true
			}
		}
	}

	// Left-click on the terminal body → give focus to terminal.
	if a.terminalPanel.IsVisible() && a.terminalPanel.HasTerminals() &&
		tuizone.InBounds(tuizone.TerminalPanel, msg) {
		if !a.terminalFocused {
			a.terminalFocused = true
			a.terminalPanel.Focus()
			logging.Debug("tui: mouse click on terminal panel → focus terminal")
		}
		return nil, true
	}

	// Left-click on the chat viewport → return focus to chat (blur terminal).
	// Return handled=false so the click propagates to the chat page.
	if tuizone.InBounds(tuizone.ChatViewport, msg) {
		if a.terminalFocused {
			a.terminalFocused = false
			a.terminalPanel.Blur()
			logging.Debug("tui: mouse click on chat panel → blur terminal")
		}
		return nil, false
	}

	return nil, false
}

func New(app *app.App) tea.Model {
	startPage := page.ChatPage
	chatPage := page.NewChatPage(app)
	model := &appModel{
		gate:              newGateModel(),
		currentPage:       startPage,
		loadedPages:       make(map[page.PageID]bool),
		keys:              DefaultKeyMap(),
		status:            core.NewStatusCmp(app.LSPClients),
		help:              dialog.NewHelpCmp(),
		quit:              dialog.NewQuitCmp(),
		sessionDialog:     dialog.NewSessionDialogCmp(),
		commandDialog:     dialog.NewCommandDialogCmp(),
		modelDialog:       dialog.NewModelDialogCmp(),
		modeDialog:        dialog.NewModeDialogCmp(),
		permissions:       dialog.NewPermissionDialogCmp(),
		askQuestion:       dialog.NewAskQuestionDialogCmp(),
		initDialog:        dialog.NewInitDialogCmp(),
		themeDialog:       dialog.NewThemeDialogCmp(),
		personaDialog:     dialog.NewPersonaDialogCmp(),
		projectsDialog:    dialog.NewProjectsDialogCmp(),
		projectInitDialog: dialog.NewProjectInitConfirmDialogCmp(),
		cronJobsDialog:    dialog.NewCronJobsDialogCmp(),
		infoDialog:        dialog.NewInfoDialogCmp(),
		app:               app,
		commands:          []dialog.Command{},
		chatPage:          chatPage,
		fileTree:          chatPage.FileTree(),
		viewer:            chatPage.Viewer(),
		tabBar:            chatPage.TabBar(),
		layoutMode:        chatPage.LayoutMode(),
		pages: map[page.PageID]tea.Model{
			page.ChatPage:         chatPage,
			page.LogsPage:         page.NewLogsPage(),
			page.SettingsPage:     page.NewSettingsPage(app),
			page.OrchestratorPage: page.NewOrchestratorPage(app),
			page.SnapshotsPage:    page.NewSnapshotsPage(app),
			page.EvaluatorPage:    page.NewEvaluatorPage(app.Evaluator),
			page.DesignPage:       page.NewDesignPage(""),
			page.InstancesPage:    page.NewInstancesPage(),
		},
		filepicker:     dialog.NewFilepickerCmp(app),
		terminalPanel:  terminal.NewTerminalPanel(),
		designEventsCh: design.Events().Subscribe(context.Background()),
		designAutoOpen: design.NewBrowserAutoOpener(),
		alert: bubbleup.NewAlertModel(60, false, 5*time.Second).
			WithPosition(bubbleup.TopRightPosition).
			WithMinWidth(20).
			WithUnicodePrefix().
			WithAllowEscToClose(),
	}

	model.RegisterCommand(dialog.Command{
		ID:          "init",
		Title:       "Initialize Project",
		Description: "Create/Update AGENTS.md",
		Category:    dialog.CommandCategoryGeneral,
		Handler: func(cmd dialog.Command) tea.Cmd {
			prompt := `Please analyze this codebase and create or update AGENTS.md containing:
1. Build/lint/test commands - especially for running a single test
2. Code style guidelines including imports, formatting, types, naming conventions, error handling, etc.

The file you create will be given to agentic coding agents (such as yourself) that operate in this repository. Make it about 20 lines long.
If AGENTS.md already exists, improve it.
If PANDO.md or CLAUDE.md already exist, migrate any useful repository guidance from them into AGENTS.md.
If there are Cursor rules (in .cursor/rules/ or .cursorrules) or Copilot rules (in .github/copilot-instructions.md), make sure to include them.`
			return tea.Batch(
				util.CmdHandler(chat.SendMsg{
					Text: prompt,
				}),
			)
		},
	})

	model.RegisterCommand(dialog.Command{
		ID:          "compact",
		Title:       "Compact Session",
		Description: "Summarize the current session and create a new one with the summary",
		Category:    dialog.CommandCategoryGeneral,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return func() tea.Msg {
				return startCompactSessionMsg{}
			}
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "new-session",
		Title:       "New Session",
		Description: "Clear the current chat and start a new session",
		Shortcut:    "Ctrl+N",
		Category:    dialog.CommandCategorySessions,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return util.CmdHandler(chat.SessionClearedMsg{})
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "evaluate-session",
		Title:       "Evaluate Session",
		Description: "Score the current session with the self-improvement evaluator",
		Category:    dialog.CommandCategorySessions,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return util.CmdHandler(evaluateSessionMsg{})
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "skill-proposals",
		Title:       "Skill Proposals",
		Description: "List pending skill proposals (review with /proposals diff|apply|reject <id>)",
		Category:    dialog.CommandCategorySessions,
		Handler: func(cmd dialog.Command) tea.Cmd {
			out, err := skills.RunProposalsCommand(skills.NewProposalManager(config.WorkingDirectory(), ""), "", "tui")
			if err != nil {
				return util.ReportWarn(err.Error())
			}
			return util.CmdHandler(chat.NoticeMsg{Text: out})
		},
	})
	for _, rating := range []string{"good", "bad"} {
		rating := rating
		model.RegisterCommand(dialog.Command{
			ID:          "feedback-" + rating,
			Title:       "Session Feedback: " + rating,
			Description: "Rate the current session " + rating + " (re-scores it with the self-improvement evaluator)",
			Category:    dialog.CommandCategorySessions,
			Handler: func(cmd dialog.Command) tea.Cmd {
				return util.CmdHandler(feedbackSessionMsg{rating: rating})
			},
		})
	}
	model.RegisterCommand(dialog.Command{
		ID:          "switch-session",
		Title:       "Switch Session",
		Description: "Open the session switcher",
		Shortcut:    "Ctrl+S",
		Category:    dialog.CommandCategorySessions,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return util.CmdHandler(dialog.OpenSessionDialogMsg{})
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "select-model",
		Title:       "Select Model",
		Description: "Open the model selection dialog",
		Shortcut:    "Ctrl+O",
		Category:    dialog.CommandCategoryModels,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return util.CmdHandler(dialog.OpenModelDialogMsg{})
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "select-persona",
		Title:       "Select Persona",
		Description: "Choose the active assistant persona",
		Category:    dialog.CommandCategoryGeneral,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return util.CmdHandler(dialog.OpenPersonaDialogMsg{})
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "toggle-help",
		Title:       "Toggle Help",
		Description: "Show or hide the help overlay",
		Shortcut:    "Ctrl+H",
		Category:    dialog.CommandCategoryGeneral,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return util.CmdHandler(dialog.ToggleHelpMsg{})
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "switch-project",
		Title:       "Switch Project",
		Description: "Open the project switcher",
		Shortcut:    "Ctrl+Alt+P",
		Category:    dialog.CommandCategoryGeneral,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return util.CmdHandler(dialog.OpenProjectsDialogMsg{})
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "select-files",
		Title:       "Select Files",
		Description: "Open the file picker and attach files",
		Shortcut:    "Ctrl+F",
		Category:    dialog.CommandCategoryFiles,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return util.CmdHandler(dialog.OpenFilepickerMsg{})
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "edit-file",
		Title:       "Edit File",
		Description: "Open a file in the inline editor (Ctrl+I on active file)",
		Shortcut:    "Ctrl+I",
		Category:    dialog.CommandCategoryFiles,
		Handler: func(cmd dialog.Command) tea.Cmd {
			// If there's an active file, open it in inline editor
			if model.tabBar != nil && model.tabBar.ActivePath() != "" {
				return util.CmdHandler(editor.OpenEditableFileMsg{Path: model.tabBar.ActivePath()})
			}
			// Otherwise open the file picker in edit mode
			model.filepickerMode = "edit"
			model.showFilepicker = true
			model.filepicker.ToggleFilepicker(true)
			return nil
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "toggle-editor-chat-layout",
		Title:       "Toggle Editor+Chat Layout",
		Description: "Cycle through chat, sidebar, split, and tabbed editor layouts",
		Shortcut:    "Ctrl+R",
		Category:    dialog.CommandCategoryView,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return func() tea.Msg {
				chatModel, ok := model.pages[page.ChatPage].(*page.ChatPageModel)
				if !ok {
					return nil
				}
				_, outCmd := chatModel.Update(tea.KeyMsg{Type: tea.KeyCtrlR, Runes: []rune{'r'}})
				if outCmd != nil {
					return outCmd()
				}
				return nil
			}
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "settings",
		Title:       "Settings",
		Description: "Open configuration settings",
		Shortcut:    "Ctrl+G",
		Category:    dialog.CommandCategoryView,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return util.CmdHandler(page.PageChangeMsg{ID: page.SettingsPage})
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "show-diagnostics",
		Title:       "Show Diagnostics Summary",
		Description: "Display the current LSP diagnostics summary",
		Category:    dialog.CommandCategoryView,
		Handler: func(cmd dialog.Command) tea.Cmd {
			summary := model.buildDiagnosticsSummary()
			if summary == "" {
				return nil
			}
			return util.CmdHandler(util.InfoMsg{
				Type: util.InfoTypeInfo,
				Msg:  summary,
				TTL:  15 * time.Second,
			})
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "skills",
		Title:       "Skills",
		Description: "Manage skills (list, activate, deactivate)",
		Category:    dialog.CommandCategoryGeneral,
		Handler: func(cmd dialog.Command) tea.Cmd {
			if app.SkillManager == nil {
				return util.ReportWarn("Skills system not enabled")
			}
			metadata := app.SkillManager.GetAllMetadata()
			if len(metadata) == 0 {
				return util.ReportInfo("No skills discovered")
			}
			info := "Discovered skills:\n"
			for _, m := range metadata {
				info += fmt.Sprintf("  - %s v%s: %s\n", m.Name, m.Version, m.Description)
			}
			return tea.Batch(
				util.CmdHandler(chat.SendMsg{Text: "/skills list\n" + info}),
			)
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "logs",
		Title:       "View Logs",
		Description: "Open the logs page",
		Shortcut:    "Ctrl+L",
		Category:    dialog.CommandCategoryView,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return util.CmdHandler(page.PageChangeMsg{ID: page.LogsPage})
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "snapshots",
		Title:       "View Snapshots",
		Description: "Browse session snapshots and revert changes",
		Shortcut:    "Ctrl+Shift+S",
		Category:    dialog.CommandCategoryView,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return func() tea.Msg {
				return page.PageChangeMsg{ID: page.SnapshotsPage}
			}
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "design",
		Title:       "Design Studio",
		Description: "Browse design artifacts, open previews and diff versions",
		Shortcut:    "Ctrl+Alt+D",
		Category:    dialog.CommandCategoryView,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return func() tea.Msg {
				return page.PageChangeMsg{ID: page.DesignPage}
			}
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "evaluator",
		Title:       "Self-Improvement",
		Description: "Open the self-improvement evaluator dashboard",
		Shortcut:    "Ctrl+Shift+E",
		Category:    dialog.CommandCategoryView,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return func() tea.Msg {
				return page.PageChangeMsg{ID: page.EvaluatorPage}
			}
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "create-snapshot",
		Title:       "Create Snapshot",
		Description: "Create a manual snapshot of the current working directory",
		Category:    dialog.CommandCategoryGeneral,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return func() tea.Msg {
				if app.AgentVCS != nil {
					ctx := context.Background()
					sessionID := model.selectedSession.ID
					if sessionID == "" {
						sessionID = "manual"
					}
					_, err := app.AgentVCS.Record(ctx, sessionID, "Manual commit")
					if err != nil {
						logging.Error("Failed to create manual commit", "error", err)
					} else {
						logging.Info("Manual commit created")
					}
				}
				return nil
			}
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "switch-theme",
		Title:       "Switch Theme",
		Description: "Open the theme picker",
		Shortcut:    "Ctrl+T",
		Category:    dialog.CommandCategoryView,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return util.CmdHandler(dialog.OpenThemeDialogMsg{})
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "orchestrator",
		Title:       "Orchestrator",
		Description: "Open the Mesnada orchestrator dashboard",
		Shortcut:    "Ctrl+M",
		Category:    dialog.CommandCategoryView,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return util.CmdHandler(page.PageChangeMsg{ID: page.OrchestratorPage})
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "cronjobs",
		Title:       "CronJobs",
		Description: "Open the cronjob manager dialog",
		Shortcut:    "Ctrl+Alt+J",
		Category:    dialog.CommandCategoryView,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return util.CmdHandler(dialog.OpenCronJobsDialogMsg{})
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "instances-browser",
		Title:       "Instances Browser",
		Description: "Browse and observe remote Pando instances",
		Shortcut:    "Ctrl+Alt+I",
		Category:    dialog.CommandCategoryView,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return func() tea.Msg {
				return page.PageChangeMsg{ID: page.InstancesPage}
			}
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "copilot-login",
		Title:       "Copilot Login",
		Description: "Authenticate with GitHub Copilot",
		Category:    dialog.CommandCategoryGeneral,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return copilotLoginCommand()
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "copilot-logout",
		Title:       "Copilot Logout",
		Description: "Remove Copilot authentication",
		Category:    dialog.CommandCategoryGeneral,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return copilotLogoutCommand()
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "copilot-status",
		Title:       "Copilot Status",
		Description: "Show Copilot authentication status",
		Category:    dialog.CommandCategoryGeneral,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return copilotStatusCommand()
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "open-terminal",
		Title:       "Open Terminal Emulator Embedded",
		Description: "Open an embedded terminal in the bottom panel",
		Shortcut:    "Ctrl+U",
		Category:    dialog.CommandCategoryView,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return model.toggleTerminalPanel()
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "new-terminal-tab",
		Title:       "New Terminal Tab",
		Description: "Open a new embedded terminal tab and focus it",
		Shortcut:    "Ctrl+Y",
		Category:    dialog.CommandCategoryView,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return model.openNewTerminalTab()
		},
	})
	model.RegisterCommand(dialog.Command{
		ID:          "next-terminal-tab",
		Title:       "Next Terminal Tab",
		Description: "Switch to the next embedded terminal tab",
		Shortcut:    "Ctrl+Shift+Y",
		Category:    dialog.CommandCategoryView,
		Handler: func(cmd dialog.Command) tea.Cmd {
			return model.nextTerminalTab()
		},
	})

	// Extension commands, when the build has any.
	for _, cmd := range dialog.LoadExtensionCommands() {
		model.RegisterCommand(cmd)
	}

	// Load custom commands
	customCommands, err := dialog.LoadCustomCommands()
	if err != nil {
		logging.Warn("Failed to load custom commands", "error", err)
	} else {
		for _, cmd := range customCommands {
			model.RegisterCommand(cmd)
		}
	}

	return model
}

// modelChangeReport reports the outcome of a model change both as a toast and
// as a chat notice, so non-interactive drivers (which read the transcript, not
// the toasts) see the confirmation.
func modelChangeReport(report func(string) tea.Cmd, text string) tea.Cmd {
	return tea.Batch(report(text), util.CmdHandler(chat.NoticeMsg{Text: text}))
}

// pendingProposalsHintCmd shows "N skill proposals pending - /proposals" when
// proposals were filed since the user last listed them.
func pendingProposalsHintCmd() tea.Cmd {
	return func() tea.Msg {
		hint := skills.NewProposalManager(config.WorkingDirectory(), "").PendingHint()
		if hint == "" {
			return nil
		}
		return util.InfoMsg{Type: util.InfoTypeInfo, Msg: hint}
	}
}
