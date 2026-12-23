package page

import (
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"

	"context"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	pandoapp "github.com/digiogithub/pando/internal/app"
	"github.com/digiogithub/pando/internal/caveman"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/extensions"
	"github.com/digiogithub/pando/internal/llm/agent"
	"github.com/digiogithub/pando/internal/llm/models"
	llmtools "github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/mcpauth"
	"github.com/digiogithub/pando/internal/mesnada/engines"
	"github.com/digiogithub/pando/internal/rag/embeddings"
	pandoruntime "github.com/digiogithub/pando/internal/runtime"
	"github.com/digiogithub/pando/internal/skills/catalog"
	"github.com/digiogithub/pando/internal/telemetry"
	"github.com/digiogithub/pando/internal/tui/components/chat"
	"github.com/digiogithub/pando/internal/tui/components/dialog"
	"github.com/digiogithub/pando/internal/tui/components/filetree"
	"github.com/digiogithub/pando/internal/tui/components/settings"
	"github.com/digiogithub/pando/internal/tui/layout"
	"github.com/digiogithub/pando/internal/tui/styles"
	"github.com/digiogithub/pando/internal/tui/theme"
	"github.com/digiogithub/pando/internal/tui/util"
	"github.com/digiogithub/pando/pkg/extension"
)

// configExternalChangeMsg is sent to the settings page when the config file
// changes from an external source (file write or Web-UI save). This triggers a
// sections rebuild without causing a save-loop.
type configExternalChangeMsg struct{}

type skillUninstalledMsg struct {
	skillName string
	err       error
}

type skillUpdatedMsg struct {
	skillName string
	err       error
}

type lspPresetAddedMsg struct {
	presetName string
	err        error
}

type codeIndexStartedMsg struct {
	projectID string
	jobID     string
	err       error
}

type embeddingTestResultMsg struct {
	embType   string // "document" or "code"
	ok        bool
	latencyMS int64
	dimension int
	provider  string
	model     string
	baseURL   string
	err       error
}

type providerAccountActionMsg struct {
	info string
	err  error
}

type settingsPage struct {
	width              int
	height             int
	app                *pandoapp.App
	settings           settings.SettingsCmp
	catalogDialog      *dialog.SkillsCatalogDialog
	addProviderDialog  dialog.AddProviderDialog
	addMCPServerDialog dialog.AddMCPServerDialog
	modelDialog        dialog.ModelDialog
	modelDialogField   *settings.Field
	modelDialogSection string
	configChangeCh     chan config.ConfigChangeEvent
}

// waitForConfigChange returns a blocking tea.Cmd that resolves when an
// external (non-TUI) config change event arrives on the channel.
func waitForConfigChange(ch <-chan config.ConfigChangeEvent) tea.Cmd {
	return func() tea.Msg {
		for ev := range ch {
			if ev.Source != "tui" {
				return configExternalChangeMsg{}
			}
		}
		return nil
	}
}

func (p *settingsPage) Init() tea.Cmd {
	// Subscribe to the config event bus so external changes are reflected live.
	p.configChangeCh = make(chan config.ConfigChangeEvent, 8)
	config.Bus.Subscribe(p.configChangeCh)
	return tea.Batch(p.settings.Init(), waitForConfigChange(p.configChangeCh), checkPersonaRouterHealth())
}

func (p *settingsPage) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	// Handle catalog dialog result messages at this level regardless of dialog state
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		p.width = msg.Width
		p.height = msg.Height
		return p, p.SetSize(msg.Width, msg.Height)
	case settings.OpenModelFieldDialogMsg:
		return p, p.openModelFieldDialog(msg)
	case settings.SaveFieldMsg:
		if msg.Field.Key == "action:open_skills_catalog" {
			return p, p.openCatalogDialog()
		}
		if strings.HasPrefix(msg.Field.Key, "action:uninstall_skill:") {
			name := strings.TrimPrefix(msg.Field.Key, "action:uninstall_skill:")
			return p, p.uninstallSkill(name)
		}
		if strings.HasPrefix(msg.Field.Key, "action:update_skill:") {
			name := strings.TrimPrefix(msg.Field.Key, "action:update_skill:")
			return p, p.updateSkill(name)
		}
		if strings.HasPrefix(msg.Field.Key, "action:lsp_preset:") {
			presetName := strings.TrimPrefix(msg.Field.Key, "action:lsp_preset:")
			return p, p.addLSPPreset(presetName)
		}
		if strings.HasPrefix(msg.Field.Key, "action:delete_mcp_server:") {
			serverName := strings.TrimPrefix(msg.Field.Key, "action:delete_mcp_server:")
			return p, p.deleteMCPServer(serverName)
		}
		if strings.HasPrefix(msg.Field.Key, "action:mcp_login:") {
			serverName := strings.TrimPrefix(msg.Field.Key, "action:mcp_login:")
			return p, p.loginMCPServer(serverName)
		}
		if strings.HasPrefix(msg.Field.Key, "action:mcp_logout:") {
			serverName := strings.TrimPrefix(msg.Field.Key, "action:mcp_logout:")
			return p, p.logoutMCPServer(serverName)
		}
		if strings.HasPrefix(msg.Field.Key, "action:delete_provider_account:") {
			id := strings.TrimPrefix(msg.Field.Key, "action:delete_provider_account:")
			return p, p.deleteProviderAccount(id)
		}
		if strings.HasPrefix(msg.Field.Key, "action:login_provider_account:") {
			id := strings.TrimPrefix(msg.Field.Key, "action:login_provider_account:")
			return p, p.loginProviderAccount(id)
		}
		if strings.HasPrefix(msg.Field.Key, "action:model_auto_") {
			return p, p.handleModelAutoAction(msg.Field.Key)
		}
		if strings.HasPrefix(msg.Field.Key, "action:decision_model_") {
			return p, p.handleDecisionModelAction(msg.Field.Key)
		}
		if msg.Field.Key == "action:add_provider" {
			return p, p.openAddProviderDialog()
		}
		if msg.Field.Key == "action:add_mcp_server" {
			return p, p.openAddMCPServerDialog()
		}
		if msg.Field.Key == "action:remembrances_index_workdir" {
			return p, p.indexWorkingDirectory()
		}
		if msg.Field.Key == "action:remembrances_test_doc_embedding" {
			return p, p.testEmbeddingConnection("document")
		}
		if msg.Field.Key == "action:remembrances_test_code_embedding" {
			return p, p.testEmbeddingConnection("code")
		}
		if msg.Field.Key == "action:telemetry_copy_id" {
			return p, p.copyTelemetryDebugID()
		}
		if msg.Field.Key == "action:telemetry_regenerate_id" {
			return p, p.regenerateTelemetryID()
		}
		if msg.Field.Key == "agents."+string(config.AgentPersonaSelector)+".useDecisionModel" ||
			strings.HasPrefix(msg.Field.Key, decisionKeyPrefix) {
			return p, tea.Batch(p.saveField(msg), checkPersonaRouterHealth())
		}
		return p, p.saveField(msg)
	case personaRouterHealthMsg:
		setPersonaRouterHealth(msg.key, msg.status)
		p.settings.SetSections(buildSections(p.app))
		p.settings.SetSize(p.width, p.height)
		return p, nil
	case skillUninstalledMsg:
		p.settings.SetSections(buildSections(p.app))
		p.settings.SetSize(p.width, p.height)
		if msg.err != nil {
			return p, util.ReportError(msg.err)
		}
		return p, util.ReportInfo("Skill uninstalled: " + msg.skillName)
	case skillUpdatedMsg:
		p.settings.SetSections(buildSections(p.app))
		p.settings.SetSize(p.width, p.height)
		if msg.err != nil {
			return p, util.ReportError(msg.err)
		}
		return p, util.ReportInfo("Skill updated: " + msg.skillName)
	case dialog.InstallSkillMsg:
		return p, p.installSkill(msg)
	case dialog.SkillInstalledMsg:
		p.catalogDialog = nil
		p.settings.SetSections(buildSections(p.app))
		p.settings.SetSize(p.width, p.height)
		if msg.Err != nil {
			return p, util.ReportError(msg.Err)
		}
		successMsg := fmt.Sprintf("Skill '%s' installed to %s", msg.SkillName, msg.InstallDir)
		return p, util.ReportInfo(successMsg)
	case dialog.CloseSkillsCatalogMsg:
		p.catalogDialog = nil
		return p, nil
	case dialog.ProviderAccountCreatedMsg:
		p.addProviderDialog = nil
		err := config.AddProviderAccount(msg.Account)
		p.settings.SetSections(buildSections(p.app))
		p.settings.SetSize(p.width, p.height)
		if err != nil {
			return p, util.ReportError(err)
		}
		// GitHub Copilot authenticates via the OAuth device-code flow rather than
		// an API key. Launch that login flow automatically so the user sees the
		// verification code right after adding the account instead of having to
		// run the Copilot login command manually.
		if msg.Account.Type == models.ProviderCopilot {
			return p, tea.Batch(
				util.ReportInfo("Provider added: "+msg.Account.DisplayName),
				util.CmdHandler(dialog.StartCopilotLoginMsg{}),
			)
		}
		return p, util.ReportInfo("Provider added: " + msg.Account.DisplayName)
	case dialog.CloseAddProviderDialogMsg:
		p.addProviderDialog = nil
		return p, nil
	case dialog.MCPServerCreatedMsg:
		p.addMCPServerDialog = nil
		if err := config.UpdateMCPServer(msg.Name, msg.Server); err != nil {
			p.settings.SetSections(buildSections(p.app))
			p.settings.SetSize(p.width, p.height)
			return p, util.ReportError(err)
		}
		agent.ResetMcpToolsCache()
		p.refreshMCPServer(msg.Name)
		p.settings.SetSections(buildSections(p.app))
		p.settings.SetSize(p.width, p.height)
		p.settings.SetActiveField("MCP Servers", fmt.Sprintf("mcpServers.%s.name", msg.Name))
		return p, util.ReportInfo("MCP server added: " + msg.Name)
	case dialog.CloseAddMCPServerDialogMsg:
		p.addMCPServerDialog = nil
		return p, nil
	case dialog.ModelDialogSelectionMsg:
		if p.modelDialogField == nil {
			p.modelDialog = nil
			return p, nil
		}
		selectedField := *p.modelDialogField
		selectedField.Value = string(msg.Selected.ID)
		p.modelDialog = nil
		p.modelDialogField = nil
		saveMsg := settings.SaveFieldMsg{SectionTitle: p.modelDialogSection, Field: selectedField}
		p.modelDialogSection = ""
		return p, p.saveField(saveMsg)
	case dialog.CloseModelDialogMsg:
		p.modelDialog = nil
		p.modelDialogField = nil
		p.modelDialogSection = ""
		return p, nil
	case lspPresetAddedMsg:
		p.settings.SetSections(buildSections(p.app))
		p.settings.SetSize(p.width, p.height)
		if msg.err != nil {
			return p, util.ReportError(msg.err)
		}
		return p, util.ReportInfo("LSP server added: " + msg.presetName)
	case codeIndexStartedMsg:
		p.settings.SetSections(buildSections(p.app))
		p.settings.SetSize(p.width, p.height)
		if msg.err != nil {
			return p, util.ReportError(msg.err)
		}
		return p, util.ReportInfo(fmt.Sprintf("Indexing started for project %q (job: %s)", msg.projectID, msg.jobID))
	case embeddingTestResultMsg:
		if msg.err != nil {
			return p, util.ReportError(fmt.Errorf("%s embedding test failed: %w", msg.embType, msg.err))
		}
		return p, util.ReportInfo(fmt.Sprintf(
			"%s embedding OK — provider: %s, model: %s, dim: %d, latency: %dms",
			msg.embType, msg.provider, msg.model, msg.dimension, msg.latencyMS,
		))
	case providerAccountActionMsg:
		p.settings.SetSections(buildSections(p.app))
		p.settings.SetSize(p.width, p.height)
		if msg.err != nil {
			return p, util.ReportError(msg.err)
		}
		return p, util.ReportInfo(msg.info)
	case decisionTestResultMsg:
		switch {
		case msg.err != nil:
			return p, util.ReportError(fmt.Errorf("decision model test failed: %w", msg.err))
		case msg.ok:
			return p, util.ReportInfo("Decision model OK: " + msg.summary)
		default:
			return p, util.ReportWarn("Decision model problems: " + strings.Join(msg.problems, "; "))
		}
	case decisionDiscoverMsg:
		if msg.err != nil {
			return p, util.ReportError(fmt.Errorf("discover decision models: %w", msg.err))
		}
		setDecisionModels(msg.ids)
		setDecisionDiscovery(msg.status, msg.suggestions)
		p.settings.SetSections(buildSections(p.app))
		p.settings.SetSize(p.width, p.height)
		return p, util.ReportInfo(fmt.Sprintf("Found %d decision model(s)", len(msg.ids)))
	case decisionPullMsg:
		if msg.err != nil {
			return p, util.ReportError(fmt.Errorf("pull %s: %w", msg.model, msg.err))
		}
		return p, tea.Batch(util.ReportInfo("Pulled "+msg.model), discoverDecisionModels())
	case configExternalChangeMsg:
		// Config changed from outside TUI (file or Web-UI): rebuild sections and
		// re-arm the listener command so we keep receiving future events.
		p.settings.SetSections(buildSections(p.app))
		p.settings.SetSize(p.width, p.height)
		var rearm tea.Cmd
		if p.configChangeCh != nil {
			rearm = waitForConfigChange(p.configChangeCh)
		}
		return p, tea.Batch(rearm, checkPersonaRouterHealth())
	}

	// Forward ALL events to catalog dialog when active (keys, ticks, search results, blinks)
	if p.catalogDialog != nil {
		updated, cmd := p.catalogDialog.Update(msg)
		d := updated.(dialog.SkillsCatalogDialog)
		p.catalogDialog = &d
		// For key messages, the dialog is the sole handler — block settings component
		if _, ok := msg.(tea.KeyMsg); ok {
			return p, cmd
		}
		// For non-key messages (ticks, search results, blink), also forward to settings
		settingsUpdated, settingsCmd := p.settings.Update(msg)
		p.settings = settingsUpdated.(settings.SettingsCmp)
		return p, tea.Batch(cmd, settingsCmd)
	}

	// Forward ALL events to add-provider dialog when active (sole handler for key events)
	if p.addProviderDialog != nil {
		updated, cmd := p.addProviderDialog.Update(msg)
		p.addProviderDialog = updated.(dialog.AddProviderDialog)
		if _, ok := msg.(tea.KeyMsg); ok {
			return p, cmd
		}
		settingsUpdated, settingsCmd := p.settings.Update(msg)
		p.settings = settingsUpdated.(settings.SettingsCmp)
		return p, tea.Batch(cmd, settingsCmd)
	}

	if p.addMCPServerDialog != nil {
		updated, cmd := p.addMCPServerDialog.Update(msg)
		p.addMCPServerDialog = updated.(dialog.AddMCPServerDialog)
		if _, ok := msg.(tea.KeyMsg); ok {
			return p, cmd
		}
		settingsUpdated, settingsCmd := p.settings.Update(msg)
		p.settings = settingsUpdated.(settings.SettingsCmp)
		return p, tea.Batch(cmd, settingsCmd)
	}

	if p.modelDialog != nil {
		updated, cmd := p.modelDialog.Update(msg)
		p.modelDialog = updated.(dialog.ModelDialog)
		if _, ok := msg.(tea.KeyMsg); ok {
			return p, cmd
		}
		settingsUpdated, settingsCmd := p.settings.Update(msg)
		p.settings = settingsUpdated.(settings.SettingsCmp)
		return p, tea.Batch(cmd, settingsCmd)
	}

	updated, cmd := p.settings.Update(msg)
	p.settings = updated.(settings.SettingsCmp)
	return p, cmd
}

func (p *settingsPage) View() string {
	base := p.settings.View()
	// The banner sits above the sections, so the reason the page looks
	// simplified is stated once instead of being inferred from missing rows.
	if banner := managedBanner(p.app, p.width); banner != "" {
		base = lipgloss.JoinVertical(lipgloss.Left, banner, base)
	}
	if p.catalogDialog != nil {
		overlay := p.catalogDialog.View()
		x := (p.width - dialog.DialogDialogWidth) / 2
		y := (p.height - dialog.DialogDialogHeight) / 2
		if x < 0 {
			x = 0
		}
		if y < 0 {
			y = 0
		}
		return layout.PlaceOverlay(x, y, overlay, base, true)
	}
	if p.addProviderDialog != nil {
		overlay := p.addProviderDialog.(tea.Model).View()
		overlayW := dialog.AddProviderDialogWidth
		overlayH := lipgloss.Height(overlay)
		x := (p.width - overlayW) / 2
		y := (p.height - overlayH) / 2
		if x < 0 {
			x = 0
		}
		if y < 0 {
			y = 0
		}
		return layout.PlaceOverlay(x, y, overlay, base, true)
	}
	if p.addMCPServerDialog != nil {
		overlay := p.addMCPServerDialog.(tea.Model).View()
		overlayW := dialog.AddMCPServerDialogWidth
		overlayH := lipgloss.Height(overlay)
		x := (p.width - overlayW) / 2
		y := (p.height - overlayH) / 2
		if x < 0 {
			x = 0
		}
		if y < 0 {
			y = 0
		}
		return layout.PlaceOverlay(x, y, overlay, base, true)
	}
	if p.modelDialog != nil {
		overlay := p.modelDialog.View()
		overlayW := lipgloss.Width(overlay)
		overlayH := lipgloss.Height(overlay)
		x := (p.width - overlayW) / 2
		y := (p.height - overlayH) / 2
		if x < 0 {
			x = 0
		}
		if y < 0 {
			y = 0
		}
		return layout.PlaceOverlay(x, y, overlay, base, true)
	}
	return base
}

func (p *settingsPage) SetSize(width, height int) tea.Cmd {
	p.width = width
	p.height = height
	// The sections give up the rows the policy banner takes, so the page still
	// fits the terminal when one is shown.
	if banner := managedBanner(p.app, width); banner != "" {
		height = max(1, height-lipgloss.Height(banner))
	}
	p.settings.SetSize(width, height)
	return nil
}

func (p *settingsPage) GetSize() (int, int) {
	return p.width, p.height
}

// HasActiveModal reports whether the settings page currently has an active modal dialog.
func (p *settingsPage) HasActiveModal() bool {
	return p.catalogDialog != nil || p.addProviderDialog != nil || p.addMCPServerDialog != nil || p.modelDialog != nil
}

// ClearModals closes any open modal dialogs on the settings page.
func (p *settingsPage) ClearModals() {
	p.catalogDialog = nil
	p.addProviderDialog = nil
	p.addMCPServerDialog = nil
	p.modelDialog = nil
	p.modelDialogField = nil
	p.modelDialogSection = ""
}

func (p *settingsPage) openAddProviderDialog() tea.Cmd {
	d := dialog.NewAddProviderDialog(p.width, p.height)
	p.addProviderDialog = d
	return d.Init()
}

func (p *settingsPage) openAddMCPServerDialog() tea.Cmd {
	d := dialog.NewAddMCPServerDialog(p.width, p.height)
	p.addMCPServerDialog = d
	return d.Init()
}

func NewSettingsPage(app *pandoapp.App) tea.Model {
	cmp := settings.NewSettingsCmp()
	cmp.SetSections(buildSections(app))
	return &settingsPage{
		app:      app,
		settings: cmp,
	}
}

func (p *settingsPage) openModelFieldDialog(msg settings.OpenModelFieldDialogMsg) tea.Cmd {
	modelOptions := make([]dialog.ModelDialogOption, 0, len(msg.Field.Options))
	for _, option := range msg.Field.Options {
		provider := models.SupportedModels()[models.ModelID(option)].Provider
		modelOptions = append(modelOptions, dialog.ModelDialogOption{
			ID:       models.ModelID(option),
			Name:     option,
			Provider: provider,
		})
	}
	p.modelDialog = dialog.NewCustomModelDialogCmp(msg.Field.ModelDialogTitle, models.ModelID(msg.Field.Value), modelOptions, func(model models.Model) tea.Msg {
		return dialog.ModelDialogSelectionMsg{Selected: dialog.ModelDialogOption{ID: model.ID, Name: model.Name, Provider: model.Provider}}
	})
	p.modelDialogField = &msg.Field
	p.modelDialogSection = msg.SectionTitle
	return p.modelDialog.Init()
}

func (p *settingsPage) saveField(msg settings.SaveFieldMsg) tea.Cmd {
	if err := persistSetting(p.app, msg.Field); err != nil {
		return util.ReportError(err)
	}
	if strings.HasPrefix(msg.Field.Key, "sandbox.") {
		// The chat sidebar and footer badges cache the status briefly.
		chat.InvalidateSandboxStatus()
	}
	if strings.HasPrefix(msg.Field.Key, "mcpServers.") {
		agent.ResetMcpToolsCache()
		p.refreshMCPServer(mcpServerNameFromFieldKey(msg.Field.Key))
	}

	p.settings.SetSections(buildSections(p.app))
	p.settings.SetSize(p.width, p.height)
	p.settings.SetActiveField(msg.SectionTitle, savedFieldKey(msg.Field))

	cmds := []tea.Cmd{util.ReportInfo("Setting saved: " + fieldDisplayLabel(msg.Field))}
	// Live-apply settings that other pages render from, so the change is visible
	// immediately without a restart.
	if msg.Field.Key == "tui.showHiddenFiles" {
		if show, err := parseBoolValue(msg.Field.Value); err == nil {
			cmds = append(cmds, util.CmdHandler(filetree.SetShowHiddenMsg{ShowHidden: show}))
		}
	}
	if msg.Field.Key == "tui.chatSidebar" || msg.Field.Key == "tui.chatSidebarMinWidth" {
		cmds = append(cmds, util.CmdHandler(chat.ChatSidebarConfigChangedMsg{}))
	}
	return tea.Batch(cmds...)
}

// handleModelAutoAction runs the Auto mode section actions (add/delete/move route).
func (p *settingsPage) handleModelAutoAction(key string) tea.Cmd {
	rebuild := func(info string, err error) tea.Cmd {
		p.settings.SetSections(buildSections(p.app))
		p.settings.SetSize(p.width, p.height)
		if err != nil {
			return util.ReportError(err)
		}
		return util.ReportInfo(info)
	}
	switch {
	case key == "action:model_auto_add_route":
		return rebuild("Route added", addModelAutoRoute())
	case strings.HasPrefix(key, "action:model_auto_delete_route:"):
		idx, err := strconv.Atoi(strings.TrimPrefix(key, "action:model_auto_delete_route:"))
		if err != nil {
			return util.ReportError(err)
		}
		return rebuild("Route deleted", deleteModelAutoRoute(idx))
	case strings.HasPrefix(key, "action:model_auto_move_route:"):
		parts := strings.Split(strings.TrimPrefix(key, "action:model_auto_move_route:"), ":")
		if len(parts) != 2 {
			return util.ReportError(fmt.Errorf("unsupported action %q", key))
		}
		idx, err1 := strconv.Atoi(parts[0])
		delta, err2 := strconv.Atoi(parts[1])
		if err1 != nil || err2 != nil {
			return util.ReportError(fmt.Errorf("unsupported action %q", key))
		}
		return rebuild("Route moved", moveModelAutoRoute(idx, delta))
	}
	return util.ReportError(fmt.Errorf("unsupported action %q", key))
}

// handleDecisionModelAction runs the Decision model section actions (clear key,
// test connection, discover and pull models).
func (p *settingsPage) handleDecisionModelAction(key string) tea.Cmd {
	switch {
	case strings.HasPrefix(key, "action:decision_model_pull:"):
		return pullDecisionModel(strings.TrimPrefix(key, "action:decision_model_pull:"))
	case key == "action:decision_model_toggle_show_all":
		decisionMu.Lock()
		decisionShowAll = !decisionShowAll
		decisionMu.Unlock()
		return discoverDecisionModels()
	case key == "action:decision_model_clear_key":
		err := config.ClearDecisionModelAPIKey()
		p.settings.SetSections(buildSections(p.app))
		p.settings.SetSize(p.width, p.height)
		if err != nil {
			return util.ReportError(err)
		}
		return util.ReportInfo("Decision model API key cleared")
	case key == "action:decision_model_test":
		return testDecisionConnection()
	case key == "action:decision_model_discover":
		return discoverDecisionModels()
	}
	return util.ReportError(fmt.Errorf("unsupported action %q", key))
}

func (p *settingsPage) deleteMCPServer(name string) tea.Cmd {
	name = strings.TrimSpace(name)
	if name == "" {
		return util.ReportError(fmt.Errorf("MCP server name cannot be empty"))
	}
	if err := config.DeleteMCPServer(name); err != nil {
		return util.ReportError(err)
	}
	agent.ResetMcpToolsCache()
	if p.app != nil {
		p.app.RefreshAgentTools()
	}
	if p.app != nil && p.app.MCPGateway != nil {
		if err := p.app.MCPGateway.DeleteServerData(context.Background(), name); err != nil {
			return util.ReportError(err)
		}
	}

	p.settings.SetSections(buildSections(p.app))
	p.settings.SetSize(p.width, p.height)
	return util.ReportInfo("MCP server deleted: " + name)
}

// loginMCPServer starts the interactive OAuth 2.1 authorization flow for an
// MCP server configured with Auth.Type == "oauth". It gives
// immediate feedback: an immediate "opening browser" message via
// tea.Batch so the user gets feedback before the (blocking) flow completes,
// reusing mcpauth.Login for the whole authorization-code + PKCE + local
// callback dance rather than reimplementing it here. The result is reported
// through providerAccountActionMsg, which already knows to rebuild sections
// (refreshing the auth status line) regardless of which settings sub-area
// triggered it.
func (p *settingsPage) loginMCPServer(name string) tea.Cmd {
	name = strings.TrimSpace(name)
	if name == "" {
		return func() tea.Msg {
			return providerAccountActionMsg{err: fmt.Errorf("MCP server name cannot be empty")}
		}
	}
	srv, ok := config.Get().MCPServers[name]
	if !ok {
		return func() tea.Msg {
			return providerAccountActionMsg{err: fmt.Errorf("MCP server %q not found", name)}
		}
	}
	if !srv.Auth.IsOAuth() {
		return func() tea.Msg {
			return providerAccountActionMsg{err: fmt.Errorf("MCP server %q auth type is not oauth; nothing to log in to", name)}
		}
	}

	return tea.Batch(
		func() tea.Msg {
			return providerAccountActionMsg{info: fmt.Sprintf("Opening browser to authorize MCP server %q... check the logs if it does not open automatically.", name)}
		},
		func() tea.Msg {
			prompt := mcpauth.LoginPrompt{
				OnAuthorizationURL: func(u string) {
					logging.Info("MCP OAuth authorization URL", "server", name, "url", u)
				},
				OpenBrowser: true,
				OnBrowserError: func(err error) {
					logging.Warn("MCP OAuth: failed to open browser automatically", "server", name, "error", err)
				},
			}
			if err := mcpauth.Default().Login(context.Background(), name, srv, prompt); err != nil {
				return providerAccountActionMsg{err: fmt.Errorf("MCP login for %q failed: %w", name, err)}
			}
			return providerAccountActionMsg{info: fmt.Sprintf("Successfully authorized MCP server %q.", name)}
		},
	)
}

// logoutMCPServer removes stored OAuth tokens and client registration for an
// MCP server.
func (p *settingsPage) logoutMCPServer(name string) tea.Cmd {
	name = strings.TrimSpace(name)
	if name == "" {
		return func() tea.Msg {
			return providerAccountActionMsg{err: fmt.Errorf("MCP server name cannot be empty")}
		}
	}
	return func() tea.Msg {
		if err := mcpauth.Default().Logout(name); err != nil {
			return providerAccountActionMsg{err: fmt.Errorf("MCP logout for %q failed: %w", name, err)}
		}
		return providerAccountActionMsg{info: fmt.Sprintf("Logged out of MCP server %q.", name)}
	}
}

func (p *settingsPage) deleteProviderAccount(id string) tea.Cmd {
	id = strings.TrimSpace(id)
	if id == "" {
		return util.ReportError(fmt.Errorf("provider account ID cannot be empty"))
	}
	if err := config.DeleteProviderAccount(id); err != nil {
		return util.ReportError(err)
	}
	p.settings.SetSections(buildSections(p.app))
	p.settings.SetSize(p.width, p.height)
	return util.ReportInfo("Provider account deleted: " + id)
}

func (p *settingsPage) loginProviderAccount(id string) tea.Cmd {
	id = strings.TrimSpace(id)
	if id == "" {
		return func() tea.Msg {
			return providerAccountActionMsg{err: fmt.Errorf("provider account ID cannot be empty")}
		}
	}
	acc, ok := config.GetProviderAccount(id)
	if !ok {
		return func() tea.Msg {
			return providerAccountActionMsg{err: fmt.Errorf("provider account %q not found", id)}
		}
	}
	if acc.Type == models.ProviderCopilot {
		return util.CmdHandler(dialog.StartCopilotLoginMsg{})
	}
	return func() tea.Msg {
		return providerAccountActionMsg{err: fmt.Errorf("provider account %q does not support login", id)}
	}
}

func providerAccountStatus(acc config.ProviderAccount) string {
	if acc.Disabled {
		return "disabled"
	}
	return "configured"
}

// testEmbeddingConnection creates a fresh embedder from current config and runs a test query.
// embType must be "document" or "code".
func (p *settingsPage) testEmbeddingConnection(embType string) tea.Cmd {
	return func() tea.Msg {
		cfg := config.Get()
		if cfg == nil {
			return embeddingTestResultMsg{embType: embType, err: fmt.Errorf("configuration not loaded")}
		}
		rem := cfg.Remembrances

		var provider, model, customAPIKey, customBaseURL string
		if embType == "document" || (embType == "code" && rem.UseSameModel) {
			provider = rem.DocumentEmbeddingProvider
			model = rem.DocumentEmbeddingModel
			customAPIKey = rem.DocumentEmbeddingAPIKey
			customBaseURL = rem.DocumentEmbeddingBaseURL
		} else {
			provider = rem.CodeEmbeddingProvider
			model = rem.CodeEmbeddingModel
			customAPIKey = rem.CodeEmbeddingAPIKey
			customBaseURL = rem.CodeEmbeddingBaseURL
		}

		provider = strings.ToLower(strings.TrimSpace(provider))
		model = strings.TrimSpace(model)

		result := embeddingTestResultMsg{embType: embType, provider: provider, model: model}
		if provider == "" {
			result.err = fmt.Errorf("provider not configured")
			return result
		}
		if model == "" {
			result.err = fmt.Errorf("model not configured")
			return result
		}

		var apiKey, baseURL string
		if provider == "openai-compatible" {
			apiKey = customAPIKey
			baseURL = customBaseURL
		} else {
			apiKey, baseURL = remembrancesProviderCredentials(cfg, provider)
			if provider == "ollama" && strings.TrimSpace(customBaseURL) != "" {
				baseURL = models.ResolveOllamaRawBaseURL(strings.TrimSpace(customBaseURL))
			}
		}
		result.baseURL = baseURL

		emb, err := embeddings.NewEmbedder(provider, model, apiKey, baseURL)
		if err != nil {
			result.err = fmt.Errorf("failed to create embedder: %w", err)
			return result
		}

		start := time.Now()
		vec, err := emb.EmbedQuery(context.Background(), "test connection")
		result.latencyMS = time.Since(start).Milliseconds()
		if err != nil {
			result.err = err
			return result
		}

		result.ok = true
		result.dimension = len(vec)
		return result
	}
}

// indexWorkingDirectory starts a code indexing job for the current working directory.
// copyTelemetryDebugID copies the grouped debug id ("1234-5678-9012-3456") to
// the clipboard — the same format shown next to the toggle, so what the user
// copies matches what they see and can dictate into a support issue.
func (p *settingsPage) copyTelemetryDebugID() tea.Cmd {
	cfg := config.Get()
	if cfg == nil || strings.TrimSpace(cfg.Telemetry.DebugID) == "" {
		return util.ReportError(fmt.Errorf("no debug ID yet: enable remote telemetry first"))
	}
	if !util.CopyToClipboard(config.TelemetryDebugIDDisplay()) {
		return util.ReportError(fmt.Errorf("failed to copy the debug ID"))
	}
	return util.ReportInfo("Debug ID copied to clipboard")
}

// regenerateTelemetryID issues a fresh debug id independent of whether
// telemetry is currently enabled — a user may want one ready before
// re-enabling — then rebuilds the section so the new id shows immediately
// regardless of whether the config-bus event for the write also triggers one.
//
// Gated on "a debug id already exists", not telemetry.Available(): the two
// are independent questions (a build could carry no token yet still have a
// leftover id from before, or vice versa), and this is the behavior the API
// side (handlers_settings.go's handlePutSettings) already uses — code
// review flagged the two surfaces as inconsistent (the TUI previously
// refused regenerate whenever the build was unavailable, even with an id
// already present) and asked for one consistent rule across both.
func (p *settingsPage) regenerateTelemetryID() tea.Cmd {
	if cfg := config.Get(); cfg == nil || cfg.Telemetry.DebugID == "" {
		return util.ReportError(fmt.Errorf("no debug ID yet: enable remote telemetry first"))
	}
	if _, err := config.RegenerateTelemetryID(); err != nil {
		return util.ReportError(err)
	}
	p.settings.SetSections(buildSections(p.app))
	p.settings.SetSize(p.width, p.height)
	return util.ReportInfo("Debug ID regenerated")
}

func (p *settingsPage) indexWorkingDirectory() tea.Cmd {
	return func() tea.Msg {
		if p.app == nil || p.app.Remembrances == nil || p.app.Remembrances.Code == nil {
			return codeIndexStartedMsg{err: fmt.Errorf("remembrances code indexer not initialized")}
		}
		cwd := config.WorkingDirectory()
		projectID := sanitizeTUIProjectID(cwd)
		if resolvedID, resolveErr := p.app.Remembrances.Code.ResolveProjectID(context.Background(), projectID, cwd); resolveErr == nil {
			projectID = resolvedID
		}
		jobID, err := p.app.Remembrances.Code.IndexProject(context.Background(), projectID, cwd, nil)
		return codeIndexStartedMsg{projectID: projectID, jobID: jobID, err: err}
	}
}

// sanitizeTUIProjectID converts an absolute path into a safe project identifier.
func sanitizeTUIProjectID(path string) string {
	clean := strings.TrimRight(path, "/\\")
	if idx := strings.LastIndexAny(clean, "/\\"); idx >= 0 {
		clean = clean[idx+1:]
	}
	if clean == "" {
		clean = "project"
	}
	out := make([]byte, 0, len(clean))
	for _, b := range []byte(clean) {
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_' {
			out = append(out, b)
		} else {
			out = append(out, '-')
		}
	}
	return string(out)
}

func (p *settingsPage) openCatalogDialog() tea.Cmd {
	baseURL := "https://skills.sh"
	if cfg := config.Get(); cfg != nil && cfg.SkillsCatalog.BaseURL != "" {
		baseURL = cfg.SkillsCatalog.BaseURL
	}
	client := catalog.NewClient(baseURL)
	d := dialog.NewSkillsCatalogDialog(dialog.DialogDialogWidth, dialog.DialogDialogHeight, client)
	p.catalogDialog = &d
	return p.catalogDialog.Init()
}

func (p *settingsPage) installSkill(msg dialog.InstallSkillMsg) tea.Cmd {
	skill := msg.Skill
	global := msg.Global
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, err := catalog.Install(ctx, skillCatalogClient(), catalog.InstallRequest{
			Name: skill.Name, Source: skill.Source, SkillID: skill.SkillID, Project: !global,
		})
		if err != nil {
			return dialog.SkillInstalledMsg{SkillName: skill.Name, Err: err}
		}
		targetDir := res.Dir
		return dialog.SkillInstalledMsg{SkillName: skill.Name, InstallDir: targetDir}
	}
}

func (p *settingsPage) uninstallSkill(name string) tea.Cmd {
	return func() tea.Msg {
		dirs := []string{
			catalog.ResolveSkillsDir(false),
			catalog.ResolveSkillsDir(true),
		}
		for _, dir := range dirs {
			if catalog.IsSkillInstalled(name, dir) {
				err := catalog.UninstallSkill(name, dir)
				if err == nil {
					_ = catalog.RemoveLockEntry(dir, name)
				}
				return skillUninstalledMsg{skillName: name, err: err}
			}
		}
		return skillUninstalledMsg{skillName: name, err: fmt.Errorf("skill %q not found in any skills directory", name)}
	}
}

func (p *settingsPage) updateSkill(name string) tea.Cmd {
	return func() tea.Msg {
		dirs := []string{
			catalog.ResolveSkillsDir(false),
			catalog.ResolveSkillsDir(true),
		}
		for _, dir := range dirs {
			lock, err := catalog.ReadLock(dir)
			if err != nil || lock == nil {
				continue
			}
			entry, ok := lock.Skills[name]
			if !ok {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_, err = catalog.Install(ctx, skillCatalogClient(), catalog.InstallRequest{
				Name: name, Source: entry.Source, SkillID: entry.SkillID,
				Project: entry.Scope == "project", Replace: true,
			})
			return skillUpdatedMsg{skillName: name, err: err}
		}
		return skillUpdatedMsg{skillName: name, err: fmt.Errorf("skill %q not found in catalog lock", name)}
	}
}

func (p *settingsPage) addLSPPreset(presetName string) tea.Cmd {
	return func() tea.Msg {
		preset, ok := config.LSPPresetByName(presetName)
		if !ok {
			return lspPresetAddedMsg{presetName: presetName, err: fmt.Errorf("unknown LSP preset %q", presetName)}
		}
		err := config.UpdateLSP(preset.Name, preset.Config)
		return lspPresetAddedMsg{presetName: presetName, err: err}
	}
}

func buildSections(app *pandoapp.App) []settings.Section {
	cfg := config.Get()
	if cfg == nil {
		return nil
	}

	sections := []settings.Section{
		withGroup(buildGeneralSection(cfg), ""),
		withGroup(buildAppearanceSection(cfg), ""),
		withGroup(buildProviderAccountsSection(cfg), ""),
		withGroup(buildAgentsSection(cfg), ""),
		withGroup(buildPersonaAutoSelectSection(cfg), ""),
		withGroup(buildModelAutoModeSection(cfg), ""),
		withGroup(buildDecisionModelSection(cfg), ""),
		withGroup(buildMCPServersSection(cfg, uiPolicy(app)), ""),
		withGroup(buildMCPGatewaySection(cfg), ""),
		withGroup(buildLSPSection(app, cfg), ""),
		withGroup(buildInternalToolsSection(cfg), ""),
		withGroup(buildContainerRuntimeSection(cfg), ""),
		withGroup(buildSandboxSection(cfg), ""),
		withGroup(buildBashSection(cfg), ""),
		withGroup(buildTokenOptimizationSection(cfg), ""),
		withGroup(buildSkillsSection(app, cfg), ""),
		withGroup(buildSkillsCatalogSection(cfg), ""),
		withGroup(buildLuaSection(cfg), ""),
		withGroup(buildEvaluatorSection(cfg), ""),

		withGroup(buildMesnadaSection(app, cfg), "Services"),
		withGroup(buildRemembrancesSection(app, cfg), "Services"),
		withGroup(buildSnapshotsSection(cfg), "Services"),
		withGroup(buildServerSection(cfg), "Services"),
		withGroup(buildWebUIAccessSection(cfg), "Services"),
		withGroup(buildOpenLitSection(cfg), "Services"),
	}
	modes, def := extensions.Modes(context.Background())
	return applyFieldPolicy(app, applyOperatingModes(cfg, sections, modes, def))
}

// operatingModeKey is the settings key of the default operating mode row.
const operatingModeKey = "modes.default"

// applyOperatingModes offers the default operating mode, by name, in General
// and takes the coder model row out of Agents while an extension offers modes
// (MD-3, MD-8): the person picks a mode, never a model. With no modes on offer
// the sections are returned untouched, so a plain Pando keeps the model row.
func applyOperatingModes(cfg *config.Config, sections []settings.Section, modes []extension.Mode, def string) []settings.Section {
	if len(modes) == 0 {
		return sections
	}
	cur := strings.TrimSpace(cfg.Modes.Default)
	if cur == "" {
		cur = def
	}
	labels := make([]string, 0, len(modes))
	value := modes[0].Label
	for _, m := range modes {
		labels = append(labels, m.Label)
		if m.ID == cur {
			value = m.Label
		}
	}
	row := settings.Field{Label: "Default operating mode", Key: operatingModeKey, Value: value, Type: settings.FieldSelect, Options: labels}
	coderModel := fmt.Sprintf("agents.%s.model", config.AgentCoder)
	for i := range sections {
		switch sections[i].Title {
		case "General":
			fields := append([]settings.Field(nil), sections[i].Fields...)
			at := 0
			if len(fields) > 0 && fields[0].Type == settings.FieldHeader {
				at = 1
			}
			fields = append(fields[:at], append([]settings.Field{row}, fields[at:]...)...)
			sections[i].Fields = fields
		case "Agents":
			kept := make([]settings.Field, 0, len(sections[i].Fields))
			for _, f := range sections[i].Fields {
				if f.Key != coderModel {
					kept = append(kept, f)
				}
			}
			sections[i].Fields = kept
		}
	}
	return sections
}

// saveOperatingMode stores the user's default operating mode; the field holds
// the mode's name, which is mapped back to its id.
func saveOperatingMode(field settings.Field) error {
	modes, _ := extensions.Modes(context.Background())
	for _, m := range modes {
		if m.Label == field.Value {
			return config.SetModesDefault(m.ID)
		}
	}
	return fmt.Errorf("unknown operating mode %q", field.Value)
}

// applyFieldPolicy stamps the assembled sections with everything the host
// knows about what may be shown and edited: the keys an extension has locked,
// and the sections a UI policy hides or renders read-only.
//
// It runs once over the assembled sections rather than inside each builder,
// for the same reason enforcement lives in one funnel rather than in fifty
// mutators: a builder added later is covered without being told to be. Both
// inputs are read here, at rebuild time, so a lock or a policy that appears or
// disappears while Pando runs is reflected on the next config event.
//
// A hidden field is dropped, and a section left with no fields goes with it. A
// read-only field is marked exactly as a locked one, since the page has one
// notion of "not yours to change" and the write path refuses both.
func applyFieldPolicy(app *pandoapp.App, sections []settings.Section) []settings.Section {
	policy := uiPolicy(app)
	locked := len(config.LockedKeys()) > 0
	if !locked && policy.Empty() {
		return sections
	}

	kept := sections[:0]
	for i := range sections {
		section := sections[i]
		fields := make([]settings.Field, 0, len(section.Fields))
		for _, field := range section.Fields {
			if field.Key != "" && policy.IsHidden(field.Key) {
				continue
			}
			if field.Key != "" {
				// config.IsKeyLocked already covers the policy's paths: the
				// host feeds them to the same lock check, so what is drawn as
				// managed and what the write path refuses cannot disagree.
				field.Locked = config.IsKeyLocked(field.Key)
				if sandboxFieldConfigPath(field.Key) != "" {
					// Sandbox rows show inverted toggles over the stored
					// Disabled flags; lock them by their real config path.
					field.Locked = field.Locked || sandboxFieldLocked(field.Key)
				}
				if field.Locked && policy.IsReadOnly(field.Key) {
					field.ManagedNote = policy.ReadOnlyLabel
				}
			}
			fields = append(fields, field)
		}
		fields = pruneOrphanHeaders(fields)
		if !hasFocusableField(fields) && len(section.Fields) > 0 {
			continue
		}
		section.Fields = fields
		kept = append(kept, section)
	}
	return kept
}

func hasFocusableField(fields []settings.Field) bool {
	for _, field := range fields {
		if field.Focusable() {
			return true
		}
	}
	return false
}

func pruneOrphanHeaders(fields []settings.Field) []settings.Field {
	if len(fields) == 0 {
		return nil
	}

	pruned := make([]settings.Field, 0, len(fields))
	for i := 0; i < len(fields); {
		if fields[i].Type != settings.FieldHeader {
			pruned = append(pruned, fields[i])
			i++
			continue
		}

		end := i + 1
		hasFocusable := false
		for end < len(fields) && fields[end].Type != settings.FieldHeader {
			if fields[end].Focusable() {
				hasFocusable = true
			}
			end++
		}
		if hasFocusable {
			pruned = append(pruned, fields[i:end]...)
		}
		i = end
	}
	return pruned
}

// uiPolicy reads the current UI policy through the app. The app wires it at
// start-up and a page built without one (tests, an embedded surface) simply
// gets the empty policy, which is how an unextended Pando behaves.
func uiPolicy(app *pandoapp.App) extensions.UIPolicy {
	if app == nil || app.UIPolicy == nil {
		return extensions.UIPolicy{}
	}
	return app.UIPolicy(context.Background())
}

// managedBanner renders the UI policy banner shown above the settings, or ""
// when no extension asked for one. The link is appended as a plain URL: a
// terminal cannot be relied on to make it clickable, and a user who can see it
// can copy it.
func managedBanner(app *pandoapp.App, width int) string {
	policy := uiPolicy(app)
	text := strings.TrimSpace(policy.Banner.Text)
	link := strings.TrimSpace(policy.Banner.Link)
	if text == "" && link == "" {
		return ""
	}
	switch {
	case text == "":
		text = link
	case link != "":
		text = text + "  " + link
	}

	t := theme.CurrentTheme()
	return styles.BaseStyle().
		Width(max(1, width)).
		Foreground(t.TextEmphasized()).
		Background(t.BackgroundSecondary()).
		Padding(0, 1).
		Render(text)
}

func currentTUITheme(cfg *config.Config) string {
	currentTheme := strings.TrimSpace(cfg.TUI.Theme)
	if currentTheme == "" {
		currentTheme = theme.CurrentThemeName()
	}
	return currentTheme
}

func buildAppearanceSection(cfg *config.Config) settings.Section {
	currentTheme := currentTUITheme(cfg)
	return settings.Section{
		Title: "Appearance",
		Fields: []settings.Field{{
			Label:   "Theme",
			Key:     "tui.theme",
			Value:   currentTheme,
			Type:    settings.FieldSelect,
			Options: ensureOption(theme.AvailableThemes(), currentTheme),
		}},
	}
}

func buildGeneralSection(cfg *config.Config) settings.Section {
	telemetryAvailable := telemetry.Available()
	telemetryEnabled := cfg.Telemetry.Enabled
	telemetryDebugID := strings.TrimSpace(cfg.Telemetry.DebugID)
	debugIDDisplay := config.TelemetryDebugIDDisplay()
	if debugIDDisplay == "" {
		debugIDDisplay = "—"
	}
	telemetryMinLevel := strings.TrimSpace(cfg.Telemetry.MinLevel)
	if telemetryMinLevel == "" {
		telemetryMinLevel = config.TelemetryLevelInfo
	}
	telemetryEnabledHint := "Sends logs, crashes and version info tagged with an anonymous debug ID " +
		"to help diagnose problems. Secrets are redacted before anything is sent. Off by default."
	if !telemetryAvailable {
		telemetryEnabledHint = "Not available in this build."
	}

	return settings.Section{
		Title: "General",
		Fields: []settings.Field{
			headerField("general.header.interface", "Interface"),
			{
				Label: "Show Hidden Files",
				Key:   "tui.showHiddenFiles",
				Value: boolString(cfg.TUI.ShowHiddenFiles),
				Type:  settings.FieldToggle,
			},
			{
				Label: "Nerd Font Icons",
				Key:   "tui.nerdFonts",
				Value: boolString(cfg.NerdFontsEnabled()),
				Type:  settings.FieldToggle,
			},
			{
				Label:   "Chat Info Sidebar",
				Key:     "tui.chatSidebar",
				Value:   chatSidebarValue(cfg.TUI.ChatSidebar),
				Type:    settings.FieldSelect,
				Options: []string{"auto", "off"},
			},
			{
				Label: "Chat Sidebar Min Width",
				Key:   "tui.chatSidebarMinWidth",
				Value: intString(cfg.TUI.ChatSidebarMinWidth, 120),
				Type:  settings.FieldText,
			},
			headerField("general.header.automation", "Automation"),
			{
				Label: "AutoCompact",
				Key:   "autoCompact",
				Value: boolString(cfg.AutoCompact),
				Type:  settings.FieldToggle,
			},
			{
				Label:   "Context Strategy",
				Key:     "contextStrategy",
				Value:   config.ResolveContextStrategy(cfg.ContextStrategy, config.Agent{}),
				Type:    settings.FieldSelect,
				Options: []string{config.ContextStrategyCompact, config.ContextStrategyRecall, config.ContextStrategyHybrid},
				Hint:    "compact: LLM summary replaces older messages (default). recall (experimental): deterministic checkpoint + recent messages verbatim; older details via session_history. hybrid: short LLM summary + checkpoint. Per-agent overrides (agents.<name>.contextStrategy) still win.",
			},
			{
				Label: "Context Budget (tokens)",
				Key:   "contextBudgetTokens",
				Value: strconv.FormatInt(config.ResolveContextBudgetTokens(cfg.ContextBudgetTokens, config.Agent{}), 10),
				Type:  settings.FieldText,
				Hint:  "Absolute working-context cap: compaction fires at min(85% of the window, this). Default 200000; 0 = no cap (window fraction only).",
			},
			{
				Label: "Clear Old Tool Results",
				Key:   "toolResultClearing",
				Value: boolString(config.ResolveToolResultClearing(cfg.ToolResultClearing, config.Agent{})),
				Type:  settings.FieldToggle,
				Hint:  "Replace old large tool results in requests with a recovery placeholder (session_history / cache_read) before compaction is needed. Stored messages are not changed.",
			},
			{
				Label: "LLM Prompt Cache",
				Key:   "llmCache.enabled",
				Value: boolString(cfg.LLMCache.Enabled),
				Type:  settings.FieldToggle,
			},
			{
				Label: "Model Catalog (models.dev)",
				Key:   "modelsDev.enabled",
				Value: boolString(cfg.ModelsDev.Enabled),
				Type:  settings.FieldToggle,
			},
			{
				Label: "Auto-Approve Tool Changes",
				Key:   "permissions.autoApproveTools",
				Value: boolString(cfg.Permissions.AutoApproveTools),
				Type:  settings.FieldToggle,
			},
			{
				Label: "Tool Discovery",
				Key:   "toolDiscovery.enabled",
				Value: boolString(cfg.ToolDiscovery.Enabled),
				Type:  settings.FieldToggle,
			},
			{
				Label:   "Tool Discovery Mode",
				Key:     "toolDiscovery.mode",
				Value:   toolDiscoveryModeValue(cfg.ToolDiscovery.Mode),
				Type:    settings.FieldSelect,
				Options: []string{"auto", "always", "off"},
			},
			{
				Label: "Max Direct Tools",
				Key:   "toolDiscovery.maxDirectTools",
				Value: intString(cfg.ToolDiscovery.MaxDirectTools, 64),
				Type:  settings.FieldText,
			},
			{
				Label: "Tool Search Limit",
				Key:   "toolDiscovery.searchLimit",
				Value: intString(cfg.ToolDiscovery.SearchLimit, 8),
				Type:  settings.FieldText,
			},
			headerField("general.header.diagnostics", "Diagnostics"),
			{
				Label: "Debug",
				Key:   "debug",
				Value: boolString(cfg.Debug),
				Type:  settings.FieldToggle,
			},
			{
				Label:    "Remote Telemetry",
				Key:      "telemetry.enabled",
				Value:    boolString(telemetryEnabled),
				Type:     settings.FieldToggle,
				Disabled: !telemetryAvailable,
				Hint:     telemetryEnabledHint,
			},
			{
				Label:    "Debug ID",
				Key:      "telemetry.debug_id",
				Value:    debugIDDisplay,
				Type:     settings.FieldText,
				ReadOnly: true,
				Hint:     "Share this ID when reporting a problem.",
			},
			{
				Label:    "Telemetry Min Level",
				Key:      "telemetry.min_level",
				Value:    telemetryMinLevel,
				Type:     settings.FieldSelect,
				Options:  []string{config.TelemetryLevelDebug, config.TelemetryLevelInfo, config.TelemetryLevelWarn, config.TelemetryLevelError},
				Disabled: !telemetryAvailable || !telemetryEnabled,
				Hint:     "Lowest level shipped remotely. A \"debug\" record still requires Debug to also be on.",
			},
			{
				Label:    "Copy Debug ID",
				Key:      "action:telemetry_copy_id",
				Value:    "Copy the debug ID to the clipboard",
				Type:     settings.FieldAction,
				ReadOnly: true,
				Disabled: telemetryDebugID == "",
			},
			{
				Label:    "Regenerate Debug ID",
				Key:      "action:telemetry_regenerate_id",
				Value:    "Generate a new anonymous debug ID",
				Type:     settings.FieldAction,
				ReadOnly: true,
				// Matches "Copy Debug ID"'s condition, and regenerateTelemetryID's
				// own guard: allowed whenever an id already exists, independent
				// of telemetry.Available() (see that method's doc).
				Disabled: telemetryDebugID == "",
			},
			headerField("general.header.shell", "Shell"),
			{
				Label: "Shell Path",
				Key:   "shell.path",
				Value: cfg.Shell.Path,
				Type:  settings.FieldText,
			},
			{
				Label: "Shell Args",
				Key:   "shell.args",
				Value: strings.Join(cfg.Shell.Args, " "),
				Type:  settings.FieldText,
			},
			headerField("general.header.workspace", "Workspace"),
			{
				Label: "Working Dir",
				Key:   "general.workingDir",
				Value: cfg.WorkingDir,
				Type:  settings.FieldText,
			},
			{
				Label: "Log File",
				Key:   "general.logFile",
				Value: cfg.LogFile,
				Type:  settings.FieldText,
			},
			{
				Label: "Debug LSP",
				Key:   "general.debugLSP",
				Value: boolString(cfg.DebugLSP),
				Type:  settings.FieldToggle,
			},
			{
				Label: "Context Paths",
				Key:   "general.contextPaths",
				Value: strings.Join(cfg.ContextPaths, ","),
				Type:  settings.FieldText,
			},
			{
				Label: "Data Directory",
				Key:   "general.data.directory",
				Value: cfg.Data.Directory,
				Type:  settings.FieldText,
			},
		},
	}
}

func buildProviderAccountsSection(cfg *config.Config) settings.Section {
	accounts := config.GetProviderAccounts()
	fields := make([]settings.Field, 0, len(accounts)*6+2)

	fields = append(fields, headerField("providers.header.accounts", "Accounts"))

	// "Add Provider" action at the top
	fields = append(fields, settings.Field{
		Label:    "Add Provider",
		Key:      "action:add_provider",
		Value:    "Configure a new provider account",
		Type:     settings.FieldAction,
		ReadOnly: true,
	})

	providerOptions := []string{
		"anthropic", "openai", "openai-compatible",
		"ollama", "copilot", "gemini", "groq",
		"openrouter", "xai", "azure", "bedrock", "vertexai",
	}

	for _, acc := range accounts {
		accType := string(acc.Type)
		card := nonEmptyTitle(acc.ID, acc.DisplayName)
		statusValue := providerAccountStatus(acc)
		fields = append(fields,
			settings.Field{
				Label:      "Name",
				Key:        fmt.Sprintf("providerAccount.%s.displayName", acc.ID),
				Value:      acc.DisplayName,
				Type:       settings.FieldText,
				Card:       card,
				CardID:     acc.ID,
				CardStatus: statusValue,
			},
			settings.Field{
				Label:   "Type",
				Key:     fmt.Sprintf("providerAccount.%s.type", acc.ID),
				Value:   accType,
				Type:    settings.FieldSelect,
				Options: ensureOption(providerOptions, accType),
				Card:    card,
				CardID:  acc.ID,
			},
			withCardID(credentialField(acc), card, acc.ID, ""),
			settings.Field{
				Label:  "Base URL",
				Key:    fmt.Sprintf("providerAccount.%s.baseUrl", acc.ID),
				Value:  acc.BaseURL,
				Type:   settings.FieldText,
				Card:   card,
				CardID: acc.ID,
			},
			settings.Field{
				Label:  "Enabled",
				Key:    fmt.Sprintf("providerAccount.%s.enabled", acc.ID),
				Value:  boolString(!acc.Disabled),
				Type:   settings.FieldToggle,
				Card:   card,
				CardID: acc.ID,
			},
			settings.Field{
				Label:    "Delete",
				Key:      fmt.Sprintf("action:delete_provider_account:%s", acc.ID),
				Value:    "Delete this provider account",
				Type:     settings.FieldAction,
				ReadOnly: true,
				Card:     card,
				CardID:   acc.ID,
			},
		)
		if acc.Type == models.ProviderCopilot {
			fields = append(fields, settings.Field{
				Label:    "Login",
				Key:      fmt.Sprintf("action:login_provider_account:%s", acc.ID),
				Value:    "Login with GitHub (device flow)",
				Type:     settings.FieldAction,
				ReadOnly: true,
				Card:     card,
				CardID:   acc.ID,
			})
		}
	}

	return settings.Section{
		Title:  "Providers",
		Fields: fields,
	}
}

// credentialField returns the credential row for a provider account: a masked
// API key input for most providers, or a read-only note for GitHub Copilot,
// which only supports its official GitHub OAuth flow.
func credentialField(acc config.ProviderAccount) settings.Field {
	if acc.Type == models.ProviderCopilot {
		return settings.Field{
			Label:    "Auth",
			Key:      fmt.Sprintf("providerAccount.%s.auth", acc.ID),
			Value:    "GitHub OAuth (official)",
			Type:     settings.FieldText,
			ReadOnly: true,
		}
	}
	return settings.Field{
		Label:  "API Key",
		Key:    fmt.Sprintf("providerAccount.%s.apiKey", acc.ID),
		Value:  acc.APIKey,
		Type:   settings.FieldText,
		Masked: true,
	}
}

func buildSkillsSection(app *pandoapp.App, cfg *config.Config) settings.Section {
	fields := []settings.Field{
		headerField("skills.header.general", "General"),
		{
			Label: "Skills Enabled",
			Key:   "skills.enabled",
			Value: boolString(cfg.Skills.Enabled),
			Type:  settings.FieldToggle,
		},
	}

	if cfg.SkillsCatalog.Enabled {
		fields = append(fields, headerField("skills.header.catalog", "Catalog"))
		fields = append(fields, settings.Field{
			Label:    "Browse Catalog",
			Key:      "action:open_skills_catalog",
			Value:    "↵ Enter to search and install from skills.sh",
			Type:     settings.FieldAction,
			ReadOnly: true,
		})
	}

	if !cfg.Skills.Enabled || app == nil || app.SkillManager == nil {
		fields = append(fields, infoNote("skills.info.disabled", "Info", "Skills system disabled. Enable in General > Skills Enabled"))
		return settings.Section{Title: "Skills", Fields: fields}
	}

	metadata := app.SkillManager.GetAllMetadata()
	if len(metadata) == 0 {
		fields = append(fields, infoNote("skills.info.empty", "Info", "No skills found. Place SKILL.md files in ~/.pando/skills/ or .pando/skills/"))
		return settings.Section{Title: "Skills", Fields: fields}
	}

	fields = append(fields, headerField("skills.header.installed", "Installed skills"))

	// Read lock file to get catalog source info (try project-local first, then global)
	var catalogLock *catalog.CatalogLock
	if lock, err := catalog.ReadLock(catalog.ResolveSkillsDir(false)); err == nil && len(lock.Skills) > 0 {
		catalogLock = lock
	} else if lock, err := catalog.ReadLock(catalog.ResolveSkillsDir(true)); err == nil {
		catalogLock = lock
	}

	for _, m := range metadata {
		displayName := m.Name
		if version := strings.TrimSpace(m.Version); version != "" {
			displayName = fmt.Sprintf("%s v%s", m.Name, version)
		}

		description := strings.TrimSpace(m.Description)
		if description == "" {
			description = "(no description)"
		}

		isLoaded := app.SkillManager.IsLoaded(m.Name)

		// Determine catalog lock entry if skill was installed from catalog
		sourceValue := "(local)"
		var lockEntry *catalog.LockEntry
		if catalogLock != nil {
			if entry, ok := catalogLock.Skills[m.Name]; ok {
				lockEntry = &entry
				sourceValue = entry.Source + "@" + m.Name
			}
		}

		card := displayName

		fields = append(fields,
			settings.Field{
				Label:      "Description",
				Key:        "skills.meta." + m.Name,
				Value:      description,
				Type:       settings.FieldText,
				ReadOnly:   true,
				Card:       card,
				CardID:     m.Name,
				CardStatus: skillLoadStatus(isLoaded),
			},
			settings.Field{
				Label:  "Active",
				Key:    "skill_" + m.Name,
				Value:  boolString(isLoaded),
				Type:   settings.FieldToggle,
				Card:   card,
				CardID: m.Name,
			},
			settings.Field{
				Label:    "Source",
				Key:      "skills.source." + m.Name,
				Value:    sourceValue,
				Type:     settings.FieldText,
				ReadOnly: true,
				Card:     card,
				CardID:   m.Name,
			},
			settings.Field{
				Label:    "Uninstall",
				Key:      "action:uninstall_skill:" + m.Name,
				Value:    "Remove skill files",
				Type:     settings.FieldAction,
				ReadOnly: true,
				Card:     card,
				CardID:   m.Name,
			},
		)

		if lockEntry != nil {
			fields = append(fields, settings.Field{
				Label:    "Update",
				Key:      "action:update_skill:" + m.Name,
				Value:    "Re-fetch from " + lockEntry.Source,
				Type:     settings.FieldAction,
				ReadOnly: true,
				Card:     card,
				CardID:   m.Name,
			})
		}
	}

	return settings.Section{
		Title:  "Skills",
		Fields: fields,
	}
}

func buildSkillsCatalogSection(cfg *config.Config) settings.Section {
	baseURL := cfg.SkillsCatalog.BaseURL
	if baseURL == "" {
		baseURL = "https://skills.sh"
	}
	scope := cfg.SkillsCatalog.DefaultScope
	if scope == "" {
		scope = "global"
	}
	return settings.Section{
		Title: "Skills Catalog",
		Fields: []settings.Field{
			{
				Label: "Catalog Enabled",
				Key:   "skillsCatalog.enabled",
				Value: boolString(cfg.SkillsCatalog.Enabled),
				Type:  settings.FieldToggle,
			},
			{
				Label: "Catalog URL",
				Key:   "skillsCatalog.baseUrl",
				Value: baseURL,
				Type:  settings.FieldText,
			},
			{
				Label:   "Default Scope",
				Key:     "skillsCatalog.defaultScope",
				Value:   scope,
				Type:    settings.FieldSelect,
				Options: []string{"global", "project"},
			},
			{
				Label: "Auto Update",
				Key:   "skillsCatalog.autoUpdate",
				Value: boolString(cfg.SkillsCatalog.AutoUpdate),
				Type:  settings.FieldToggle,
			},
			infoNote("skillsCatalog.lockFile.info", "Lock File Location", "~/.pando/skills/catalog-lock.json"),
		},
	}
}

func buildAgentsSection(cfg *config.Config) settings.Section {
	// Use the shared canonical agent set so the TUI exposes the same agents as the
	// web-UI (previously cli-assist and context-enricher were missing here).
	agentOrder := config.KnownAgentNames

	modelOptions := supportedModelOptions(cfg)
	fields := make([]settings.Field, 0, len(agentOrder))
	for _, agentName := range agentOrder {
		agentCfg := cfg.Agents[agentName]
		modelID := string(agentCfg.Model)
		card := string(agentName)

		modelLabel := "Model"
		if agentName == config.AgentPersonaSelector && agentCfg.UseDecisionModel {
			modelLabel = "Fallback Model"
		}

		fields = append(fields,
			settings.Field{
				Label:            modelLabel,
				Key:              fmt.Sprintf("agents.%s.model", agentName),
				Value:            modelID,
				Type:             settings.FieldSelect,
				Options:          ensureOption(modelOptions, modelID),
				UseModelDialog:   true,
				ModelDialogTitle: fmt.Sprintf("Select %s Model", string(agentName)),
				Card:             card,
				CardID:           string(agentName),
			},
			settings.Field{
				Label:   "Reasoning Effort",
				Key:     fmt.Sprintf("agents.%s.reasoningEffort", agentName),
				Value:   agentCfg.ReasoningEffort,
				Type:    settings.FieldSelect,
				Options: []string{"", "low", "medium", "high"},
				Card:    card,
				CardID:  string(agentName),
			},
			settings.Field{
				Label:   "Thinking Mode",
				Key:     fmt.Sprintf("agents.%s.thinkingMode", agentName),
				Value:   string(agentCfg.ThinkingMode),
				Type:    settings.FieldSelect,
				Options: []string{"", "disabled", "low", "medium", "high"},
				Card:    card,
				CardID:  string(agentName),
			},
		)

		if agentName == config.AgentPersonaSelector {
			for _, field := range personaSelectorDecisionFields(cfg, agentCfg) {
				fields = append(fields, withCardID(field, card, string(agentName), ""))
			}
		}

		// Token budget and context management knobs are only meaningful for the
		// agent that runs the long agent loop (coder). For the auxiliary agents
		// they are resolved automatically, so they stay hidden here and remain
		// editable only through the TOML config.
		if config.AgentExposesContextControls(agentName) {
			fields = append(fields,
				settings.Field{
					Label:  "Max Tokens",
					Key:    fmt.Sprintf("agents.%s.maxTokens", agentName),
					Value:  fmt.Sprint(agentCfg.MaxTokens),
					Type:   settings.FieldText,
					Hint:   agentTokensHint(agentName, agentCfg),
					Card:   card,
					CardID: string(agentName),
				},
				settings.Field{
					Label:  "Compact Threshold",
					Key:    fmt.Sprintf("agents.%s.autoCompactThreshold", agentName),
					Value:  fmt.Sprintf("%.2f", agentCfg.AutoCompactThreshold),
					Type:   settings.FieldText,
					Card:   card,
					CardID: string(agentName),
				},
			)
		}
	}

	return settings.Section{
		Title:  "Agents",
		Fields: fields,
	}
}

// personaSelectorDecisionFields returns the "use decision model" toggle of the
// persona-selector agent plus read-only info lines about the router in use.
func personaSelectorDecisionFields(cfg *config.Config, agentCfg config.Agent) []settings.Field {
	name := config.AgentPersonaSelector
	fields := []settings.Field{{
		Label: "Use decision model",
		Key:   fmt.Sprintf("agents.%s.useDecisionModel", name),
		Value: boolString(agentCfg.UseDecisionModel),
		Type:  settings.FieldToggle,
	}}
	if !agentCfg.UseDecisionModel {
		return fields
	}
	return append(fields, decisionModelInfoRows(cfg, fmt.Sprintf("agents.%s.", name))...)
}

// agentTokensHint returns a hint string for the MaxTokens field of an agent.
// When MaxTokens is 0 it shows the automatic budget that will be used at runtime.
func agentTokensHint(agentName config.AgentName, agentCfg config.Agent) string {
	if agentCfg.MaxTokens <= 0 {
		if agentName == config.AgentCoder {
			return fmt.Sprintf("0 = Auto (model output limit, up to %d tokens)", config.CoderAutoMaxTokensCap)
		}
		return fmt.Sprintf("0 = Auto (role default: %d tokens)", config.AutoBudgetByRole(agentName))
	}
	return "0 = Auto"
}

// buildMCPServersSection lists the configured MCP servers as cards. A server
// the UI policy hides by name ("mcpServers.github", which is how a distribution
// that supplies some servers centrally keeps them out of the user's list) gets
// no card at all: dropping only its hidden fields would leave its Delete and
// reload rows behind. The write path refuses those entries regardless.
func buildMCPServersSection(cfg *config.Config, policy extensions.UIPolicy) settings.Section {
	serverNames := make([]string, 0, len(cfg.MCPServers))
	for name := range cfg.MCPServers {
		if policy.IsHidden("mcpServers." + name) {
			continue
		}
		serverNames = append(serverNames, name)
	}
	sort.Strings(serverNames)

	fields := make([]settings.Field, 0, len(serverNames)*7+2)
	fields = append(fields, headerField("mcpServers.header.configured", "Configured servers"))
	fields = append(fields, settings.Field{
		Label:    "Add MCP Server",
		Key:      "action:add_mcp_server",
		Value:    "Create a new MCP server entry",
		Type:     settings.FieldAction,
		ReadOnly: true,
	})

	for _, name := range serverNames {
		server := cfg.MCPServers[name]
		card := name
		serverType := string(server.Type)
		if serverType == "" {
			serverType = string(config.MCPStdio)
		}
		cardStatus := ""
		if server.Auth != nil && server.Auth.ResolvedType() == config.MCPAuthOAuth {
			cardStatus = mcpAuthStatusLabel(mcpauth.Default().Status(name, server))
		}

		fields = append(fields,
			settings.Field{
				Label:      "Name",
				Key:        fmt.Sprintf("mcpServers.%s.name", name),
				Value:      name,
				Type:       settings.FieldText,
				Card:       card,
				CardID:     name,
				CardStatus: cardStatus,
			},
			settings.Field{
				Label:  "Delete",
				Key:    fmt.Sprintf("action:delete_mcp_server:%s", name),
				Value:  "Delete server and gateway registry data",
				Type:   settings.FieldAction,
				Card:   card,
				CardID: name,
			},
			settings.Field{
				Label:    "Command",
				Key:      fmt.Sprintf("mcpServers.%s.command", name),
				Value:    server.Command,
				Type:     settings.FieldText,
				Disabled: server.Type != config.MCPStdio,
				Card:     card,
				CardID:   name,
			},
			settings.Field{
				Label:   "Type",
				Key:     fmt.Sprintf("mcpServers.%s.type", name),
				Value:   serverType,
				Type:    settings.FieldSelect,
				Options: ensureOption([]string{string(config.MCPStdio), string(config.MCPSse), string(config.MCPStreamableHTTP)}, serverType),
				Card:    card,
				CardID:  name,
			},
			settings.Field{
				Label:    "Args",
				Key:      fmt.Sprintf("mcpServers.%s.args", name),
				Value:    strings.Join(server.Args, " "),
				Type:     settings.FieldText,
				Disabled: server.Type != config.MCPStdio,
				Card:     card,
				CardID:   name,
			},
			settings.Field{
				Label:    "Env",
				Key:      fmt.Sprintf("mcpServers.%s.env", name),
				Value:    config.FormatEnvPairs(server.Env),
				Type:     settings.FieldText,
				Disabled: server.Type != config.MCPStdio,
				Hint:     "Comma-separated 'KEY=value' entries; values may contain spaces.",
				Card:     card,
				CardID:   name,
			},
			settings.Field{
				Label:    "URL",
				Key:      fmt.Sprintf("mcpServers.%s.url", name),
				Value:    server.URL,
				Type:     settings.FieldText,
				Disabled: server.Type == config.MCPStdio,
				Card:     card,
				CardID:   name,
			},
			settings.Field{
				Label:    "Headers",
				Key:      fmt.Sprintf("mcpServers.%s.headers", name),
				Value:    headersToString(server.Headers),
				Type:     settings.FieldText,
				Disabled: server.Type == config.MCPStdio,
				Hint:     "Comma-separated 'Header: Value' pairs; values may contain spaces.",
				Card:     card,
				CardID:   name,
			},
		)

		for _, field := range buildMCPServerAuthFields(name, server, false) {
			fields = append(fields, withCardID(field, card, name, ""))
		}
	}

	return settings.Section{
		Title:  "MCP Servers",
		Fields: fields,
	}
}

// buildMCPServerAuthFields returns the auth-related settings fields for one
// MCP server: the auth type selector, its type-specific credential fields,
// and — for oauth servers — a read-only status line plus actionable
// login/logout entries so a "needs login" server can be authorized without
// leaving the TUI.
func buildMCPServerAuthFields(name string, server config.MCPServer, includeStatus bool) []settings.Field {
	authType := string(server.Auth.ResolvedType())
	auth := server.Auth // may be nil; field values below guard against that

	var oauth config.MCPOAuthConfig
	if auth != nil && auth.OAuth != nil {
		oauth = *auth.OAuth
	}

	fields := []settings.Field{
		{
			Label:   "Auth Type",
			Key:     fmt.Sprintf("mcpServers.%s.authType", name),
			Value:   authType,
			Type:    settings.FieldSelect,
			Options: ensureOption([]string{string(config.MCPAuthNone), string(config.MCPAuthBearer), string(config.MCPAuthBasic), string(config.MCPAuthHeader), string(config.MCPAuthOAuth)}, authType),
			Hint:    "none · bearer (token) · basic (user/pass) · header (custom header) · oauth (2.1 authorization code)",
		},
		{
			Label:    "Auth Token",
			Key:      fmt.Sprintf("mcpServers.%s.authToken", name),
			Value:    maskedSecretPlaceholder(auth != nil && auth.Token != ""),
			Type:     settings.FieldText,
			Disabled: authType != string(config.MCPAuthBearer) && authType != string(config.MCPAuthHeader),
			Hint:     "bearer token / header value; leave unchanged to keep the stored secret",
		},
		{
			Label:    "Auth Username",
			Key:      fmt.Sprintf("mcpServers.%s.authUsername", name),
			Value:    authOrEmpty(auth, func(a config.MCPAuth) string { return a.Username }),
			Type:     settings.FieldText,
			Disabled: authType != string(config.MCPAuthBasic),
		},
		{
			Label:    "Auth Password",
			Key:      fmt.Sprintf("mcpServers.%s.authPassword", name),
			Value:    maskedSecretPlaceholder(auth != nil && auth.Password != ""),
			Type:     settings.FieldText,
			Disabled: authType != string(config.MCPAuthBasic),
			Hint:     "leave unchanged to keep the stored secret",
		},
		{
			Label:    "Auth Header Name",
			Key:      fmt.Sprintf("mcpServers.%s.authHeaderName", name),
			Value:    authOrEmpty(auth, func(a config.MCPAuth) string { return a.HeaderName }),
			Type:     settings.FieldText,
			Disabled: authType != string(config.MCPAuthHeader),
			Hint:     "defaults to Authorization when empty",
		},
		{
			Label:    "OAuth Client ID",
			Key:      fmt.Sprintf("mcpServers.%s.authOAuthClientID", name),
			Value:    oauth.ClientID,
			Type:     settings.FieldText,
			Disabled: authType != string(config.MCPAuthOAuth),
			Hint:     "leave empty to rely on dynamic client registration (RFC 7591)",
		},
		{
			Label:    "OAuth Client Secret",
			Key:      fmt.Sprintf("mcpServers.%s.authOAuthClientSecret", name),
			Value:    maskedSecretPlaceholder(oauth.ClientSecret != ""),
			Type:     settings.FieldText,
			Disabled: authType != string(config.MCPAuthOAuth),
			Hint:     "leave unchanged to keep the stored secret; only for confidential clients",
		},
		{
			Label:    "OAuth Scopes",
			Key:      fmt.Sprintf("mcpServers.%s.authOAuthScopes", name),
			Value:    strings.Join(oauth.Scopes, " "),
			Type:     settings.FieldText,
			Disabled: authType != string(config.MCPAuthOAuth),
			Hint:     "space-separated OAuth scopes to request",
		},
		{
			Label:    "OAuth Callback Port",
			Key:      fmt.Sprintf("mcpServers.%s.authOAuthCallbackPort", name),
			Value:    strconv.Itoa(oauth.CallbackPort),
			Type:     settings.FieldText,
			Disabled: authType != string(config.MCPAuthOAuth),
			Hint:     "local port for the OAuth redirect callback; 0 picks the default (19876)",
		},
	}

	if authType != string(config.MCPAuthOAuth) {
		return fields
	}

	info := mcpauth.Default().Status(name, server)
	if includeStatus {
		fields = append(fields, settings.Field{
			Label:    "Auth Status",
			Key:      fmt.Sprintf("mcpServers.%s.authStatusInfo", name),
			Value:    mcpAuthStatusLabel(info),
			Type:     settings.FieldText,
			ReadOnly: true,
		})
	}

	loginLabel := "Authorize this MCP server (opens your browser)"
	if info.HasTokens {
		loginLabel = "Re-authorize this MCP server"
	}
	fields = append(fields, settings.Field{
		Label:    "Login",
		Key:      fmt.Sprintf("action:mcp_login:%s", name),
		Value:    loginLabel,
		Type:     settings.FieldAction,
		ReadOnly: true,
	})

	if info.HasTokens {
		fields = append(fields, settings.Field{
			Label:    "Logout",
			Key:      fmt.Sprintf("action:mcp_logout:%s", name),
			Value:    "Remove stored OAuth credentials",
			Type:     settings.FieldAction,
			ReadOnly: true,
		})
	}

	return fields
}

// maskedSecretPlaceholder returns a display value for a secret-backed field:
// a masked placeholder when a value is already stored (so the settings row
// never shows or requires re-typing the actual secret), or empty when none
// is set yet.
func maskedSecretPlaceholder(hasValue bool) string {
	if hasValue {
		return "••••••••"
	}
	return ""
}

// authOrEmpty reads a non-secret field off auth via get, tolerating a nil
// receiver so callers don't need a separate nil check.
func authOrEmpty(auth *config.MCPAuth, get func(config.MCPAuth) string) string {
	if auth == nil {
		return ""
	}
	return get(*auth)
}

// mcpAuthStatusLabel summarizes one server's OAuth status for the settings
// page, mirroring authStatusLabel in cmd/mcp.go.
func mcpAuthStatusLabel(info mcpauth.StatusInfo) string {
	switch {
	case !info.HasTokens:
		return "needs login"
	case info.Expired:
		return "expired (auto-refreshes on use)"
	default:
		return "ok"
	}
}

// lspServerStatusLine summarizes a server for the settings page: whether its
// binary is available and, when it is not, what the user can do about it.
func lspServerStatusLine(st pandoapp.LSPServerStatus) string {
	label := st.AvailabilityLabel
	switch {
	case st.Installing:
		label += " · installing"
	case st.RunState == "ready":
		label += " · running"
	case st.RunState == "starting":
		label += " · starting"
	case st.RunState == "error":
		label += " · failed to start"
	}
	if st.Availability != "installed" {
		if st.Hint != "" {
			label += " · run: " + st.Hint
		} else if st.Reason != "" {
			label += " · " + st.Reason
		}
	}
	return label
}

func buildLSPSection(app *pandoapp.App, cfg *config.Config) settings.Section {
	statuses := app.LSPServerStatuses()
	activation := cfg.LSPActivationSettings()

	fields := make([]settings.Field, 0, len(statuses)*3+6)

	fields = append(fields,
		headerField("lsp.header.activation", "On-demand activation"),
		settings.Field{
			Label: "On-demand activation",
			Key:   "lsp.settings.autoactivate",
			Value: boolString(activation.AutoActivate),
			Type:  settings.FieldToggle,
			Hint:  "start language servers when Pando touches a matching file",
		},
		settings.Field{
			Label:   "Activate on",
			Key:     "lsp.settings.activateon",
			Value:   activation.ActivateOn,
			Type:    settings.FieldSelect,
			Options: []string{config.LSPActivateEdits, config.LSPActivateReads, config.LSPActivateWorkspace, config.LSPActivateOff},
			Hint:    "edits: files Pando edits · reads: also files it opens · workspace: also external changes",
		},
		settings.Field{
			Label: "Auto-install servers",
			Key:   "lsp.settings.autoinstall",
			Value: boolString(activation.AutoInstall),
			Type:  settings.FieldToggle,
			Hint:  "install npm-distributed servers with bun or npm when they are missing",
		},
		settings.Field{
			Label:   "Package manager",
			Key:     "lsp.settings.runner",
			Value:   activation.Runner,
			Type:    settings.FieldSelect,
			Options: []string{config.LSPRunnerAuto, config.LSPRunnerBun, config.LSPRunnerNpm, config.LSPRunnerOff},
			Hint:    "which runtime installs and runs npm servers · off: only binaries already on PATH",
		},
		settings.Field{
			Label: "Startup timeout",
			Key:   "lsp.settings.startuptimeout",
			Value: activation.StartupTimeout,
			Type:  settings.FieldText,
			Hint:  "how long the diagnostics tool waits for a server to become ready",
		},
		settings.Field{
			Label: "Install timeout",
			Key:   "lsp.settings.installtimeout",
			Value: activation.InstallTimeout,
			Type:  settings.FieldText,
			Hint:  "extended wait while a server is being installed",
		},
	)

	configuredHeaderAdded := false
	for _, st := range statuses {
		if !st.Configured {
			continue
		}
		if !configuredHeaderAdded {
			fields = append(fields, headerField("lsp.header.configured", "Configured servers"))
			configuredHeaderAdded = true
		}
		name := st.Name
		card := name
		lspCfg := cfg.LSP[name]
		fields = append(fields,
			settings.Field{
				Label:      "Name",
				Key:        fmt.Sprintf("lsp.%s.language", name),
				Value:      name,
				Type:       settings.FieldText,
				Card:       card,
				CardID:     name,
				CardStatus: lspServerStatusLine(st),
			},
			settings.Field{
				Label:  "Command",
				Key:    fmt.Sprintf("lsp.%s.command", name),
				Value:  lspCfg.Command,
				Type:   settings.FieldText,
				Card:   card,
				CardID: name,
			},
			settings.Field{
				Label:  "Args",
				Key:    fmt.Sprintf("lsp.%s.args", name),
				Value:  strings.Join(lspCfg.Args, " "),
				Type:   settings.FieldText,
				Card:   card,
				CardID: name,
			},
			settings.Field{
				Label:  "Languages",
				Key:    fmt.Sprintf("lsp.%s.languages", name),
				Value:  strings.Join(lspCfg.Languages, " "),
				Type:   settings.FieldText,
				Card:   card,
				CardID: name,
			},
			settings.Field{
				Label:  "Filenames",
				Key:    fmt.Sprintf("lsp.%s.filenames", name),
				Value:  strings.Join(lspCfg.Filenames, " "),
				Type:   settings.FieldText,
				Hint:   "base names handled regardless of extension (Dockerfile, CMakeLists.txt)",
				Card:   card,
				CardID: name,
			},
			settings.Field{
				Label:  "Enabled",
				Key:    fmt.Sprintf("lsp.%s.enabled", name),
				Value:  boolString(!lspCfg.Disabled),
				Type:   settings.FieldToggle,
				Card:   card,
				CardID: name,
			},
			settings.Field{
				Label:  "Autostart",
				Key:    fmt.Sprintf("lsp.%s.autostart", name),
				Value:  boolString(lspCfg.Autostart),
				Type:   settings.FieldToggle,
				Card:   card,
				CardID: name,
			},
		)
	}

	// Catalogue servers the user has not configured, annotated with their
	// availability so it is obvious which ones are ready, which ones Pando can
	// install itself, and which ones need a manual install.
	catalogHeaderAdded := false
	for _, st := range statuses {
		if st.Configured {
			continue
		}
		if !catalogHeaderAdded {
			fields = append(fields, headerField("lsp.header.catalogue", "Built-in catalogue"))
			catalogHeaderAdded = true
		}
		value := fmt.Sprintf("%s [%s]", st.Description, lspServerStatusLine(st))
		if st.OptIn {
			value += " · opt-in: add it to enable"
		}
		fields = append(fields, settings.Field{
			Label: fmt.Sprintf("Add %s", st.Name),
			Key:   fmt.Sprintf("action:lsp_preset:%s", st.Name),
			Value: value,
			Type:  settings.FieldAction,
		})
	}

	return settings.Section{
		Title:  "LSP",
		Fields: fields,
	}
}

func buildContainerRuntimeSection(cfg *config.Config) settings.Section {
	containerCfg := cfg.Container
	currentRuntime := strings.TrimSpace(containerCfg.Runtime)
	if currentRuntime == "" {
		currentRuntime = "host"
	}

	capabilities := pandoruntime.NewResolver().Discover()
	available := make([]string, 0, len(capabilities))
	for _, capability := range capabilities {
		status := "unavailable"
		if capability.Available {
			status = "available"
		}
		details := []string{status}
		if capability.Version != "" {
			details = append(details, "v"+capability.Version)
		}
		if capability.Socket != "" {
			details = append(details, capability.Socket)
		}
		available = append(available, fmt.Sprintf("%s (%s)", capability.Type, strings.Join(details, ", ")))
	}

	fields := []settings.Field{
		headerField("container.header.runtime", "Runtime"),
		{
			Label:   "Runtime",
			Key:     "container.runtime",
			Type:    settings.FieldSelect,
			Value:   currentRuntime,
			Options: []string{"host", "docker", "podman", "embedded", "auto"},
		},
		{
			Label:    "Available Runtimes",
			Key:      "container.available",
			Type:     settings.FieldText,
			Value:    strings.Join(available, " | "),
			ReadOnly: true,
		},
		{
			Label: "Image",
			Key:   "container.image",
			Type:  settings.FieldText,
			Value: containerCfg.Image,
		},
		{
			Label:   "Pull Policy",
			Key:     "container.pull_policy",
			Type:    settings.FieldSelect,
			Value:   firstNonEmptyString(containerCfg.PullPolicy, "if-not-present"),
			Options: []string{"if-not-present", "always", "never"},
		},
		{
			Label: "Socket",
			Key:   "container.socket",
			Type:  settings.FieldText,
			Value: containerCfg.Socket,
		},
		{
			Label: "Work Dir",
			Key:   "container.work_dir",
			Type:  settings.FieldText,
			Value: containerCfg.WorkDir,
		},
		{
			Label:   "Network",
			Key:     "container.network",
			Type:    settings.FieldSelect,
			Value:   firstNonEmptyString(containerCfg.Network, "none"),
			Options: ensureOption([]string{"none", "bridge", "host", "slirp4netns"}, firstNonEmptyString(containerCfg.Network, "none")),
		},
		headerField("container.header.security", "Security"),
		{
			Label: "Read Only RootFS",
			Key:   "container.read_only",
			Type:  settings.FieldToggle,
			Value: boolString(containerCfg.ReadOnly),
		},
		{
			Label: "No New Privileges",
			Key:   "container.no_new_privileges",
			Type:  settings.FieldToggle,
			Value: boolString(containerCfg.NoNewPrivileges),
		},
		{
			Label: "User",
			Key:   "container.user",
			Type:  settings.FieldText,
			Value: containerCfg.User,
		},
		{
			Label: "CPU Limit",
			Key:   "container.cpu_limit",
			Type:  settings.FieldText,
			Value: containerCfg.CPULimit,
		},
		{
			Label: "Memory Limit",
			Key:   "container.mem_limit",
			Type:  settings.FieldText,
			Value: containerCfg.MemLimit,
		},
		{
			Label: "PIDs Limit",
			Key:   "container.pids_limit",
			Type:  settings.FieldText,
			Value: fmt.Sprint(containerCfg.PidsLimit),
		},
		{
			Label: "Allow Env",
			Key:   "container.allow_env",
			Type:  settings.FieldText,
			Value: strings.Join(containerCfg.AllowEnv, ","),
		},
		{
			Label: "Allow Mounts",
			Key:   "container.allow_mounts",
			Type:  settings.FieldText,
			Value: strings.Join(containerCfg.AllowMounts, ","),
		},
		{
			Label: "Extra Env",
			Key:   "container.extra_env",
			Type:  settings.FieldText,
			Value: strings.Join(containerCfg.ExtraEnv, ","),
		},
		{
			Label: "Extra Mounts",
			Key:   "container.extra_mounts",
			Type:  settings.FieldText,
			Value: strings.Join(containerCfg.ExtraMounts, ","),
		},
		{
			Label: "Embedded Cache Dir",
			Key:   "container.embedded_cache_dir",
			Type:  settings.FieldText,
			Value: containerCfg.EmbeddedCacheDir,
		},
		{
			Label: "Embedded GC Keep",
			Key:   "container.embedded_gc_keep_n",
			Type:  settings.FieldText,
			Value: fmt.Sprint(containerCfg.EmbeddedGCKeepN),
		},
		{
			Key:       "container.info",
			Label:     "Security Defaults",
			Value:     "Auto prefers rootless Podman, then Docker, then host. Recommended defaults: network=none, read_only=true, no_new_privileges=true, pids_limit=512.",
			Type:      settings.FieldNote,
			NoteLevel: settings.NoteLevelInfo,
		},
	}

	return settings.Section{
		Title:  "Container Runtime",
		Fields: fields,
	}
}

func buildMesnadaSection(app *pandoapp.App, cfg *config.Config) settings.Section {
	fields := []settings.Field{
		headerField("mesnada.header.general", "General"),
		{Label: "Enabled", Key: "mesnada.enabled", Type: settings.FieldToggle, Value: fmt.Sprint(cfg.Mesnada.Enabled)},
		headerField("mesnada.header.server", "Server"),
		{Label: "Server Host", Key: "mesnada.server.host", Type: settings.FieldText, Value: cfg.Mesnada.Server.Host},
		{Label: "Server Port", Key: "mesnada.server.port", Type: settings.FieldText, Value: fmt.Sprint(cfg.Mesnada.Server.Port)},
		headerField("mesnada.header.orchestrator", "Orchestrator"),
		{Label: "Max Parallel", Key: "mesnada.orchestrator.maxParallel", Type: settings.FieldText, Value: fmt.Sprint(cfg.Mesnada.Orchestrator.MaxParallel), Hint: "Tasks running at once; a ready task over the cap queues and starts when a slot frees"},
		{Label: "Max Per Engine", Key: "mesnada.orchestrator.maxPerEngine", Type: settings.FieldText, Value: intString(cfg.Mesnada.Orchestrator.MaxPerEngine, 0), Hint: "Per-engine in-flight cap so one engine's fan-out cannot take every slot (0 = no per-engine limit)"},
		{Label: "Claim TTL", Key: "mesnada.orchestrator.claimTtl", Type: settings.FieldText, Value: durationString(cfg.Mesnada.Orchestrator.ClaimTTL, "2m"), Hint: "How long a dispatch reservation is held before a stranded task is reclaimed (e.g. 2m)"},
		{Label: "Dispatch Interval", Key: "mesnada.orchestrator.dispatchInterval", Type: settings.FieldText, Value: durationString(cfg.Mesnada.Orchestrator.DispatchInterval, "10s"), Hint: "How often stranded claims are reclaimed and cap-deferred tasks are started (e.g. 10s)"},
		{
			Label:   "Default Engine",
			Key:     "mesnada.orchestrator.defaultEngine",
			Type:    settings.FieldSelect,
			Value:   cfg.Mesnada.Orchestrator.DefaultEngine,
			Options: ensureOption([]string{"pando", "copilot", "claude", "gemini", "opencode", "mistral", "acp", "acp-claude", "acp-codex"}, cfg.Mesnada.Orchestrator.DefaultEngine),
		},
		{Label: "Persona Path", Key: "mesnada.orchestrator.personaPath", Type: settings.FieldText, Value: cfg.Mesnada.Orchestrator.PersonaPath},
		{Label: "Engines Dir", Key: "mesnada.orchestrator.enginesDir", Type: settings.FieldText, Value: cfg.Mesnada.Orchestrator.EnginesDir, Hint: "Directory for *.template.yaml custom engine files. Defaults to <storePath>/../engines"},
		{Label: "Orchestrator Store Path", Key: "mesnada.orchestrator.storePath", Type: settings.FieldText, Value: cfg.Mesnada.Orchestrator.StorePath},
		{Label: "Orchestrator Log Dir", Key: "mesnada.orchestrator.logDir", Type: settings.FieldText, Value: cfg.Mesnada.Orchestrator.LogDir},
		{
			Label:            "Orchestrator Default Model",
			Key:              "mesnada.orchestrator.defaultModel",
			Type:             settings.FieldSelect,
			Value:            cfg.Mesnada.Orchestrator.DefaultModel,
			Options:          ensureOption(supportedModelOptions(cfg), cfg.Mesnada.Orchestrator.DefaultModel),
			UseModelDialog:   true,
			ModelDialogTitle: "Select Orchestrator Default Model",
		},
		{Label: "Orchestrator MCP Config", Key: "mesnada.orchestrator.defaultMcpConfig", Type: settings.FieldText, Value: cfg.Mesnada.Orchestrator.DefaultMCPConfig},
		headerField("mesnada.header.acp", "ACP"),
		{Label: "ACP Enabled", Key: "mesnada.acp.enabled", Type: settings.FieldToggle, Value: fmt.Sprint(cfg.Mesnada.ACP.Enabled)},
		{Label: "ACP Auto Permission", Key: "mesnada.acp.autoPermission", Type: settings.FieldToggle, Value: fmt.Sprint(cfg.Mesnada.ACP.AutoPermission)},
		{
			Label:   "ACP Default Agent",
			Key:     "mesnada.acp.defaultAgent",
			Type:    settings.FieldSelect,
			Value:   cfg.Mesnada.ACP.DefaultAgent,
			Options: ensureOption([]string{"pando"}, cfg.Mesnada.ACP.DefaultAgent),
		},
		headerField("mesnada.header.acpServer", "ACP server"),
		{Label: "ACP Server Enabled", Key: "mesnada.acp.server.enabled", Type: settings.FieldToggle, Value: boolString(cfg.Mesnada.ACP.Server.Enabled)},
		{Label: "ACP Server Transports", Key: "mesnada.acp.server.transports", Type: settings.FieldText, Value: strings.Join(cfg.Mesnada.ACP.Server.Transports, ","), Hint: "Comma-separated: stdio,http"},
		{Label: "ACP Server Host", Key: "mesnada.acp.server.host", Type: settings.FieldText, Value: cfg.Mesnada.ACP.Server.Host},
		{Label: "ACP Server Port", Key: "mesnada.acp.server.port", Type: settings.FieldText, Value: fmt.Sprint(cfg.Mesnada.ACP.Server.Port)},
		{Label: "ACP Server Max Sessions", Key: "mesnada.acp.server.maxSessions", Type: settings.FieldText, Value: fmt.Sprint(cfg.Mesnada.ACP.Server.MaxSessions)},
		{Label: "ACP Server Session Timeout", Key: "mesnada.acp.server.sessionTimeout", Type: settings.FieldText, Value: cfg.Mesnada.ACP.Server.SessionTimeout},
		{Label: "ACP Server Require Auth", Key: "mesnada.acp.server.requireAuth", Type: settings.FieldToggle, Value: boolString(cfg.Mesnada.ACP.Server.RequireAuth)},
		headerField("mesnada.header.delegation", "Delegation"),
		{Label: "Delegation Enabled", Key: "mesnada.delegation.enabled", Type: settings.FieldToggle, Value: boolString(cfg.Mesnada.Delegation.Enabled), Hint: "Capture delegated-task conclusions and re-enter the parent agent loop"},
		{Label: "Delegation Inject Into Live Loop", Key: "mesnada.delegation.injectIntoLiveLoop", Type: settings.FieldToggle, Value: boolString(cfg.Mesnada.Delegation.InjectIntoLiveLoop), Hint: "Case A: inject a conclusion into a still-running parent loop"},
		{Label: "Delegation Resurrect Idle Loop", Key: "mesnada.delegation.resurrectIdleLoop", Type: settings.FieldToggle, Value: boolString(cfg.Mesnada.Delegation.ResurrectIdleLoop), Hint: "Case B: resurrect an idle parent session when a correlated task completes"},
		{Label: "Delegation Synthesize Fallback", Key: "mesnada.delegation.synthesizeFallback", Type: settings.FieldToggle, Value: boolString(cfg.Mesnada.Delegation.SynthesizeFallback), Hint: "Synthesize a conclusion when the subagent omits the block"},
		{Label: "Delegation Max Resurrections", Key: "mesnada.delegation.maxResurrections", Type: settings.FieldText, Value: intString(cfg.Mesnada.Delegation.MaxResurrections, 4), Hint: "Cap resurrections per session per turn-chain"},
		{Label: "Allow Subagents To Launch Subagents", Key: "mesnada.delegation.allowNestedSubagents", Type: settings.FieldToggle, Value: boolString(cfg.Mesnada.Delegation.NestedSubagentsAllowed()), Hint: "Off = only the main session can delegate; subagents cannot spawn other subagents (overrides Max Delegation Levels)"},
		maxDepthField(cfg),
		{Label: "Delegation Max Concurrent", Key: "mesnada.delegation.maxConcurrent", Type: settings.FieldText, Value: intString(cfg.Mesnada.Delegation.MaxConcurrent, 8), Hint: "Cap outstanding correlated tasks per parent"},
		{Label: "Delegation Resurrection Timeout", Key: "mesnada.delegation.resurrectionTimeout", Type: settings.FieldText, Value: delegationTimeoutString(cfg.Mesnada.Delegation.ResurrectionTimeout), Hint: "How long to wait for pending sibling conclusions (e.g. 10m, 1h)"},
		{Label: "Delegation Reuse Warm Instances", Key: "mesnada.delegation.reuseWarmInstances", Type: settings.FieldToggle, Value: boolString(cfg.Mesnada.Delegation.ReuseWarmInstances), Hint: "Route a delegated task to an already-running per-project instance instead of cold-spawning"},
		{Label: "Delegation Auto-Start Warm Instance", Key: "mesnada.delegation.autoStartWarmInstance", Type: settings.FieldToggle, Value: boolString(cfg.Mesnada.Delegation.AutoStartWarmInstance), Hint: "Auto-start a child instance when none is running (off = reuse-only)"},
		{Label: "Delegation Warm Instance Idle Timeout", Key: "mesnada.delegation.warmInstanceIdleTimeout", Type: settings.FieldText, Value: warmIdleTimeoutString(cfg.Mesnada.Delegation.WarmInstanceIdleTimeout), Hint: "Stop idle router-started warm instances after this long (0 = never; e.g. 10m, 1h)"},
		{Label: "Delegation Warm Queue Depth", Key: "mesnada.delegation.warmQueueDepth", Type: settings.FieldText, Value: intString(cfg.Mesnada.Delegation.WarmQueueDepth, 0), Hint: "Queue this many delegations for a free warm slot under load (0 = cold-spawn when at the cap)"},
		{Label: "Delegation Allow External Warm Targets", Key: "mesnada.delegation.allowExternalWarmTargets", Type: settings.FieldToggle, Value: boolString(cfg.Mesnada.Delegation.AllowExternalWarmTargets), Hint: "Route a delegated task to an external (editor-launched) peer over IPC instead of cold-spawning (peer must accept delegations)"},
		{Label: "Delegation Accept Delegations", Key: "mesnada.delegation.acceptDelegations", Type: settings.FieldToggle, Value: boolString(cfg.Mesnada.Delegation.AcceptDelegations), Hint: "Let this instance accept incoming delegation requests from peer instances over IPC"},
		{Label: "Delegation Conclusion Gate", Key: "mesnada.delegation.conclusionGate", Type: settings.FieldToggle, Value: boolString(!cfg.Mesnada.Delegation.ConclusionGateDisabled), Hint: "Downgrade a delegated task's \"success\" to \"partial\" when the files or memory refs it cites do not exist"},
		{Label: "Delegation Circuit Breaker", Key: "mesnada.delegation.breaker", Type: settings.FieldToggle, Value: boolString(!cfg.Mesnada.Delegation.BreakerDisabled), Hint: "Refuse to relaunch/retry a task that hit the failure limit, failed on authentication, or is inside a rate-limit cooldown"},
		{Label: "Delegation Max Task Retries", Key: "mesnada.delegation.maxTaskRetries", Type: settings.FieldText, Value: intString(cfg.Mesnada.Delegation.MaxTaskRetries, 3), Hint: "Consecutive failures tolerated before the circuit breaker trips (0 disables the breaker)"},
		{Label: "Delegation Rate Limit Cooldown", Key: "mesnada.delegation.rateLimitCooldown", Type: settings.FieldText, Value: cfg.Mesnada.Delegation.RateLimitCooldown, Hint: "Defer a respawn this long after a run hit a quota wall (e.g. 5m)"},
		{Label: "Delegation Recent Success Window", Key: "mesnada.delegation.recentSuccessWindow", Type: settings.FieldText, Value: cfg.Mesnada.Delegation.RecentSuccessWindow, Hint: "Treat a re-run within this window of a success as redundant (e.g. 2m)"},
		{Label: "Delegation Event Log", Key: "mesnada.delegation.eventLog", Type: settings.FieldToggle, Value: boolString(!cfg.Mesnada.Delegation.EventLogDisabled), Hint: "Record every terminal task outcome on disk and deliver it through an acked cursor, so a dropped or restart-lost signal is replayed"},
		{Label: "Delegation Event Log Max Entries", Key: "mesnada.delegation.eventLogMaxEntries", Type: settings.FieldText, Value: intString(cfg.Mesnada.Delegation.EventLogMaxEntries, 5000), Hint: "How many events to retain before the log is compacted"},
	}

	fields = append(fields, mesnadaEngineFields(app, cfg)...)

	if !cfg.Mesnada.Enabled {
		for i := range fields {
			if fields[i].Key == "mesnada.enabled" || !fields[i].Focusable() {
				continue
			}
			fields[i].Disabled = true
		}
	}

	return settings.Section{
		Title:  styles.MesnadaIcon + " Mesnada",
		Fields: fields,
	}
}

func buildRemembrancesSection(app *pandoapp.App, cfg *config.Config) settings.Section {
	rem := cfg.Remembrances
	useSameModel := rem.UseSameModel

	providerOptions := []string{"ollama", "openai", "google", "anthropic", "openai-compatible"}
	docProviderModels := remembrancesModelsForProvider(rem.DocumentEmbeddingProvider)

	codeProvider := rem.CodeEmbeddingProvider
	codeModel := rem.CodeEmbeddingModel
	if useSameModel {
		codeProvider = rem.DocumentEmbeddingProvider
		codeModel = rem.DocumentEmbeddingModel
	}
	codeProviderModels := remembrancesModelsForProvider(codeProvider)

	docDimension := embeddings.GetModelDimension(rem.DocumentEmbeddingModel)
	codeDimension := embeddings.GetModelDimension(codeModel)

	fields := []settings.Field{
		headerField("remembrances.header.general", "General"),
		{
			Label: "Enabled",
			Key:   "remembrances.enabled",
			Type:  settings.FieldToggle,
			Value: boolString(rem.Enabled),
		},
	}

	if !rem.Enabled {
		fields = append(fields, infoNote("remembrances.info.disabled", "Info", "Remembrances system is disabled. Enable it to configure embedding providers and models."))
		return settings.Section{Title: styles.RemembrancesIcon + " Remembrances", Fields: fields}
	}

	fields = append(fields,
		headerField("remembrances.header.documentEmbeddings", "Document embeddings"),
		settings.Field{
			Label:     "Warning",
			Key:       "remembrances.warning.reembed",
			Type:      settings.FieldNote,
			Value:     "Changing embedding providers or models requires re-embedding existing Remembrances content.",
			NoteLevel: settings.NoteLevelWarning,
		},
	)

	docDimStr := "auto-detect"
	if docDimension > 0 {
		docDimStr = fmt.Sprintf("%d dims", docDimension)
	}
	docIsCustom := rem.DocumentEmbeddingProvider == "openai-compatible"
	fields = append(fields,
		settings.Field{
			Label:   "Doc Provider",
			Key:     "remembrances.document_embedding_provider",
			Type:    settings.FieldSelect,
			Value:   rem.DocumentEmbeddingProvider,
			Options: ensureOption(providerOptions, rem.DocumentEmbeddingProvider),
		},
		settings.Field{
			Label: "Doc Model",
			Key:   "remembrances.document_embedding_model",
			Type:  settings.FieldText,
			Value: rem.DocumentEmbeddingModel,
		},
		settings.Field{
			Label:    "Doc Base URL",
			Key:      "remembrances.document_embedding_base_url",
			Type:     settings.FieldText,
			Value:    rem.DocumentEmbeddingBaseURL,
			Disabled: !docIsCustom,
		},
		settings.Field{
			Label:    "Doc API Key",
			Key:      "remembrances.document_embedding_api_key",
			Type:     settings.FieldText,
			Value:    rem.DocumentEmbeddingAPIKey,
			Masked:   true,
			Disabled: !docIsCustom,
		},
		settings.Field{
			Label:    "Doc Suggestions",
			Key:      "remembrances.document_embedding_suggestions",
			Type:     settings.FieldText,
			Value:    remembrancesSuggestionsText(docProviderModels),
			ReadOnly: true,
		},
		settings.Field{
			Label:    "Doc Dims",
			Key:      "remembrances.doc_dims_info",
			Type:     settings.FieldText,
			Value:    docDimStr,
			ReadOnly: true,
		},
	)

	codeDimStr := "auto-detect"
	if codeDimension > 0 {
		codeDimStr = fmt.Sprintf("%d dims", codeDimension)
	}
	codeIsCustom := codeProvider == "openai-compatible"
	fields = append(fields,
		headerField("remembrances.header.codeEmbeddings", "Code embeddings"),
		settings.Field{
			Label: "Use Same Model",
			Key:   "remembrances.use_same_model",
			Type:  settings.FieldToggle,
			Value: boolString(useSameModel),
		},
		settings.Field{
			Label:    "Code Provider",
			Key:      "remembrances.code_embedding_provider",
			Type:     settings.FieldSelect,
			Value:    codeProvider,
			Options:  ensureOption(providerOptions, codeProvider),
			Disabled: useSameModel,
		},
		settings.Field{
			Label:    "Code Model",
			Key:      "remembrances.code_embedding_model",
			Type:     settings.FieldText,
			Value:    codeModel,
			Disabled: useSameModel,
		},
		settings.Field{
			Label:    "Code Base URL",
			Key:      "remembrances.code_embedding_base_url",
			Type:     settings.FieldText,
			Value:    rem.CodeEmbeddingBaseURL,
			Disabled: useSameModel || !codeIsCustom,
		},
		settings.Field{
			Label:    "Code API Key",
			Key:      "remembrances.code_embedding_api_key",
			Type:     settings.FieldText,
			Value:    rem.CodeEmbeddingAPIKey,
			Masked:   true,
			Disabled: useSameModel || !codeIsCustom,
		},
		settings.Field{
			Label:    "Code Suggestions",
			Key:      "remembrances.code_embedding_suggestions",
			Type:     settings.FieldText,
			Value:    remembrancesSuggestionsText(codeProviderModels),
			ReadOnly: true,
			Disabled: useSameModel,
		},
		settings.Field{
			Label:    "Code Dims",
			Key:      "remembrances.code_dims_info",
			Type:     settings.FieldText,
			Value:    codeDimStr,
			ReadOnly: true,
		},
	)

	// Test connection actions
	fields = append(fields,
		settings.Field{
			Label: "Test Doc Embedding",
			Key:   "action:remembrances_test_doc_embedding",
			Type:  settings.FieldAction,
			Value: "Ping " + rem.DocumentEmbeddingProvider + "/" + rem.DocumentEmbeddingModel,
		},
	)
	if !useSameModel {
		fields = append(fields,
			settings.Field{
				Label: "Test Code Embedding",
				Key:   "action:remembrances_test_code_embedding",
				Type:  settings.FieldAction,
				Value: "Ping " + codeProvider + "/" + codeModel,
			},
		)
	}

	fields = append(fields,
		headerField("remembrances.header.kbFilesystemSync", "KB filesystem sync"),
		settings.Field{
			Label: "KB Path",
			Key:   "remembrances.kb_path",
			Type:  settings.FieldText,
			Value: rem.KBPath,
		},
		settings.Field{
			Label: "KB Watch",
			Key:   "remembrances.kb_watch",
			Type:  settings.FieldToggle,
			Value: boolString(rem.KBWatch),
		},
		settings.Field{
			Label: "KB Auto Import",
			Key:   "remembrances.kb_auto_import",
			Type:  settings.FieldToggle,
			Value: boolString(rem.KBAutoImport),
		},
		settings.Field{
			Label: "KB Convert Documents",
			Key:   "remembrances.kb_convert_documents",
			Type:  settings.FieldToggle,
			Value: boolString(rem.KBConvertDocuments),
		},
		settings.Field{
			Label: "KB Wiki Links",
			Key:   "remembrances.kb_wiki_links",
			Type:  settings.FieldToggle,
			Value: boolString(rem.KBWikiLinks),
		},
		headerField("remembrances.header.codeIndexing", "Code indexing"),
		settings.Field{
			Label: "Auto Index Sessions",
			Key:   "remembrances.auto_index_sessions",
			Type:  settings.FieldToggle,
			Value: boolString(rem.AutoIndexSessions),
		},
		headerField("remembrances.header.chunking", "Chunking"),
		settings.Field{
			Label: "Chunk Size",
			Key:   "remembrances.chunk_size",
			Type:  settings.FieldText,
			Value: fmt.Sprint(rem.ChunkSize),
		},
		settings.Field{
			Label: "Chunk Overlap",
			Key:   "remembrances.chunk_overlap",
			Type:  settings.FieldText,
			Value: fmt.Sprint(rem.ChunkOverlap),
		},
		settings.Field{
			Label: "Index Workers",
			Key:   "remembrances.index_workers",
			Type:  settings.FieldText,
			Value: fmt.Sprint(rem.IndexWorkers),
		},
	)

	fields = append(fields, headerField("remembrances.header.contextEnrichment", "Context enrichment"))

	// ── Context Enrichment ──
	// Build the list of indexed project IDs for the selector.
	projectOptions := []string{""}
	projectIDDisplay := map[string]string{"": "(none — KB only)"}
	if app != nil && app.Remembrances != nil && app.Remembrances.Code != nil {
		if projects, err := app.Remembrances.Code.ListProjects(context.Background()); err == nil {
			for _, p := range projects {
				projectOptions = append(projectOptions, p.ProjectID)
				label := p.ProjectID
				if p.Name != "" && p.Name != p.ProjectID {
					label = p.Name + " (" + p.ProjectID + ")"
				}
				projectIDDisplay[p.ProjectID] = label
			}
		}
	}
	// Build display-friendly options (keeps values as project IDs)
	projectDisplayOptions := make([]string, len(projectOptions))
	for i, id := range projectOptions {
		if disp, ok := projectIDDisplay[id]; ok {
			projectDisplayOptions[i] = disp
		} else {
			projectDisplayOptions[i] = id
		}
	}
	_ = projectDisplayOptions // used below in select Value resolution

	currentProject := rem.ContextEnrichmentCodeProject
	enrichEnabled := rem.ContextEnrichmentEnabled

	fields = append(fields,
		settings.Field{
			Label: "Context Enrichment",
			Key:   "remembrances.context_enrichment_enabled",
			Type:  settings.FieldToggle,
			Value: boolString(enrichEnabled),
		},
	)

	if enrichEnabled {
		projectSelectValue := currentProject
		if projectSelectValue == "" {
			projectSelectValue = projectOptions[0]
		}
		fields = append(fields,
			settings.Field{
				Label:   "Code Project",
				Key:     "remembrances.context_enrichment_code_project",
				Type:    settings.FieldSelect,
				Value:   projectSelectValue,
				Options: projectOptions,
			},
			settings.Field{
				Label: "KB Results",
				Key:   "remembrances.context_enrichment_kb_results",
				Type:  settings.FieldText,
				Value: fmt.Sprint(rem.ContextEnrichmentKBResults),
			},
			settings.Field{
				Label: "Code Results",
				Key:   "remembrances.context_enrichment_code_results",
				Type:  settings.FieldText,
				Value: fmt.Sprint(rem.ContextEnrichmentCodeResults),
			},
			settings.Field{
				Label: "Events Results",
				Key:   "remembrances.context_enrichment_events_results",
				Type:  settings.FieldText,
				Value: fmt.Sprint(rem.ContextEnrichmentEventsResults),
			},
			settings.Field{
				Label: "Events Subject Filter",
				Key:   "remembrances.context_enrichment_events_subject",
				Type:  settings.FieldText,
				Value: rem.ContextEnrichmentEventsSubject,
			},
			settings.Field{
				Label: "Events Last Days",
				Key:   "remembrances.context_enrichment_events_last_days",
				Type:  settings.FieldText,
				Value: fmt.Sprint(rem.ContextEnrichmentEventsLastDays),
			},
			// Phase 2 — LLM planner options
			settings.Field{
				Label: "Use Agent Planner",
				Key:   "remembrances.context_enrichment_use_agent_planner",
				Type:  settings.FieldToggle,
				Value: boolString(rem.ContextEnrichmentUseAgentPlanner),
			},
		)
		if rem.ContextEnrichmentUseAgentPlanner {
			fields = append(fields,
				settings.Field{
					Label: "Planner Fallback to Coder",
					Key:   "remembrances.context_enrichment_planner_fallback_to_coder",
					Type:  settings.FieldToggle,
					Value: boolString(rem.ContextEnrichmentPlannerFallbackToCoder),
				},
			)
		}
		// Agent-loop enrichment — a separate agent on the context-enricher model
		fields = append(fields,
			settings.Field{
				Label: "Agent Loop Enrichment",
				Key:   "remembrances.context_enrichment_agent_loop_enabled",
				Type:  settings.FieldToggle,
				Value: boolString(rem.ContextEnrichmentAgentLoopEnabled),
			},
		)
		if rem.ContextEnrichmentAgentLoopEnabled {
			fields = append(fields,
				settings.Field{
					Label: "Loop Timeout (s)",
					Key:   "remembrances.context_enrichment_agent_loop_timeout_seconds",
					Type:  settings.FieldText,
					Value: fmt.Sprint(rem.ContextEnrichmentAgentLoopTimeoutSeconds),
				},
				settings.Field{
					Label: "Loop Max Chars",
					Key:   "remembrances.context_enrichment_agent_loop_max_chars",
					Type:  settings.FieldText,
					Value: fmt.Sprint(rem.ContextEnrichmentAgentLoopMaxChars),
				},
				settings.Field{
					Label: "Run on Every Message",
					Key:   "remembrances.context_enrichment_agent_loop_every_message",
					Type:  settings.FieldToggle,
					Value: boolString(rem.ContextEnrichmentAgentLoopEveryMessage),
				},
				settings.Field{
					Label: "Announce in Chat",
					Key:   "remembrances.context_enrichment_agent_loop_announce",
					Type:  settings.FieldToggle,
					Value: boolString(!rem.ContextEnrichmentAgentLoopSilent),
				},
				settings.Field{
					Label: "Fallback to Search",
					Key:   "remembrances.context_enrichment_agent_loop_fallback",
					Type:  settings.FieldToggle,
					Value: boolString(!rem.ContextEnrichmentAgentLoopFallbackDisabled),
				},
				settings.Field{
					Label: "Show Loop in Chat",
					Key:   "remembrances.context_enrichment_agent_loop_show_in_chat",
					Type:  settings.FieldToggle,
					Value: boolString(!rem.ContextEnrichmentAgentLoopHiddenInChat),
				},
			)
		}
		fields = append(fields,
			settings.Field{
				Label: "Index working directory",
				Key:   "action:remembrances_index_workdir",
				Type:  settings.FieldAction,
				Value: config.WorkingDirectory(),
			},
		)
	}

	// Decision-model relevance filter for the injected context blocks.
	fields = append(fields,
		headerField("remembrances.header.decisionFilter", "Decision model relevance filter"),
		settings.Field{
			Label: "Context Relevance Filter",
			Key:   "remembrances.context_enrichment_decision_filter_enabled",
			Type:  settings.FieldToggle,
			Value: boolString(rem.ContextEnrichmentDecisionFilterEnabled),
			Hint:  "Ask the decision model which enrichment results are relevant to the prompt.",
		},
		settings.Field{
			Label: "Memory Relevance Filter",
			Key:   "remembrances.memory_context_decision_filter_enabled",
			Type:  settings.FieldToggle,
			Value: boolString(rem.MemoryContextDecisionFilterEnabled),
			Hint:  "Same filter for the memory context block.",
		},
	)
	if rem.ContextEnrichmentDecisionFilterEnabled || rem.MemoryContextDecisionFilterEnabled {
		fields = append(fields,
			settings.Field{
				Label: "Filter Threshold",
				Key:   "remembrances.context_enrichment_decision_filter_threshold",
				Type:  settings.FieldText,
				Value: strconv.FormatFloat(rem.DecisionFilterThreshold(), 'f', -1, 64),
				Hint:  "Minimum relevance probability (0-1, default 0.60).",
			},
			settings.Field{
				Label: "Filter Max Candidates",
				Key:   "remembrances.context_enrichment_decision_filter_max_candidates",
				Type:  settings.FieldText,
				Value: strconv.Itoa(rem.DecisionFilterMaxCandidates()),
				Hint:  "Candidates scored per turn (default 32).",
			},
			settings.Field{
				Label: "Filter Max Candidate Chars",
				Key:   "remembrances.context_enrichment_decision_filter_max_candidate_chars",
				Type:  settings.FieldText,
				Value: strconv.Itoa(rem.DecisionFilterMaxCandidateChars()),
				Hint:  "Characters of each candidate sent to the decision model (default 400).",
			},
			settings.Field{
				Label: "Allow Hosted Providers",
				Key:   "remembrances.context_enrichment_decision_filter_allow_hosted",
				Type:  settings.FieldToggle,
				Value: boolString(rem.ContextEnrichmentDecisionFilterAllowHosted),
				Hint:  "Off: the filter only runs with a local (Ollama) decision model, so snippets never leave your machine.",
			},
		)
		fields = append(fields, decisionModelInfoRows(cfg, "remembrances.filter.")...)
	}

	// Memory System subsection
	fields = append(fields,
		settings.Field{
			Label: "Memory system",
			Key:   "remembrances.memory.header",
			Type:  settings.FieldHeader,
		},
		settings.Field{
			Label: "Memory Enabled",
			Key:   "remembrances.memory_enabled",
			Type:  settings.FieldToggle,
			Value: boolString(rem.MemoryEnabled),
		},
		settings.Field{
			Label: "Auto-inject in context",
			Key:   "remembrances.memory_context_enrichment_enabled",
			Type:  settings.FieldToggle,
			Value: boolString(rem.MemoryContextEnrichmentEnabled),
		},
		settings.Field{
			Label: "Context max items",
			Key:   "remembrances.memory_context_max_items",
			Type:  settings.FieldText,
			Value: fmt.Sprint(rem.MemoryContextMaxItems),
		},
		settings.Field{
			Label: "Context max chars",
			Key:   "remembrances.memory_context_max_chars",
			Type:  settings.FieldText,
			Value: fmt.Sprint(rem.MemoryContextMaxChars),
		},
		settings.Field{
			Label: "Default TTL (days)",
			Key:   "remembrances.memory_default_ttl_days",
			Type:  settings.FieldText,
			Value: fmt.Sprint(rem.MemoryDefaultTTLDays),
		},
		settings.Field{
			Label: "GC interval",
			Key:   "remembrances.memory_gc_interval",
			Type:  settings.FieldText,
			Value: rem.MemoryGCInterval,
		},
	)

	validationMessage := "Configuration looks valid."
	if err := validateRemembrancesConfig(cfg, rem); err != nil {
		validationMessage = err.Error()
	}
	validationNote := infoNote("remembrances.validation", "Validation", validationMessage)
	if validationMessage != "Configuration looks valid." {
		validationNote = errorNote("remembrances.validation", "Validation", validationMessage)
	}
	fields = append(fields, validationNote)

	return settings.Section{Title: styles.RemembrancesIcon + " Remembrances", Fields: fields}
}

func buildInternalToolsSection(cfg *config.Config) settings.Section {
	it := cfg.InternalTools
	browserInstalls := llmtools.DetectInstalledBrowsers()
	browserOptions := []string{"chrome", "msedge", "chromium", "opera"}
	for _, install := range browserInstalls {
		browserOptions = ensureOption(browserOptions, install.Type)
		if !llmtools.IsRemoteBrowserType(install.Type) && strings.TrimSpace(it.BrowserExecutable) == "" && install.Type == llmtools.NormalizeBrowserType(it.BrowserType) && strings.TrimSpace(it.BrowserUserDataDir) == "" && strings.TrimSpace(install.UserDataDir) != "" {
			it.BrowserUserDataDir = install.UserDataDir
		}
	}
	fields := []settings.Field{
		headerField("internalTools.header.webSearch", "Web & search"),
		{
			Label: "Fetch Enabled",
			Key:   "internalTools.fetchEnabled",
			Type:  settings.FieldToggle,
			Value: boolString(it.FetchEnabled),
		},
		{
			Label: "Fetch Max Size (MB)",
			Key:   "internalTools.fetchMaxSizeMB",
			Type:  settings.FieldText,
			Value: fmt.Sprint(it.FetchMaxSizeMB),
		},
		{
			Label: "Brave Search Enabled",
			Key:   "internalTools.braveSearchEnabled",
			Type:  settings.FieldToggle,
			Value: boolString(it.BraveSearchEnabled),
		},
		{
			Label:  "Brave API Key",
			Key:    "internalTools.braveApiKey",
			Type:   settings.FieldText,
			Value:  it.BraveAPIKey,
			Masked: true,
		},
		{
			Label: "Perplexity Search Enabled",
			Key:   "internalTools.perplexitySearchEnabled",
			Type:  settings.FieldToggle,
			Value: boolString(it.PerplexitySearchEnabled),
		},
		{
			Label:  "Perplexity API Key",
			Key:    "internalTools.perplexityApiKey",
			Type:   settings.FieldText,
			Value:  it.PerplexityAPIKey,
			Masked: true,
		},
		{
			Label: "Exa Search Enabled",
			Key:   "internalTools.exaSearchEnabled",
			Type:  settings.FieldToggle,
			Value: boolString(it.ExaSearchEnabled),
		},
		{
			Label:  "Exa API Key",
			Key:    "internalTools.exaApiKey",
			Type:   settings.FieldText,
			Value:  it.ExaAPIKey,
			Masked: true,
		},
		{
			Label: "Sourcegraph Enabled",
			Key:   "internalTools.sourcegraphEnabled",
			Type:  settings.FieldToggle,
			Value: boolString(it.SourcegraphEnabled),
		},
		{
			Label:  "Sourcegraph Token (optional)",
			Key:    "internalTools.sourcegraphToken",
			Type:   settings.FieldText,
			Value:  it.SourcegraphToken,
			Masked: true,
		},
		{
			Label: "Context7 Enabled",
			Key:   "internalTools.context7Enabled",
			Type:  settings.FieldToggle,
			Value: boolString(it.Context7Enabled),
		},
		headerField("internalTools.header.browser", "Browser automation"),
		// --- Browser Automation ---
		{
			Label: "Browser Enabled",
			Key:   "internalTools.browserEnabled",
			Type:  settings.FieldToggle,
			Value: boolString(it.BrowserEnabled),
		},
		{
			Label:   "Browser Type",
			Key:     "internalTools.browserType",
			Type:    settings.FieldSelect,
			Value:   firstNonEmptyString(llmtools.NormalizeBrowserType(it.BrowserType), "chrome"),
			Options: browserOptions,
		},
		{
			Label: "Browser Executable",
			Key:   "internalTools.browserExecutable",
			Type:  settings.FieldText,
			Value: it.BrowserExecutable,
			Hint:  "Leave empty to auto-detect the selected browser binary.",
		},
		{
			Label: "Browser Headless",
			Key:   "internalTools.browserHeadless",
			Type:  settings.FieldToggle,
			Value: boolString(it.BrowserHeadless),
		},
		{
			Label: "Browser Timeout (s)",
			Key:   "internalTools.browserTimeout",
			Type:  settings.FieldText,
			Value: fmt.Sprint(it.BrowserTimeout),
		},
		{
			Label: "Browser User Data Dir",
			Key:   "internalTools.browserUserDataDir",
			Type:  settings.FieldText,
			Value: it.BrowserUserDataDir,
		},
		{
			Label: "Browser Max Sessions",
			Key:   "internalTools.browserMaxSessions",
			Type:  settings.FieldText,
			Value: fmt.Sprint(it.BrowserMaxSessions),
		},
		{
			Key:   "internalTools.browserInfo",
			Label: "Browser Info",
			Type:  settings.FieldNote,
			Value: browserInfoValue(browserInstalls),
		},
		headerField("internalTools.header.desktop", "Desktop controller"),
		// --- Desktop Controller ---
		{
			Label: "Desktop Enabled",
			Key:   "internalTools.desktopEnabled",
			Type:  settings.FieldToggle,
			Value: boolString(it.DesktopEnabled),
			Hint:  "Accessibility-tree based desktop automation. Can read and act on the whole desktop session.",
		},
		{
			Label:   "Desktop Backend",
			Key:     "internalTools.desktopBackend",
			Type:    settings.FieldSelect,
			Value:   firstNonEmptyString(it.DesktopBackend, "auto"),
			Options: []string{"auto", "atspi", "uia", "ax", "cdp", "null"},
		},
		{
			Label: "Desktop Allow Physical Input",
			Key:   "internalTools.desktopAllowPhysicalInput",
			Type:  settings.FieldToggle,
			Value: boolString(it.DesktopAllowPhysicalInput),
		},
		{
			Label: "Desktop Max Nodes",
			Key:   "internalTools.desktopMaxNodes",
			Type:  settings.FieldText,
			Value: fmt.Sprint(it.DesktopMaxNodes),
		},
		{
			Label: "Desktop Default Depth",
			Key:   "internalTools.desktopDefaultDepth",
			Type:  settings.FieldText,
			Value: fmt.Sprint(it.DesktopDefaultDepth),
		},
		{
			Label: "Desktop Action Timeout (s)",
			Key:   "internalTools.desktopActionTimeout",
			Type:  settings.FieldText,
			Value: fmt.Sprint(it.DesktopActionTimeout),
		},
		{
			Label: "Desktop Snapshot TTL (s)",
			Key:   "internalTools.desktopSnapshotTTL",
			Type:  settings.FieldText,
			Value: fmt.Sprint(it.DesktopSnapshotTTL),
		},
		{
			Label: "Desktop Screenshot Scale",
			Key:   "internalTools.desktopScreenshotScale",
			Type:  settings.FieldText,
			Value: fmt.Sprintf("%g", it.DesktopScreenshotScale),
		},
		{
			Label: "Desktop Allowed Apps",
			Key:   "internalTools.desktopAllowedApps",
			Type:  settings.FieldText,
			Value: strings.Join(it.DesktopAllowedApps, ", "),
			Hint:  "Comma-separated app ids/names; empty means all apps are allowed.",
		},
		{
			Label: "Desktop Denied Apps",
			Key:   "internalTools.desktopDeniedApps",
			Type:  settings.FieldText,
			Value: strings.Join(it.DesktopDeniedApps, ", "),
			Hint:  "Comma-separated app ids/names to always block.",
		},
		{
			Key:   "internalTools.info",
			Label: "Info",
			Type:  settings.FieldNote,
			Value: "Search tools are only active when their API key is configured. Env vars: BRAVE_API_KEY, PERPLEXITY_API_KEY, EXA_API_KEY",
		},
	}
	return settings.Section{
		Title:  "Tools",
		Fields: fields,
	}
}

// basicAuthUsersSummary renders the configured WebUI Access usernames. Passwords
// are never shown here; the TUI has no list editor, so users are managed from the
// Web UI panel.
func basicAuthUsersSummary(cfg *config.Config) string {
	if len(cfg.Server.BasicAuth.Users) == 0 {
		return "No users configured."
	}
	names := make([]string, 0, len(cfg.Server.BasicAuth.Users))
	for _, user := range cfg.Server.BasicAuth.Users {
		names = append(names, user.Username)
	}
	return strings.Join(names, ", ")
}

func buildServerSection(cfg *config.Config) settings.Section {
	fields := []settings.Field{
		{Label: "Enabled", Key: "server.enabled", Type: settings.FieldToggle, Value: boolString(cfg.Server.Enabled)},
		{Label: "Host", Key: "server.host", Type: settings.FieldText, Value: cfg.Server.Host},
		{Label: "Port", Key: "server.port", Type: settings.FieldText, Value: fmt.Sprint(cfg.Server.Port)},
		{Label: "Require Auth", Key: "server.requireAuth", Type: settings.FieldToggle, Value: boolString(cfg.Server.RequireAuth)},
	}

	if !cfg.Server.Enabled {
		fields = append(fields, infoNote("server.info.disabled", "Info", "API server is disabled."))
		for i := 1; i < len(fields)-1; i++ {
			fields[i].Disabled = true
		}
	}

	return settings.Section{
		Title:  "API Server",
		Fields: fields,
	}
}

func buildWebUIAccessSection(cfg *config.Config) settings.Section {
	fields := []settings.Field{
		{
			Label: "WebUI Access (Basic Auth)",
			Key:   "server.basicAuth.enabled",
			Type:  settings.FieldToggle,
			Value: boolString(cfg.Server.BasicAuth.Enabled),
			Hint:  "Ask for a username and password before reaching the API. Only applies while running on a non-localhost host.",
		},
		{
			Label:    "WebUI Access Users",
			Key:      "server.basicAuth.users",
			Type:     settings.FieldText,
			Value:    basicAuthUsersSummary(cfg),
			ReadOnly: true,
			Hint:     "Manage users from the Web UI: Settings → Services → WebUI Access.",
		},
	}

	if !cfg.Server.Enabled {
		fields = append(fields, infoNote("server.webuiAccess.info.disabled", "Info", "API server is disabled."))
		for i := range fields[:len(fields)-1] {
			fields[i].Disabled = true
		}
	}

	return settings.Section{
		Title:  "WebUI Access",
		Fields: fields,
	}
}

func buildOpenLitSection(cfg *config.Config) settings.Section {
	ol := cfg.OpenLit
	fields := []settings.Field{
		{Label: "Enabled", Key: "openlit.enabled", Type: settings.FieldToggle, Value: boolString(ol.Enabled)},
		{Label: "Endpoint", Key: "openlit.endpoint", Type: settings.FieldText, Value: ol.Endpoint},
		{Label: "Service Name", Key: "openlit.serviceName", Type: settings.FieldText, Value: ol.ServiceName},
		{Label: "Insecure TLS", Key: "openlit.insecure", Type: settings.FieldToggle, Value: boolString(ol.Insecure)},
	}
	if !ol.Enabled {
		for i := 1; i < len(fields); i++ {
			fields[i].Disabled = true
		}
	}
	return settings.Section{
		Title:  "OpenLit Observability",
		Fields: fields,
	}
}

func buildLuaSection(cfg *config.Config) settings.Section {
	fields := []settings.Field{
		{Label: "Enabled", Key: "lua.enabled", Type: settings.FieldToggle, Value: boolString(cfg.Lua.Enabled)},
		{Label: "Script Path", Key: "lua.scriptPath", Type: settings.FieldText, Value: cfg.Lua.ScriptPath},
		{Label: "Timeout", Key: "lua.timeout", Type: settings.FieldText, Value: cfg.Lua.Timeout},
		{Label: "Strict Mode", Key: "lua.strictMode", Type: settings.FieldToggle, Value: boolString(cfg.Lua.StrictMode)},
		{Label: "Hot Reload", Key: "lua.hotReload", Type: settings.FieldToggle, Value: boolString(cfg.Lua.HotReload)},
		{Label: "Log Filtered Data", Key: "lua.logFilteredData", Type: settings.FieldToggle, Value: boolString(cfg.Lua.LogFilteredData)},
	}

	if !cfg.Lua.Enabled {
		fields = append(fields, infoNote("lua.info.disabled", "Info", "Lua engine disabled."))
		for i := 1; i < len(fields)-1; i++ {
			fields[i].Disabled = true
		}
	}

	return settings.Section{
		Title:  "Lua Engine",
		Fields: fields,
	}
}

func buildMCPGatewaySection(cfg *config.Config) settings.Section {
	fields := []settings.Field{
		{Label: "Enabled", Key: "mcpGateway.enabled", Type: settings.FieldToggle, Value: boolString(cfg.MCPGateway.Enabled)},
		{Label: "Favorite Threshold", Key: "mcpGateway.favoriteThreshold", Type: settings.FieldText, Value: fmt.Sprint(cfg.MCPGateway.FavoriteThreshold)},
		{Label: "Max Favorites", Key: "mcpGateway.maxFavorites", Type: settings.FieldText, Value: fmt.Sprint(cfg.MCPGateway.MaxFavorites)},
		{Label: "Favorite Window Days", Key: "mcpGateway.favoriteWindowDays", Type: settings.FieldText, Value: fmt.Sprint(cfg.MCPGateway.FavoriteWindowDays)},
		{Label: "Decay Days", Key: "mcpGateway.decayDays", Type: settings.FieldText, Value: fmt.Sprint(cfg.MCPGateway.DecayDays)},
		{
			Key:   "mcpGateway.info",
			Label: "Info",
			Type:  settings.FieldNote,
			Value: "Tracks MCP tool usage frequency to surface favorites.",
		},
	}

	if !cfg.MCPGateway.Enabled {
		for i := 1; i < len(fields); i++ {
			fields[i].Disabled = true
		}
	}

	return settings.Section{
		Title:  "MCP Gateway",
		Fields: fields,
	}
}

func buildSnapshotsSection(cfg *config.Config) settings.Section {
	snap := cfg.Snapshots
	fields := []settings.Field{
		{
			Label: "Enabled",
			Key:   "snapshots.enabled",
			Type:  settings.FieldToggle,
			Value: boolString(snap.Enabled),
		},
		{
			Label: "Max Snapshots",
			Key:   "snapshots.maxSnapshots",
			Type:  settings.FieldText,
			Value: fmt.Sprint(snap.MaxSnapshots),
		},
		{
			Label: "Max File Size",
			Key:   "snapshots.maxFileSize",
			Type:  settings.FieldText,
			Value: snap.MaxFileSize,
		},
		{
			Label: "Exclude Patterns",
			Key:   "snapshots.excludePatterns",
			Type:  settings.FieldText,
			Value: strings.Join(snap.ExcludePatterns, ","),
		},
		{
			Label: "Auto Cleanup Days",
			Key:   "snapshots.autoCleanupDays",
			Type:  settings.FieldText,
			Value: fmt.Sprint(snap.AutoCleanupDays),
		},
		{
			Key:   "snapshots.info",
			Label: "Info",
			Type:  settings.FieldNote,
			Value: "Session file snapshots. Excluded patterns use glob syntax (comma-separated).",
		},
	}

	if !snap.Enabled {
		for i := 1; i < len(fields); i++ {
			fields[i].Disabled = true
		}
	}

	return settings.Section{
		Title:  "Snapshots",
		Fields: fields,
	}
}

func buildBashSection(cfg *config.Config) settings.Section {
	bash := cfg.Bash
	bannedDefault := "alias,curl,curlie,wget,axel,aria2c,nc,telnet,lynx,w3m,links,httpie,xh,http-prompt,chrome,firefox,safari"
	bannedValue := strings.Join(bash.BannedCommands, ",")
	allowedValue := strings.Join(bash.AllowedCommands, ",")

	return settings.Section{
		Title: "Bash",
		Fields: []settings.Field{
			{
				Label: "Output Filter",
				Key:   "bash.outputFilter",
				Type:  settings.FieldToggle,
				Value: boolString(!bash.OutputFilterDisabled),
			},
			{
				Label: "Banned Commands",
				Key:   "bash.bannedCommands",
				Type:  settings.FieldText,
				Value: bannedValue,
			},
			{
				Label: "Allowed Commands",
				Key:   "bash.allowedCommands",
				Type:  settings.FieldText,
				Value: allowedValue,
			},
			{
				Key:   "bash.defaultInfo",
				Label: "Default Banned List",
				Type:  settings.FieldNote,
				Value: bannedDefault,
			},
		},
	}
}

func buildTokenOptimizationSection(cfg *config.Config) settings.Section {
	to := cfg.TokenOptimization
	readMode := to.ReadModeDefault
	if strings.TrimSpace(readMode) == "" {
		readMode = "full"
	}
	return settings.Section{
		Title: "Token Optimization",
		Fields: []settings.Field{
			{
				// Global default only: sessions that ran /caveman or
				// /caveman-finish keep their own choice.
				Label:   "Caveman Output Brevity",
				Key:     "caveman.defaultMode",
				Type:    settings.FieldSelect,
				Options: caveman.SettingOptions(),
				Value:   caveman.Mode(cfg.CavemanDefaultMode()).String(),
				Hint:    caveman.SettingDescription,
			},
			{
				Label:   "Default Read Mode",
				Key:     "tokenOptimization.readModeDefault",
				Type:    settings.FieldSelect,
				Options: []string{"full", "auto", "signatures", "map"},
				Value:   readMode,
			},
			{
				Label: "Deduplicate Unchanged Re-reads",
				Key:   "tokenOptimization.readDedup",
				Type:  settings.FieldToggle,
				Value: boolString(!to.ReadDedupDisabled),
			},
			{
				Label: "Adaptive Auto-Mode Learning",
				Key:   "tokenOptimization.readModeLearning",
				Type:  settings.FieldToggle,
				Value: boolString(to.ReadModeLearning),
			},
			{
				// Surfaces the RTK shell-output filter (stored on Bash, not moved).
				Label: "Shell Output Compression (RTK)",
				Key:   "tokenOptimization.outputFilter",
				Type:  settings.FieldToggle,
				Value: boolString(!cfg.Bash.OutputFilterDisabled),
			},
			{
				Label: "Extra Output Filter Files",
				Key:   "tokenOptimization.outputFilterPaths",
				Type:  settings.FieldText,
				Value: strings.Join(cfg.Bash.OutputFilterPaths, ","),
			},
			{
				Label: "Build Code Property Graph",
				Key:   "tokenOptimization.buildCodeGraph",
				Type:  settings.FieldToggle,
				Value: boolString(to.BuildCodeGraph),
			},
			{
				Label: "Related-Files Hint",
				Key:   "tokenOptimization.relatedFilesHint",
				Type:  settings.FieldToggle,
				Value: boolString(to.RelatedFilesHint),
			},
			{
				Label: "Record Token-Savings Ledger",
				Key:   "tokenOptimization.savingsLedger",
				Type:  settings.FieldToggle,
				Value: boolString(!to.SavingsLedgerDisabled),
			},
		},
	}
}

func buildPersonaAutoSelectSection(cfg *config.Config) settings.Section {
	pas := cfg.PersonaAutoSelect
	return settings.Section{
		Title: "Persona Auto-Select",
		Fields: []settings.Field{
			{
				Label: "Enabled",
				Key:   "personaAutoSelect.enabled",
				Type:  settings.FieldToggle,
				Value: boolString(pas.Enabled),
			},
			{
				Label:    "Persona Path",
				Key:      "personaAutoSelect.personaPath",
				Type:     settings.FieldText,
				Value:    pas.PersonaPath,
				Disabled: !pas.Enabled,
			},
			{
				Key:       "personaAutoSelect.info",
				Label:     "Info",
				Type:      settings.FieldNote,
				Value:     "Uses agents[\"persona-selector\"] model. Falls back to mesnada.orchestrator.personaPath when empty.",
				NoteLevel: settings.NoteLevelInfo,
			},
		},
	}
}

func buildEvaluatorSection(cfg *config.Config) settings.Section {
	// Apply recommended defaults for any zero/unset values so the TUI always
	// shows meaningful values even on a fresh installation.
	eval := config.EvaluatorWithDefaults(cfg.Evaluator)

	judgeTemplateValue := eval.JudgePromptTemplate
	judgeTemplateHint := "(built-in default — leave empty to use it)"
	if eval.JudgePromptTemplate != "" {
		judgeTemplateHint = "custom template path"
	}

	fields := []settings.Field{
		headerField("evaluator.header.general", "General"),
		{
			Label: "Enabled",
			Key:   "evaluator.enabled",
			Type:  settings.FieldToggle,
			Value: boolString(eval.Enabled),
		},
		{
			Label:            "Judge Model",
			Key:              "evaluator.model",
			Type:             settings.FieldSelect,
			Value:            string(eval.Model),
			Options:          ensureOption(supportedModelOptions(cfg), string(eval.Model)),
			UseModelDialog:   true,
			ModelDialogTitle: "Select Judge Model",
		},

		{
			Label: "Alpha Weight",
			Key:   "evaluator.alphaWeight",
			Type:  settings.FieldText,
			Value: fmt.Sprintf("%.2f", eval.AlphaWeight),
			Hint:  "recommended: 0.80 (accuracy importance)",
		},
		{
			Label: "Beta Weight",
			Key:   "evaluator.betaWeight",
			Type:  settings.FieldText,
			Value: fmt.Sprintf("%.2f", eval.BetaWeight),
			Hint:  "recommended: 0.20 (token efficiency importance; α+β should sum to 1.0)",
		},
		{
			Label: "Exploration C",
			Key:   "evaluator.explorationC",
			Type:  settings.FieldText,
			Value: fmt.Sprintf("%.4f", eval.ExplorationC),
			Hint:  "recommended: 1.4142 (UCB1 exploration factor, √2)",
		},
		{
			Label: "Min Sessions UCB",
			Key:   "evaluator.minSessionsForUCB",
			Type:  settings.FieldText,
			Value: fmt.Sprint(eval.MinSessionsForUCB),
			Hint:  "recommended: 5 (min sessions before UCB selection activates)",
		},
		{
			Label: "Max Tokens Baseline",
			Key:   "evaluator.maxTokensBaseline",
			Type:  settings.FieldText,
			Value: fmt.Sprint(eval.MaxTokensBaseline),
			Hint:  "recommended: 50 (rolling window size for token efficiency)",
		},
		{
			Label: "Max Skills",
			Key:   "evaluator.maxSkills",
			Type:  settings.FieldText,
			Value: fmt.Sprint(eval.MaxSkills),
			Hint:  "recommended: 100 (max active skills in the library)",
		},
		{
			Label: "Judge Prompt Template",
			Key:   "evaluator.judgePromptTemplate",
			Type:  settings.FieldText,
			Value: judgeTemplateValue,
			Hint:  judgeTemplateHint,
		},
		{
			Label: "Async Evaluation",
			Key:   "evaluator.async",
			Type:  settings.FieldToggle,
			Value: boolString(eval.Async),
			Hint:  "recommended: true (run evaluation in background after session end)",
		},
		{
			Label: "Corrections Patterns",
			Key:   "evaluator.correctionsPatterns",
			Type:  settings.FieldText,
			Value: strings.Join(eval.CorrectionsPatterns, ","),
			Hint:  "comma-separated regexes; use single backslashes (a doubled \\\\b matches a literal backslash). `pando evaluator doctor` lints them",
		},
		{
			Label: "Idle Timeout",
			Key:   "evaluator.idleTimeout",
			Type:  settings.FieldText,
			Value: eval.IdleTimeout,
			Hint:  "recommended: 30m (a session idle this long is scored by the sweeper; Go duration)",
		},
		{
			Label: "Backfill Limit",
			Key:   "evaluator.backfillLimit",
			Type:  settings.FieldText,
			Value: fmt.Sprint(eval.BackfillLimit),
			Hint:  "recommended: 50 (old unscored sessions evaluated at startup; negative disables)",
		},
		{
			Label: "Backfill Judge",
			Key:   "evaluator.backfillJudge",
			Type:  settings.FieldToggle,
			Value: boolString(eval.BackfillJudge),
			Hint:  "default: false (also run the LLM judge on backfilled sessions)",
		},
		{
			Label: "Include Subagents",
			Key:   "evaluator.includeSubagents",
			Type:  settings.FieldToggle,
			Value: boolString(eval.IncludeSubagents),
			Hint:  "default: false (also evaluate delegated child sessions)",
		},
		headerField("evaluator.header.judge", "Judge"),
		{
			Label: "Judge High Reward",
			Key:   "evaluator.judge.highReward",
			Type:  settings.FieldText,
			Value: fmt.Sprintf("%.2f", eval.Judge.HighReward),
			Hint:  "recommended: 0.80 (judge runs for sessions scoring at or above this)",
		},
		{
			Label: "Judge Low Reward",
			Key:   "evaluator.judge.lowReward",
			Type:  settings.FieldText,
			Value: fmt.Sprintf("%.2f", eval.Judge.LowReward),
			Hint:  "recommended: 0.30 (judge also runs at or below this; the middle band is skipped)",
		},
		{
			Label: "Judge Min Turns",
			Key:   "evaluator.judge.minTurns",
			Type:  settings.FieldText,
			Value: fmt.Sprint(eval.Judge.MinTurns),
			Hint:  "recommended: 4 (min user turns for a judge call)",
		},
		{
			Label: "Judge Transcript Cap",
			Key:   "evaluator.judge.maxTranscriptTokens",
			Type:  settings.FieldText,
			Value: fmt.Sprint(eval.Judge.MaxTranscriptTokens),
			Hint:  "recommended: 6000 (tokens of transcript sent to the judge)",
		},
		{
			Label: "Judge Daily Calls",
			Key:   "evaluator.judge.dailyCalls",
			Type:  settings.FieldText,
			Value: fmt.Sprint(eval.Judge.DailyCalls),
			Hint:  "recommended: 20 (judge calls per local day; 0 = unlimited)",
		},
		{
			Label: "Judge Daily Tokens",
			Key:   "evaluator.judge.dailyTokens",
			Type:  settings.FieldText,
			Value: fmt.Sprint(eval.Judge.DailyTokens),
			Hint:  "recommended: 200000 (judge tokens per local day; 0 = unlimited)",
		},
		{
			Label: "Prompt Variants",
			Key:   "evaluator.templates.enabled",
			Type:  settings.FieldToggle,
			Value: boolString(eval.Templates.Enabled),
			Hint:  "recommended: true (A/B select .pando/prompts/variants files; inert without them)",
		},
		headerField("evaluator.header.contextTrimmer", "Context trimmer"),
		{
			Label: "Context Trimmer",
			Key:   "evaluator.contextTrimmer.enabled",
			Type:  settings.FieldToggle,
			Value: boolString(eval.ContextTrimmer.Enabled),
			Hint:  "default: false (extra LLM call per new session to filter tools; experimental)",
		},
		{
			Label: "Trimmer Min Confidence",
			Key:   "evaluator.contextTrimmer.minConfidence",
			Type:  settings.FieldText,
			Value: fmt.Sprintf("%.2f", eval.ContextTrimmer.MinConfidence),
			Hint:  "recommended: 0.70 (profiles below this confidence are ignored)",
		},
		{
			Key:   "evaluator.info",
			Label: "Info",
			Type:  settings.FieldNote,
			Value: "LLM-as-Judge self-improvement with UCB1 prompt selection. Requires a cheap/fast judge model.",
		},
	}

	if !eval.Enabled {
		for i := range fields {
			// Keep the Judge Model selectable even while the evaluator is
			// disabled so users can pick a model before turning the feature on;
			// disabling it would make the model dialog never open.
			if fields[i].Key == "evaluator.enabled" || fields[i].Key == "evaluator.model" || !fields[i].Focusable() {
				continue
			}
			fields[i].Disabled = true
		}
	}

	return settings.Section{
		Title:  "Self-Improvement",
		Fields: fields,
	}
}

func remembrancesModelsForProvider(provider string) []string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "ollama":
		return []string{"nomic-embed-text", "mxbai-embed-large", "all-minilm"}
	case "openai":
		return []string{"text-embedding-3-small", "text-embedding-3-large", "text-embedding-ada-002"}
	case "openai-compatible":
		// Common models for OpenAI-compatible endpoints (LM Studio, LocalAI, vLLM, etc.)
		return []string{"text-embedding-3-small", "text-embedding-ada-002", "nomic-embed-text", "bge-m3"}
	case "google", "gemini":
		return []string{"text-embedding-004"}
	case "anthropic", "voyage":
		return []string{"voyage-3", "voyage-3-large", "voyage-code-3"}
	default:
		return []string{}
	}
}

func remembrancesSuggestionsText(models []string) string {
	if len(models) == 0 {
		return "No suggested models available for this provider."
	}

	return strings.Join(models, ", ")
}

func supportedModelOptions(cfg *config.Config) []string {
	availableProviders := make(map[models.ModelProvider]struct{})
	for providerID, providerCfg := range cfg.Providers {
		if providerCfg.Disabled {
			continue
		}

		availableProviders[providerID] = struct{}{}
	}

	modelList := make([]models.Model, 0, len(models.SupportedModels()))
	for _, model := range models.SupportedModels() {
		if _, ok := availableProviders[model.Provider]; ok {
			modelList = append(modelList, model)
		}
	}

	sort.Slice(modelList, func(i, j int) bool {
		leftRank := providerRank(modelList[i].Provider)
		rightRank := providerRank(modelList[j].Provider)
		if leftRank != rightRank {
			return leftRank < rightRank
		}

		if modelList[i].Name != modelList[j].Name {
			return modelList[i].Name > modelList[j].Name
		}

		return modelList[i].ID < modelList[j].ID
	})

	options := make([]string, 0, len(modelList))
	for _, model := range modelList {
		options = append(options, string(model.ID))
	}

	return options
}

func providerRank(provider models.ModelProvider) int {
	rank := models.ProviderPopularity[provider]
	if rank == 0 {
		return 999
	}
	return rank
}

func ensureOption(options []string, value string) []string {
	if strings.TrimSpace(value) == "" {
		return append([]string(nil), options...)
	}

	for _, option := range options {
		if option == value {
			return append([]string(nil), options...)
		}
	}

	withValue := append([]string(nil), options...)
	return append(withValue, value)
}

func browserInfoValue(installs []llmtools.BrowserInstall) string {
	labels := make([]string, 0, len(installs))
	for _, install := range installs {
		labels = append(labels, install.Label)
	}
	if len(labels) == 0 {
		return "Detected browsers: none. Supported: Chrome, Microsoft Edge, Chromium, Opera. Tools: navigate, screenshot, get_content, evaluate, click, fill, scroll, console_logs, network, pdf"
	}
	return fmt.Sprintf("Detected browsers: %s. Tools: navigate, screenshot, get_content, evaluate, click, fill, scroll, console_logs, network, pdf", strings.Join(labels, ", "))
}

func withGroup(s settings.Section, group string) settings.Section {
	s.Group = group
	return s
}

func boolString(value bool) string {
	if value {
		return "true"
	}
	return "false"
}

// intString renders an int as a string, substituting fallback when value <= 0
// so empty/unset config values display their effective default.
func intString(value, fallback int) string {
	if value <= 0 {
		value = fallback
	}
	return strconv.Itoa(value)
}

// toolDiscoveryModeValue normalizes an empty mode to its "auto" default.
func toolDiscoveryModeValue(mode string) string {
	if strings.TrimSpace(mode) == "" {
		return "auto"
	}
	return mode
}

// delegationTimeoutString normalizes an empty resurrection timeout to "10m".
func delegationTimeoutString(timeout string) string {
	if strings.TrimSpace(timeout) == "" {
		return "10m"
	}
	return timeout
}

// warmIdleTimeoutString normalizes a warm-instance idle timeout for display,
// mapping empty to "0" (idle auto-GC disabled).
func warmIdleTimeoutString(timeout string) string {
	if strings.TrimSpace(timeout) == "" {
		return "0"
	}
	return timeout
}

// durationString normalizes a duration setting for display, showing the
// documented default when the config carries no value.
func durationString(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

// chatSidebarValue normalizes the chat info sidebar mode for display, mapping
// "off" (case-insensitive) to "off" and everything else (including empty) to
// "auto".
func chatSidebarValue(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), "off") {
		return "off"
	}
	return "auto"
}

func skillLoadStatus(loaded bool) string {
	if loaded {
		return "loaded"
	}
	return "unloaded"
}

// headersToString formats a headers map as sorted "Key:Value" pairs joined by spaces.
func headersToString(headers map[string]string) string {
	if len(headers) == 0 {
		return ""
	}
	return config.FormatHeaderPairs(headers)
}

func persistSetting(app *pandoapp.App, field settings.Field) error {
	// A key an extension has locked is refused here, before anything is
	// written or applied in memory, so a managed setting cannot be half-saved.
	// The message is deliberately generic: core knows only that the key is
	// managed, never by whom or why.
	if err := config.ErrIfLocked(field.Key); err != nil {
		return err
	}
	if path := sandboxFieldConfigPath(field.Key); path != "" && sandboxFieldLocked(field.Key) {
		return &config.LockedKeyError{Key: path}
	}

	switch {
	case field.Key == "tui.theme":
		return saveTheme(field)
	case field.Key == "tui.showHiddenFiles":
		value, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Show Hidden Files value: %w", err)
		}
		return config.UpdateShowHiddenFiles(value)
	case field.Key == "tui.nerdFonts":
		value, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Nerd Font Icons value: %w", err)
		}
		if err := config.UpdateNerdFonts(value); err != nil {
			return err
		}
		// Apply immediately so the icon set swaps without a restart.
		styles.SetNerdFonts(value)
		return nil
	case field.Key == "tui.chatSidebar":
		return config.UpdateChatSidebar(field.Value)
	case field.Key == "tui.chatSidebarMinWidth":
		value, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Chat Sidebar Min Width value: %w", err)
		}
		return config.UpdateChatSidebarMinWidth(value)
	case field.Key == "autoCompact":
		value, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid AutoCompact value: %w", err)
		}
		return config.UpdateAutoCompact(value)
	case field.Key == "contextStrategy":
		return config.UpdateContextStrategy(field.Value)
	case field.Key == "contextBudgetTokens":
		value, err := strconv.ParseInt(strings.TrimSpace(field.Value), 10, 64)
		if err != nil {
			return fmt.Errorf("invalid Context Budget value: %w", err)
		}
		return config.UpdateContextBudgetTokens(value)
	case field.Key == "toolResultClearing":
		value, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Clear Old Tool Results value: %w", err)
		}
		return config.UpdateToolResultClearing(value)
	case field.Key == "llmCache.enabled":
		value, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid LLM Cache value: %w", err)
		}
		return config.UpdateLLMCache(value)
	case field.Key == "modelsDev.enabled":
		value, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Model Catalog value: %w", err)
		}
		return config.UpdateModelsDev(value)
	case field.Key == "debug":
		value, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Debug value: %w", err)
		}
		return config.UpdateDebug(value)
	case field.Key == "skills.enabled":
		value, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Skills Enabled value: %w", err)
		}
		return config.UpdateSkillsEnabled(value)
	case strings.HasPrefix(field.Key, "skill_"):
		return saveSkill(app, field)
	case strings.HasPrefix(field.Key, "shell."):
		return saveShell(field)
	case strings.HasPrefix(field.Key, "providers."):
		return saveProvider(field)
	case strings.HasPrefix(field.Key, "agents."):
		return saveAgent(field)
	case strings.HasPrefix(field.Key, "mcpServers."):
		return saveMCPServer(field)
	case strings.HasPrefix(field.Key, "lsp."):
		return saveLSP(field)
	case strings.HasPrefix(field.Key, "mesnada."):
		return saveMesnada(field)
	case strings.HasPrefix(field.Key, "remembrances."):
		return saveRemembrances(field)
	case strings.HasPrefix(field.Key, "openlit."):
		return saveOpenLit(field)
	case strings.HasPrefix(field.Key, "telemetry."):
		return saveTelemetry(field)
	case strings.HasPrefix(field.Key, "internalTools."):
		return saveInternalTools(field)
	case field.Key == operatingModeKey:
		return saveOperatingMode(field)
	case strings.HasPrefix(field.Key, "general."):
		return saveGeneral(field)
	case strings.HasPrefix(field.Key, "permissions."):
		return savePermissions(field)
	case strings.HasPrefix(field.Key, "server."):
		return saveServer(field)
	case strings.HasPrefix(field.Key, "container."):
		return saveContainer(field)
	case strings.HasPrefix(field.Key, "lua."):
		return saveLua(field)
	case strings.HasPrefix(field.Key, "mcpGateway."):
		return saveMCPGateway(field)
	case strings.HasPrefix(field.Key, "toolDiscovery."):
		return saveToolDiscovery(field)
	case strings.HasPrefix(field.Key, "snapshots."):
		return saveSnapshots(field)
	case strings.HasPrefix(field.Key, "sandbox."):
		return saveSandbox(field)
	case strings.HasPrefix(field.Key, "bash."):
		return saveBash(field)
	case strings.HasPrefix(field.Key, "tokenOptimization."):
		return saveTokenOptimization(field)
	case strings.HasPrefix(field.Key, "caveman."):
		return saveCaveman(field)
	case strings.HasPrefix(field.Key, "evaluator."):
		return saveEvaluator(field)
	case strings.HasPrefix(field.Key, "skillsCatalog."):
		return saveSkillsCatalog(field)
	case strings.HasPrefix(field.Key, "personaAutoSelect."):
		return savePersonaAutoSelect(field)
	case strings.HasPrefix(field.Key, "modelAutoMode."):
		return saveModelAutoMode(field)
	case strings.HasPrefix(field.Key, decisionKeyPrefix):
		return saveDecisionModel(field)
	case strings.HasPrefix(field.Key, "providerAccount."):
		return saveProviderAccountField(field)
	default:
		return fmt.Errorf("unsupported setting %q", field.Key)
	}
}

func saveCaveman(field settings.Field) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	switch field.Key {
	case "caveman.defaultMode":
		mode, ok := caveman.ParseMode(field.Value)
		if !ok {
			return fmt.Errorf("invalid caveman mode %q: must be one of off, lite, full, ultra", field.Value)
		}
		cavemanCfg := cfg.Caveman
		// ModeOff is the empty string, which is how "no default" is stored.
		cavemanCfg.DefaultMode = string(mode)
		return config.UpdateCaveman(cavemanCfg)
	default:
		return fmt.Errorf("unsupported caveman setting %q", field.Key)
	}
}

func saveTokenOptimization(field settings.Field) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	to := cfg.TokenOptimization

	switch field.Key {
	case "tokenOptimization.readModeDefault":
		to.ReadModeDefault = strings.TrimSpace(field.Value)
		return config.UpdateTokenOptimization(to)
	case "tokenOptimization.readDedup":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid dedup value: %w", err)
		}
		to.ReadDedupDisabled = !enabled
		return config.UpdateTokenOptimization(to)
	case "tokenOptimization.readModeLearning":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid learning value: %w", err)
		}
		to.ReadModeLearning = enabled
		return config.UpdateTokenOptimization(to)
	case "tokenOptimization.buildCodeGraph":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid code graph value: %w", err)
		}
		to.BuildCodeGraph = enabled
		return config.UpdateTokenOptimization(to)
	case "tokenOptimization.relatedFilesHint":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid related-files hint value: %w", err)
		}
		to.RelatedFilesHint = enabled
		return config.UpdateTokenOptimization(to)
	case "tokenOptimization.savingsLedger":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid savings ledger value: %w", err)
		}
		to.SavingsLedgerDisabled = !enabled
		return config.UpdateTokenOptimization(to)
	case "tokenOptimization.outputFilter":
		// Surfaced RTK toggle — persist to Bash (not moved out of BashConfig).
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Output Filter value: %w", err)
		}
		bashCfg := cfg.Bash
		bashCfg.OutputFilterDisabled = !enabled
		return config.UpdateBash(bashCfg)
	case "tokenOptimization.outputFilterPaths":
		bashCfg := cfg.Bash
		parts := strings.Split(field.Value, ",")
		paths := make([]string, 0, len(parts))
		for _, p := range parts {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				paths = append(paths, trimmed)
			}
		}
		bashCfg.OutputFilterPaths = paths
		return config.UpdateBash(bashCfg)
	default:
		return fmt.Errorf("unsupported token optimization setting %q", field.Key)
	}
}

func saveSkill(app *pandoapp.App, field settings.Field) error {
	cfg := config.Get()
	if cfg == nil || !cfg.Skills.Enabled || app == nil || app.SkillManager == nil {
		return fmt.Errorf("skills system not enabled")
	}

	enabled, err := parseBoolValue(field.Value)
	if err != nil {
		return fmt.Errorf("invalid skill activation value: %w", err)
	}

	skillName := strings.TrimPrefix(field.Key, "skill_")
	if strings.TrimSpace(skillName) == "" {
		return fmt.Errorf("invalid skill setting key %q", field.Key)
	}

	if err := app.SkillManager.SetLoaded(skillName, enabled); err != nil {
		return fmt.Errorf("update skill %s: %w", skillName, err)
	}

	return nil
}

func saveTheme(field settings.Field) error {
	themeName := strings.TrimSpace(field.Value)
	if themeName == "" {
		return fmt.Errorf("theme cannot be empty")
	}
	if theme.GetTheme(themeName) == nil {
		return fmt.Errorf("theme %q not found", themeName)
	}

	if err := config.UpdateTheme(themeName); err != nil {
		return err
	}

	return theme.ApplyTheme(themeName)
}

func saveShell(field settings.Field) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	path := strings.TrimSpace(cfg.Shell.Path)
	args := append([]string(nil), cfg.Shell.Args...)
	switch field.Key {
	case "shell.path":
		path = strings.TrimSpace(field.Value)
	case "shell.args":
		args = strings.Fields(field.Value)
	default:
		return fmt.Errorf("unsupported shell setting %q", field.Key)
	}

	if _, err := exec.LookPath(path); err != nil {
		return fmt.Errorf("shell path %q not found: %w", path, err)
	}

	return config.UpdateShell(path, args)
}

func saveContainer(field settings.Field) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	containerCfg := cfg.Container
	switch field.Key {
	case "container.runtime":
		containerCfg.Runtime = strings.TrimSpace(strings.ToLower(field.Value))
	case "container.image":
		containerCfg.Image = strings.TrimSpace(field.Value)
	case "container.pull_policy":
		containerCfg.PullPolicy = strings.TrimSpace(strings.ToLower(field.Value))
	case "container.socket":
		containerCfg.Socket = strings.TrimSpace(field.Value)
	case "container.work_dir":
		containerCfg.WorkDir = strings.TrimSpace(field.Value)
	case "container.network":
		containerCfg.Network = strings.TrimSpace(field.Value)
	case "container.read_only":
		value, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid read_only value: %w", err)
		}
		containerCfg.ReadOnly = value
	case "container.no_new_privileges":
		value, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid no_new_privileges value: %w", err)
		}
		containerCfg.NoNewPrivileges = value
	case "container.user":
		containerCfg.User = strings.TrimSpace(field.Value)
	case "container.cpu_limit":
		containerCfg.CPULimit = strings.TrimSpace(field.Value)
	case "container.mem_limit":
		containerCfg.MemLimit = strings.TrimSpace(field.Value)
	case "container.pids_limit":
		value, err := strconv.ParseInt(strings.TrimSpace(field.Value), 10, 64)
		if err != nil {
			return fmt.Errorf("invalid pids_limit value: %w", err)
		}
		containerCfg.PidsLimit = value
	case "container.allow_env":
		containerCfg.AllowEnv = parseCSV(field.Value)
	case "container.allow_mounts":
		containerCfg.AllowMounts = parseCSV(field.Value)
	case "container.extra_env":
		containerCfg.ExtraEnv = parseCSV(field.Value)
	case "container.extra_mounts":
		containerCfg.ExtraMounts = parseCSV(field.Value)
	case "container.embedded_cache_dir":
		containerCfg.EmbeddedCacheDir = strings.TrimSpace(field.Value)
	case "container.embedded_gc_keep_n":
		value, err := strconv.Atoi(strings.TrimSpace(field.Value))
		if err != nil {
			return fmt.Errorf("invalid embedded_gc_keep_n value: %w", err)
		}
		containerCfg.EmbeddedGCKeepN = value
	default:
		return fmt.Errorf("unsupported container setting %q", field.Key)
	}

	return config.UpdateContainer(containerCfg)
}

func saveProvider(field settings.Field) error {
	parts := strings.Split(field.Key, ".")
	if len(parts) != 3 {
		return fmt.Errorf("invalid provider setting key %q", field.Key)
	}

	providerName := models.ModelProvider(parts[1])
	providerCfg := config.Get().Providers[providerName]
	switch parts[2] {
	case "apiKey":
		if providerName == models.ProviderCopilot {
			return fmt.Errorf("GitHub Copilot authenticates with GitHub OAuth; API keys are not supported")
		}
		providerCfg.APIKey = strings.TrimSpace(field.Value)
	case "baseURL":
		providerCfg.BaseURL = strings.TrimSpace(field.Value)
	case "enabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid provider enabled value: %w", err)
		}
		providerCfg.Disabled = !enabled
	default:
		return fmt.Errorf("unsupported provider field %q", parts[2])
	}

	if !providerCfg.Disabled {
		if providerName == models.ProviderOllama && strings.TrimSpace(providerCfg.BaseURL) == "" {
			return fmt.Errorf("provider %s requires a non-empty base URL when enabled", providerName)
		}
		if providerName != models.ProviderOllama && providerName != models.ProviderCopilot && strings.TrimSpace(providerCfg.APIKey) == "" {
			return fmt.Errorf("provider %s requires a non-empty API key when enabled", providerName)
		}
	}

	return config.UpdateProvider(providerName, providerCfg.APIKey, providerCfg.BaseURL, providerCfg.Disabled)
}

func saveProviderAccountField(field settings.Field) error {
	// key format: providerAccount.{id}.{fieldName}
	parts := strings.SplitN(field.Key, ".", 3)
	if len(parts) != 3 {
		return fmt.Errorf("invalid provider account setting key %q", field.Key)
	}
	id := parts[1]
	fieldName := parts[2]

	acc, ok := config.GetProviderAccount(id)
	if !ok {
		return fmt.Errorf("provider account %q not found", id)
	}

	switch fieldName {
	case "displayName":
		acc.DisplayName = strings.TrimSpace(field.Value)
	case "type":
		acc.Type = models.ModelProvider(strings.TrimSpace(field.Value))
		if acc.Type == models.ProviderCopilot {
			acc.APIKey = ""
		}
	case "apiKey":
		if acc.Type == models.ProviderCopilot {
			return fmt.Errorf("GitHub Copilot authenticates with GitHub OAuth; API keys are not supported")
		}
		acc.APIKey = strings.TrimSpace(field.Value)
	case "baseUrl":
		acc.BaseURL = strings.TrimSpace(field.Value)
	case "enabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid enabled value: %w", err)
		}
		acc.Disabled = !enabled
	default:
		return fmt.Errorf("unsupported provider account field %q", fieldName)
	}

	return config.UpdateProviderAccount(id, *acc)
}

func saveAgent(field settings.Field) error {
	parts := strings.Split(field.Key, ".")
	if len(parts) != 3 {
		return fmt.Errorf("invalid agent setting key %q", field.Key)
	}

	agentName := config.AgentName(parts[1])
	agentCfg := config.Get().Agents[agentName]

	switch parts[2] {
	case "model":
		modelID := models.ModelID(strings.TrimSpace(field.Value))
		if _, ok := models.SupportedModels()[modelID]; !ok {
			return fmt.Errorf("model %s not supported", modelID)
		}
		return config.UpdateAgentModel(agentName, modelID)
	case "maxTokens":
		v, err := strconv.ParseInt(strings.TrimSpace(field.Value), 10, 64)
		if err != nil {
			return fmt.Errorf("invalid max tokens value: %w", err)
		}
		if v < 0 {
			return fmt.Errorf("max tokens must be 0 (auto) or a positive number")
		}
		agentCfg.MaxTokens = v
	case "reasoningEffort":
		effort := strings.TrimSpace(field.Value)
		switch effort {
		case "", "low", "medium", "high":
			// valid
		default:
			return fmt.Errorf("reasoning effort must be one of: empty, low, medium, high")
		}
		agentCfg.ReasoningEffort = effort
	case "thinkingMode":
		mode := config.ThinkingMode(strings.TrimSpace(field.Value))
		switch mode {
		case "", config.ThinkingDisabled, config.ThinkingLow, config.ThinkingMedium, config.ThinkingHigh:
			// valid
		default:
			return fmt.Errorf("thinking mode must be one of: empty, disabled, low, medium, high")
		}
		agentCfg.ThinkingMode = mode
	case "useDecisionModel":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid use decision model value: %w", err)
		}
		return config.UpdateAgentUseDecisionModel(agentName, v)
	case "autoCompact":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid auto compact value: %w", err)
		}
		agentCfg.AutoCompact = &v
	case "autoCompactThreshold":
		v, err := strconv.ParseFloat(strings.TrimSpace(field.Value), 64)
		if err != nil {
			return fmt.Errorf("invalid auto compact threshold value: %w", err)
		}
		if v < 0.0 || v > 1.0 {
			return fmt.Errorf("auto compact threshold must be between 0.0 and 1.0")
		}
		agentCfg.AutoCompactThreshold = v
	default:
		return fmt.Errorf("unsupported agent field %q", parts[2])
	}

	return config.UpdateAgent(agentName, agentCfg)
}

func saveMCPServer(field settings.Field) error {
	parts := strings.Split(field.Key, ".")
	if len(parts) != 3 {
		return fmt.Errorf("invalid MCP server setting key %q", field.Key)
	}

	serverName := parts[1]
	server, ok := config.Get().MCPServers[serverName]
	if !ok {
		return fmt.Errorf("MCP server %s not found", serverName)
	}

	switch parts[2] {
	case "name":
		newName := strings.TrimSpace(field.Value)
		if newName == "" {
			return fmt.Errorf("MCP server name cannot be empty")
		}
		if newName != serverName {
			if _, exists := config.Get().MCPServers[newName]; exists {
				return fmt.Errorf("MCP server %s already exists", newName)
			}
			if err := config.UpdateMCPServer(newName, server); err != nil {
				return err
			}
			if err := config.DeleteMCPServer(serverName); err != nil {
				_ = config.DeleteMCPServer(newName)
				return err
			}
		}
		return nil
	case "command":
		server.Command = strings.TrimSpace(field.Value)
	case "args":
		server.Args = strings.Fields(field.Value)
	case "type":
		serverType := config.MCPType(strings.TrimSpace(field.Value))
		if serverType != config.MCPStdio && serverType != config.MCPSse && serverType != config.MCPStreamableHTTP {
			return fmt.Errorf("unsupported MCP server type %q", field.Value)
		}
		server.Type = serverType
		if serverType == config.MCPStdio {
			server.URL = ""
			server.Headers = nil
		} else {
			server.Command = ""
			server.Args = nil
			server.Env = nil
		}
	case "url":
		server.URL = strings.TrimSpace(field.Value)
	case "env":
		env, err := config.ParseEnvPairs(field.Value)
		if err != nil {
			return fmt.Errorf("invalid environment format: %w", err)
		}
		server.Env = env
	case "headers":
		headers, err := parseHeaders(field.Value)
		if err != nil {
			return fmt.Errorf("invalid headers format: %w", err)
		}
		server.Headers = headers
	case "authType":
		authType := config.MCPAuthType(strings.TrimSpace(field.Value))
		auth := ensureMCPAuth(&server)
		auth.Type = authType
	case "authToken":
		auth := ensureMCPAuth(&server)
		if value := secretFieldValue(field.Value); value != "" {
			auth.Token = value
		}
	case "authUsername":
		auth := ensureMCPAuth(&server)
		auth.Username = strings.TrimSpace(field.Value)
	case "authPassword":
		auth := ensureMCPAuth(&server)
		if value := secretFieldValue(field.Value); value != "" {
			auth.Password = value
		}
	case "authHeaderName":
		auth := ensureMCPAuth(&server)
		auth.HeaderName = strings.TrimSpace(field.Value)
	case "authOAuthClientID":
		auth := ensureMCPAuth(&server)
		oauth := ensureMCPOAuth(auth)
		oauth.ClientID = strings.TrimSpace(field.Value)
	case "authOAuthClientSecret":
		auth := ensureMCPAuth(&server)
		oauth := ensureMCPOAuth(auth)
		if value := secretFieldValue(field.Value); value != "" {
			oauth.ClientSecret = value
		}
	case "authOAuthScopes":
		auth := ensureMCPAuth(&server)
		oauth := ensureMCPOAuth(auth)
		oauth.Scopes = strings.Fields(field.Value)
	case "authOAuthCallbackPort":
		auth := ensureMCPAuth(&server)
		oauth := ensureMCPOAuth(auth)
		port, err := strconv.Atoi(strings.TrimSpace(field.Value))
		if err != nil {
			return fmt.Errorf("invalid OAuth callback port %q: %w", field.Value, err)
		}
		oauth.CallbackPort = port
	default:
		return fmt.Errorf("unsupported MCP server field %q", parts[2])
	}
	if server.Auth != nil {
		if err := server.Auth.Validate(); err != nil {
			return fmt.Errorf("invalid MCP auth configuration: %w", err)
		}
	}

	if server.Type == "" {
		server.Type = config.MCPStdio
	}
	if server.Type == config.MCPStdio {
		server.URL = ""
		server.Headers = nil
	} else {
		server.Command = ""
		server.Args = nil
		server.Env = nil
	}

	return config.UpdateMCPServer(serverName, server)
}

// ensureMCPAuth returns server.Auth, allocating a zero-value *config.MCPAuth
// on first use so field-by-field edits (authType, authToken, ...) always
// have somewhere to write regardless of which field the user touches first.
func ensureMCPAuth(server *config.MCPServer) *config.MCPAuth {
	if server.Auth == nil {
		server.Auth = &config.MCPAuth{}
	}
	return server.Auth
}

// ensureMCPOAuth returns auth.OAuth, allocating a zero-value
// *config.MCPOAuthConfig on first use, mirroring ensureMCPAuth.
func ensureMCPOAuth(auth *config.MCPAuth) *config.MCPOAuthConfig {
	if auth.OAuth == nil {
		auth.OAuth = &config.MCPOAuthConfig{}
	}
	return auth.OAuth
}

// secretFieldValue interprets a raw settings-field value for a secret input:
// empty means "unchanged", and the masked placeholder shown by
// buildMCPServerAuthFields (maskedSecretPlaceholder) also means "unchanged"
// so the user never has to retype a secret just to leave it untouched. Any
// other value is the new secret to store in plaintext (encrypted at rest by
// config.UpdateMCPServer's persistence path).
func secretFieldValue(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.HasPrefix(trimmed, "••••") {
		return ""
	}
	return trimmed
}

func saveLSP(field settings.Field) error {
	parts := strings.Split(field.Key, ".")
	if len(parts) != 3 {
		return fmt.Errorf("invalid LSP setting key %q", field.Key)
	}

	if parts[1] == "settings" {
		return saveLSPActivation(parts[2], field.Value)
	}

	language := parts[1]
	lspCfg, ok := config.Get().LSP[language]
	if !ok {
		return fmt.Errorf("LSP %s not found", language)
	}

	switch parts[2] {
	case "language":
		newLanguage := strings.TrimSpace(field.Value)
		if newLanguage == "" {
			return fmt.Errorf("LSP language cannot be empty")
		}
		if newLanguage != language {
			if _, exists := config.Get().LSP[newLanguage]; exists {
				return fmt.Errorf("LSP %s already exists", newLanguage)
			}
			if err := config.UpdateLSP(newLanguage, lspCfg); err != nil {
				return err
			}
			if err := config.DeleteLSP(language); err != nil {
				_ = config.DeleteLSP(newLanguage)
				return err
			}
		}
		return nil
	case "command":
		lspCfg.Command = strings.TrimSpace(field.Value)
	case "args":
		lspCfg.Args = strings.Fields(field.Value)
	case "languages":
		lspCfg.Languages = strings.Fields(field.Value)
	case "filenames":
		lspCfg.Filenames = strings.Fields(field.Value)
	case "enabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid LSP enabled value: %w", err)
		}
		lspCfg.Disabled = !enabled
	case "autostart":
		autostart, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid LSP autostart value: %w", err)
		}
		lspCfg.Autostart = autostart
	case "status", "info":
		// Read-only informational fields; nothing to persist.
		return nil
	default:
		return fmt.Errorf("unsupported LSP field %q", parts[2])
	}

	return config.UpdateLSP(language, lspCfg)
}

// saveLSPActivation persists one of the global on-demand knobs, leaving the
// others as they are.
func saveLSPActivation(key, value string) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	settingsValue := cfg.LSPActivationSettings()

	switch key {
	case "autoactivate":
		enabled, err := parseBoolValue(value)
		if err != nil {
			return fmt.Errorf("invalid on-demand activation value: %w", err)
		}
		settingsValue.AutoActivate = enabled
	case "activateon":
		settingsValue.ActivateOn = strings.TrimSpace(value)
	case "autoinstall":
		enabled, err := parseBoolValue(value)
		if err != nil {
			return fmt.Errorf("invalid auto-install value: %w", err)
		}
		settingsValue.AutoInstall = enabled
	case "runner":
		settingsValue.Runner = strings.TrimSpace(value)
	case "startuptimeout":
		settingsValue.StartupTimeout = strings.TrimSpace(value)
	case "installtimeout":
		settingsValue.InstallTimeout = strings.TrimSpace(value)
	default:
		return fmt.Errorf("unsupported LSP setting %q", key)
	}

	return config.UpdateLSPActivation(settingsValue)
}

// mesnadaEngineKeyPrefix prefixes the per-engine enable toggles of the Mesnada
// section ("mesnada.engine.<name>").
const mesnadaEngineKeyPrefix = "mesnada.engine."

// maxDepthField is the delegation nesting cap input. When nested subagents are
// disallowed the cap is fixed at 1, so the input is shown disabled and marked as
// overridden instead of displaying a value that is not enforced.
func maxDepthField(cfg *config.Config) settings.Field {
	f := settings.Field{
		Label: "Max Delegation Levels",
		Key:   "mesnada.delegation.maxDepth",
		Type:  settings.FieldText,
		Value: intString(cfg.Mesnada.Delegation.MaxDepth, 3),
		Hint:  "1 = subagents cannot launch other subagents (min 1)",
	}
	if !cfg.Mesnada.Delegation.NestedSubagentsAllowed() {
		f.Disabled = true
		f.Hint = "Overridden: subagents cannot launch subagents (effective limit 1)"
	}
	return f
}

// mesnadaEngineFields lists every subagent engine with an enable toggle, so a
// subagent cannot call an installed CLI the user does not want used. Pando's own
// engines are shown locked ("Built-in"); engines whose binary is not on PATH
// stay toggleable but say so in the hint.
func mesnadaEngineFields(app *pandoapp.App, cfg *config.Config) []settings.Field {
	var custom []engines.CustomEngine
	if app != nil && app.MesnadaOrchestrator != nil {
		for _, info := range app.MesnadaOrchestrator.CustomEngineInfos() {
			custom = append(custom, engines.CustomEngine{Name: info.Name, Command: info.Command})
		}
	}
	statuses := engines.Detect(custom, cfg.Mesnada.Orchestrator.DisabledEngines)
	fields := []settings.Field{headerField("mesnada.header.engines", "Subagent engines")}
	for _, st := range statuses {
		f := settings.Field{
			Label: st.Label + " (" + st.Name + ")",
			Key:   mesnadaEngineKeyPrefix + st.Name,
			Type:  settings.FieldToggle,
			Value: boolString(st.Enabled),
		}
		switch {
		case st.Locked:
			f.Disabled = true
			f.Hint = "Built-in: always enabled"
		case st.Installed:
			f.Hint = "Installed: " + st.Path
		case st.Binary != "":
			f.Hint = "Not installed (" + st.Binary + " not found on PATH)"
		default:
			f.Hint = "Not detected (agent configured separately)"
		}
		fields = append(fields, f)
	}
	return fields
}

// saveMesnadaEngineToggle enables or disables one subagent engine. The change is
// read live by every spawn path, so it applies without a restart.
func saveMesnadaEngineToggle(field settings.Field) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	name := strings.TrimPrefix(field.Key, mesnadaEngineKeyPrefix)
	if engines.IsNative(name) {
		return fmt.Errorf("engine %q is built in and cannot be disabled", name)
	}
	enabled, err := parseBoolValue(field.Value)
	if err != nil {
		return fmt.Errorf("invalid engine toggle value: %w", err)
	}
	orch := cfg.Mesnada.Orchestrator
	disabled := make([]string, 0, len(orch.DisabledEngines)+1)
	for _, d := range orch.DisabledEngines {
		if engines.Normalize(d) != engines.Normalize(name) {
			disabled = append(disabled, d)
		}
	}
	if !enabled {
		disabled = append(disabled, name)
	}
	orch.DisabledEngines = disabled
	return config.UpdateMesnadaOrchestrator(orch)
}

func saveMesnada(field settings.Field) error {
	if strings.HasPrefix(field.Key, mesnadaEngineKeyPrefix) {
		return saveMesnadaEngineToggle(field)
	}
	// Every delegation key is persisted by the dedicated delegation writer.
	if strings.HasPrefix(field.Key, "mesnada.delegation.") {
		return saveMesnadaDelegation(field)
	}

	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	mesnadaCfg := cfg.Mesnada
	switch field.Key {
	case "mesnada.enabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Mesnada enabled value: %w", err)
		}
		mesnadaCfg.Enabled = enabled
	case "mesnada.server.host":
		host := strings.TrimSpace(field.Value)
		if host == "" {
			return fmt.Errorf("Mesnada server host cannot be empty")
		}
		mesnadaCfg.Server.Host = host
	case "mesnada.server.port":
		port, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Mesnada server port: %w", err)
		}
		if port < 1 || port > 65535 {
			return fmt.Errorf("Mesnada server port must be between 1 and 65535")
		}
		mesnadaCfg.Server.Port = port
	case "mesnada.orchestrator.maxParallel":
		maxParallel, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Mesnada max parallel value: %w", err)
		}
		if maxParallel < 1 {
			return fmt.Errorf("Mesnada max parallel must be greater than zero")
		}
		mesnadaCfg.Orchestrator.MaxParallel = maxParallel
	case "mesnada.orchestrator.maxPerEngine":
		maxPerEngine, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Mesnada max per engine value: %w", err)
		}
		if maxPerEngine < 0 {
			return fmt.Errorf("Mesnada max per engine must be >= 0")
		}
		mesnadaCfg.Orchestrator.MaxPerEngine = maxPerEngine
	case "mesnada.orchestrator.claimTtl":
		ttl := strings.TrimSpace(field.Value)
		if _, err := time.ParseDuration(ttl); err != nil {
			return fmt.Errorf("invalid Mesnada claim TTL (e.g. 2m, 30s): %w", err)
		}
		mesnadaCfg.Orchestrator.ClaimTTL = ttl
	case "mesnada.orchestrator.dispatchInterval":
		interval := strings.TrimSpace(field.Value)
		if _, err := time.ParseDuration(interval); err != nil {
			return fmt.Errorf("invalid Mesnada dispatch interval (e.g. 10s, 1m): %w", err)
		}
		mesnadaCfg.Orchestrator.DispatchInterval = interval
	case "mesnada.orchestrator.defaultEngine":
		engine := strings.TrimSpace(field.Value)
		if engine == "" {
			return fmt.Errorf("Mesnada default engine cannot be empty")
		}
		mesnadaCfg.Orchestrator.DefaultEngine = engine
	case "mesnada.orchestrator.personaPath":
		mesnadaCfg.Orchestrator.PersonaPath = strings.TrimSpace(field.Value)
	case "mesnada.orchestrator.enginesDir":
		mesnadaCfg.Orchestrator.EnginesDir = strings.TrimSpace(field.Value)
	case "mesnada.acp.enabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Mesnada ACP enabled value: %w", err)
		}
		mesnadaCfg.ACP.Enabled = enabled
	case "mesnada.acp.autoPermission":
		autoPermission, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Mesnada ACP auto permission value: %w", err)
		}
		mesnadaCfg.ACP.AutoPermission = autoPermission
	case "mesnada.orchestrator.storePath":
		mesnadaCfg.Orchestrator.StorePath = strings.TrimSpace(field.Value)
	case "mesnada.orchestrator.logDir":
		mesnadaCfg.Orchestrator.LogDir = strings.TrimSpace(field.Value)
	case "mesnada.orchestrator.defaultModel":
		mesnadaCfg.Orchestrator.DefaultModel = strings.TrimSpace(field.Value)
	case "mesnada.orchestrator.defaultMcpConfig":
		mesnadaCfg.Orchestrator.DefaultMCPConfig = strings.TrimSpace(field.Value)
	case "mesnada.acp.defaultAgent":
		mesnadaCfg.ACP.DefaultAgent = strings.TrimSpace(field.Value)
	case "mesnada.acp.server.enabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid ACP server enabled value: %w", err)
		}
		mesnadaCfg.ACP.Server.Enabled = enabled
	case "mesnada.acp.server.transports":
		mesnadaCfg.ACP.Server.Transports = parseCSV(field.Value)
	case "mesnada.acp.server.host":
		host := strings.TrimSpace(field.Value)
		if host == "" {
			return fmt.Errorf("ACP server host cannot be empty")
		}
		mesnadaCfg.ACP.Server.Host = host
	case "mesnada.acp.server.port":
		port, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid ACP server port: %w", err)
		}
		if port < 1 || port > 65535 {
			return fmt.Errorf("ACP server port must be between 1 and 65535")
		}
		mesnadaCfg.ACP.Server.Port = port
	case "mesnada.acp.server.maxSessions":
		maxSessions, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid ACP server max sessions: %w", err)
		}
		if maxSessions < 1 {
			return fmt.Errorf("ACP server max sessions must be greater than zero")
		}
		mesnadaCfg.ACP.Server.MaxSessions = maxSessions
	case "mesnada.acp.server.sessionTimeout":
		timeout := strings.TrimSpace(field.Value)
		if timeout == "" {
			return fmt.Errorf("ACP server session timeout cannot be empty")
		}
		mesnadaCfg.ACP.Server.SessionTimeout = timeout
	case "mesnada.acp.server.requireAuth":
		requireAuth, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid ACP server require auth value: %w", err)
		}
		mesnadaCfg.ACP.Server.RequireAuth = requireAuth
	default:
		return fmt.Errorf("unsupported Mesnada setting %q", field.Key)
	}

	return config.UpdateMesnada(mesnadaCfg)
}

// saveMesnadaDelegation persists a single delegation field via the dedicated
// UpdateMesnadaDelegation helper (separate config writer from UpdateMesnada).
func saveMesnadaDelegation(field settings.Field) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	del := cfg.Mesnada.Delegation
	switch field.Key {
	case "mesnada.delegation.enabled":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Delegation enabled value: %w", err)
		}
		del.Enabled = v
	case "mesnada.delegation.injectIntoLiveLoop":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Delegation inject-into-live-loop value: %w", err)
		}
		del.InjectIntoLiveLoop = v
	case "mesnada.delegation.resurrectIdleLoop":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Delegation resurrect-idle-loop value: %w", err)
		}
		del.ResurrectIdleLoop = v
	case "mesnada.delegation.synthesizeFallback":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Delegation synthesize-fallback value: %w", err)
		}
		del.SynthesizeFallback = v
	case "mesnada.delegation.maxResurrections":
		v, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Delegation max resurrections: %w", err)
		}
		if v < 0 {
			return fmt.Errorf("Delegation max resurrections must be >= 0")
		}
		del.MaxResurrections = v
	case "mesnada.delegation.maxDepth":
		v, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Delegation max depth: %w", err)
		}
		if v < 1 {
			return fmt.Errorf("Max delegation levels must be >= 1 (1 = subagents cannot launch other subagents)")
		}
		del.MaxDepth = v
	case "mesnada.delegation.allowNestedSubagents":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Delegation allow-nested-subagents value: %w", err)
		}
		del.AllowNestedSubagents = &v
	case "mesnada.delegation.maxConcurrent":
		v, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Delegation max concurrent: %w", err)
		}
		if v < 0 {
			return fmt.Errorf("Delegation max concurrent must be >= 0")
		}
		del.MaxConcurrent = v
	case "mesnada.delegation.resurrectionTimeout":
		timeout := strings.TrimSpace(field.Value)
		if _, err := time.ParseDuration(timeout); err != nil {
			return fmt.Errorf("invalid Delegation resurrection timeout (e.g. 10m, 1h): %w", err)
		}
		del.ResurrectionTimeout = timeout
	case "mesnada.delegation.reuseWarmInstances":
		v, err := strconv.ParseBool(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Delegation reuse-warm-instances value: %w", err)
		}
		del.ReuseWarmInstances = v
	case "mesnada.delegation.autoStartWarmInstance":
		v, err := strconv.ParseBool(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Delegation auto-start-warm-instance value: %w", err)
		}
		del.AutoStartWarmInstance = v
	case "mesnada.delegation.warmInstanceIdleTimeout":
		timeout := strings.TrimSpace(field.Value)
		if timeout == "" {
			timeout = "0"
		}
		if _, err := time.ParseDuration(timeout); err != nil {
			return fmt.Errorf("invalid Delegation warm-instance idle timeout (0 to disable, e.g. 10m, 1h): %w", err)
		}
		del.WarmInstanceIdleTimeout = timeout
	case "mesnada.delegation.warmQueueDepth":
		v, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Delegation warm queue depth: %w", err)
		}
		if v < 0 {
			return fmt.Errorf("Delegation warm queue depth must be >= 0")
		}
		del.WarmQueueDepth = v
	case "mesnada.delegation.allowExternalWarmTargets":
		v, err := strconv.ParseBool(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Delegation allow-external-warm-targets value: %w", err)
		}
		del.AllowExternalWarmTargets = v
	case "mesnada.delegation.acceptDelegations":
		v, err := strconv.ParseBool(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Delegation accept-delegations value: %w", err)
		}
		del.AcceptDelegations = v
	// The two switches below are shown as positive toggles but stored inverted,
	// so their zero value keeps the safe (active) behaviour.
	case "mesnada.delegation.conclusionGate":
		v, err := strconv.ParseBool(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Delegation conclusion-gate value: %w", err)
		}
		del.ConclusionGateDisabled = !v
	case "mesnada.delegation.breaker":
		v, err := strconv.ParseBool(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Delegation circuit-breaker value: %w", err)
		}
		del.BreakerDisabled = !v
	case "mesnada.delegation.maxTaskRetries":
		v, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Delegation max task retries: %w", err)
		}
		if v < 0 {
			return fmt.Errorf("Delegation max task retries must be >= 0")
		}
		del.MaxTaskRetries = v
	case "mesnada.delegation.rateLimitCooldown":
		cooldown := strings.TrimSpace(field.Value)
		if _, err := time.ParseDuration(cooldown); err != nil {
			return fmt.Errorf("invalid Delegation rate-limit cooldown (e.g. 5m, 30s): %w", err)
		}
		del.RateLimitCooldown = cooldown
	case "mesnada.delegation.recentSuccessWindow":
		window := strings.TrimSpace(field.Value)
		if _, err := time.ParseDuration(window); err != nil {
			return fmt.Errorf("invalid Delegation recent-success window (e.g. 2m, 30s): %w", err)
		}
		del.RecentSuccessWindow = window
	case "mesnada.delegation.eventLog":
		v, err := strconv.ParseBool(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Delegation event-log value: %w", err)
		}
		del.EventLogDisabled = !v
	case "mesnada.delegation.eventLogMaxEntries":
		v, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Delegation event-log max entries: %w", err)
		}
		if v < 0 {
			return fmt.Errorf("Delegation event-log max entries must be >= 0")
		}
		del.EventLogMaxEntries = v
	default:
		return fmt.Errorf("unsupported Delegation setting %q", field.Key)
	}

	return config.UpdateMesnadaDelegation(del)
}

func saveRemembrances(field settings.Field) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	remCfg := cfg.Remembrances
	switch field.Key {
	case "remembrances.enabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Remembrances enabled value: %w", err)
		}
		remCfg.Enabled = enabled
	case "remembrances.use_same_model":
		useSameModel, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Remembrances same-model value: %w", err)
		}
		remCfg.UseSameModel = useSameModel
	case "remembrances.document_embedding_provider":
		remCfg.DocumentEmbeddingProvider = strings.TrimSpace(field.Value)
		if defaultModel := embeddings.GetDefaultModel(remCfg.DocumentEmbeddingProvider); defaultModel != "" {
			remCfg.DocumentEmbeddingModel = defaultModel
		}
	case "remembrances.document_embedding_model":
		remCfg.DocumentEmbeddingModel = strings.TrimSpace(field.Value)
	case "remembrances.code_embedding_provider":
		remCfg.CodeEmbeddingProvider = strings.TrimSpace(field.Value)
		if defaultModel := embeddings.GetDefaultModel(remCfg.CodeEmbeddingProvider); defaultModel != "" {
			remCfg.CodeEmbeddingModel = defaultModel
		}
	case "remembrances.code_embedding_model":
		remCfg.CodeEmbeddingModel = strings.TrimSpace(field.Value)
	case "remembrances.document_embedding_base_url":
		remCfg.DocumentEmbeddingBaseURL = strings.TrimSpace(field.Value)
	case "remembrances.document_embedding_api_key":
		remCfg.DocumentEmbeddingAPIKey = strings.TrimSpace(field.Value)
	case "remembrances.code_embedding_base_url":
		remCfg.CodeEmbeddingBaseURL = strings.TrimSpace(field.Value)
	case "remembrances.code_embedding_api_key":
		remCfg.CodeEmbeddingAPIKey = strings.TrimSpace(field.Value)
	case "remembrances.kb_path":
		remCfg.KBPath = strings.TrimSpace(field.Value)
	case "remembrances.kb_watch":
		watch, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid KB watch value: %w", err)
		}
		remCfg.KBWatch = watch
	case "remembrances.kb_auto_import":
		autoImport, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid KB auto import value: %w", err)
		}
		remCfg.KBAutoImport = autoImport
	case "remembrances.kb_convert_documents":
		convertDocs, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid KB convert documents value: %w", err)
		}
		remCfg.KBConvertDocuments = convertDocs
	case "remembrances.kb_wiki_links":
		wikiLinks, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid KB wiki links value: %w", err)
		}
		remCfg.KBWikiLinks = wikiLinks
	case "remembrances.auto_index_sessions":
		autoIndex, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid auto index sessions value: %w", err)
		}
		remCfg.AutoIndexSessions = autoIndex
	case "remembrances.chunk_size":
		size, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid chunk size: %w", err)
		}
		if size < 100 || size > 10000 {
			return fmt.Errorf("chunk size must be between 100 and 10000")
		}
		remCfg.ChunkSize = size
	case "remembrances.chunk_overlap":
		overlap, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid chunk overlap: %w", err)
		}
		if overlap < 0 || overlap > 1000 {
			return fmt.Errorf("chunk overlap must be between 0 and 1000")
		}
		remCfg.ChunkOverlap = overlap
	case "remembrances.index_workers":
		workers, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid index workers: %w", err)
		}
		if workers < 1 || workers > 32 {
			return fmt.Errorf("index workers must be between 1 and 32")
		}
		remCfg.IndexWorkers = workers
	case "remembrances.context_enrichment_enabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid context enrichment enabled value: %w", err)
		}
		remCfg.ContextEnrichmentEnabled = enabled
	case "remembrances.context_enrichment_code_project":
		remCfg.ContextEnrichmentCodeProject = strings.TrimSpace(field.Value)
	case "remembrances.context_enrichment_kb_results":
		n, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid KB results value: %w", err)
		}
		if n < 1 || n > 20 {
			return fmt.Errorf("KB results must be between 1 and 20")
		}
		remCfg.ContextEnrichmentKBResults = n
	case "remembrances.context_enrichment_code_results":
		n, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid code results value: %w", err)
		}
		if n < 1 || n > 20 {
			return fmt.Errorf("code results must be between 1 and 20")
		}
		remCfg.ContextEnrichmentCodeResults = n
	case "remembrances.context_enrichment_events_results":
		n, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid events results value: %w", err)
		}
		if n < 1 || n > 20 {
			return fmt.Errorf("events results must be between 1 and 20")
		}
		remCfg.ContextEnrichmentEventsResults = n
	case "remembrances.context_enrichment_events_subject":
		remCfg.ContextEnrichmentEventsSubject = strings.TrimSpace(field.Value)
	case "remembrances.context_enrichment_events_last_days":
		n, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid events last days value: %w", err)
		}
		if n < 1 || n > 365 {
			return fmt.Errorf("events last days must be between 1 and 365")
		}
		remCfg.ContextEnrichmentEventsLastDays = n
	case "remembrances.context_enrichment_use_agent_planner":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid use agent planner value: %w", err)
		}
		remCfg.ContextEnrichmentUseAgentPlanner = v
	case "remembrances.context_enrichment_planner_fallback_to_coder":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid planner fallback to coder value: %w", err)
		}
		remCfg.ContextEnrichmentPlannerFallbackToCoder = v
	case "remembrances.context_enrichment_agent_loop_enabled":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid agent loop enrichment value: %w", err)
		}
		remCfg.ContextEnrichmentAgentLoopEnabled = v
	case "remembrances.context_enrichment_agent_loop_timeout_seconds":
		n, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid loop timeout value: %w", err)
		}
		if n < 5 || n > 600 {
			return fmt.Errorf("loop timeout must be between 5 and 600 seconds")
		}
		remCfg.ContextEnrichmentAgentLoopTimeoutSeconds = n
	case "remembrances.context_enrichment_agent_loop_max_chars":
		n, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid loop max chars value: %w", err)
		}
		if n < 200 || n > 100000 {
			return fmt.Errorf("loop max chars must be between 200 and 100000")
		}
		remCfg.ContextEnrichmentAgentLoopMaxChars = n
	case "remembrances.context_enrichment_agent_loop_every_message":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid loop every message value: %w", err)
		}
		remCfg.ContextEnrichmentAgentLoopEveryMessage = v
	case "remembrances.context_enrichment_agent_loop_announce":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid loop announce value: %w", err)
		}
		remCfg.ContextEnrichmentAgentLoopSilent = !v
	case "remembrances.context_enrichment_agent_loop_fallback":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid loop fallback value: %w", err)
		}
		remCfg.ContextEnrichmentAgentLoopFallbackDisabled = !v
	case "remembrances.context_enrichment_agent_loop_show_in_chat":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid loop visibility value: %w", err)
		}
		remCfg.ContextEnrichmentAgentLoopHiddenInChat = !v
	// Memory System fields
	case "remembrances.context_enrichment_decision_filter_enabled":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid context relevance filter value: %w", err)
		}
		remCfg.ContextEnrichmentDecisionFilterEnabled = v
	case "remembrances.memory_context_decision_filter_enabled":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid memory relevance filter value: %w", err)
		}
		remCfg.MemoryContextDecisionFilterEnabled = v
	case "remembrances.context_enrichment_decision_filter_threshold":
		v, err := parseFloatValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid filter threshold: %w", err)
		}
		remCfg.ContextEnrichmentDecisionFilterThreshold = v
	case "remembrances.context_enrichment_decision_filter_max_candidates":
		n, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid filter max candidates: %w", err)
		}
		remCfg.ContextEnrichmentDecisionFilterMaxCandidates = n
	case "remembrances.context_enrichment_decision_filter_max_candidate_chars":
		n, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid filter max candidate chars: %w", err)
		}
		remCfg.ContextEnrichmentDecisionFilterMaxCandidateChars = n
	case "remembrances.context_enrichment_decision_filter_allow_hosted":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid allow hosted value: %w", err)
		}
		remCfg.ContextEnrichmentDecisionFilterAllowHosted = v
	case "remembrances.memory.header":
		// read-only header — no-op
	case "remembrances.memory_enabled":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid memory enabled value: %w", err)
		}
		remCfg.MemoryEnabled = v
	case "remembrances.memory_context_enrichment_enabled":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid memory context enrichment enabled value: %w", err)
		}
		remCfg.MemoryContextEnrichmentEnabled = v
	case "remembrances.memory_context_max_items":
		n, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid memory context max items: %w", err)
		}
		if n < 1 || n > 100 {
			return fmt.Errorf("memory context max items must be between 1 and 100")
		}
		remCfg.MemoryContextMaxItems = n
	case "remembrances.memory_context_max_chars":
		n, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid memory context max chars: %w", err)
		}
		if n < 100 {
			return fmt.Errorf("memory context max chars must be at least 100")
		}
		remCfg.MemoryContextMaxChars = n
	case "remembrances.memory_default_ttl_days":
		n, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid memory default TTL days: %w", err)
		}
		if n < 0 {
			return fmt.Errorf("memory default TTL days cannot be negative")
		}
		remCfg.MemoryDefaultTTLDays = n
	case "remembrances.memory_gc_interval":
		remCfg.MemoryGCInterval = strings.TrimSpace(field.Value)
	default:
		return fmt.Errorf("unsupported Remembrances setting %q", field.Key)
	}

	remCfg = normalizeRemembrancesConfig(remCfg)
	if err := validateRemembrancesConfig(cfg, remCfg); err != nil {
		return err
	}

	return config.UpdateRemembrances(remCfg)
}

func saveInternalTools(field settings.Field) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	itCfg := cfg.InternalTools
	switch field.Key {
	case "internalTools.fetchEnabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Fetch Enabled value: %w", err)
		}
		itCfg.FetchEnabled = enabled
	case "internalTools.fetchMaxSizeMB":
		size, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Fetch Max Size value: %w", err)
		}
		if size < 1 {
			return fmt.Errorf("fetch max size must be greater than zero")
		}
		itCfg.FetchMaxSizeMB = size
	case "internalTools.braveSearchEnabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Brave Search Enabled value: %w", err)
		}
		itCfg.BraveSearchEnabled = enabled
	case "internalTools.braveApiKey":
		itCfg.BraveAPIKey = strings.TrimSpace(field.Value)
	case "internalTools.perplexitySearchEnabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Perplexity Search Enabled value: %w", err)
		}
		itCfg.PerplexitySearchEnabled = enabled
	case "internalTools.perplexityApiKey":
		itCfg.PerplexityAPIKey = strings.TrimSpace(field.Value)
	case "internalTools.exaSearchEnabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Exa Search Enabled value: %w", err)
		}
		itCfg.ExaSearchEnabled = enabled
	case "internalTools.exaApiKey":
		itCfg.ExaAPIKey = strings.TrimSpace(field.Value)
	case "internalTools.sourcegraphEnabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Sourcegraph Enabled value: %w", err)
		}
		itCfg.SourcegraphEnabled = enabled
	case "internalTools.sourcegraphToken":
		itCfg.SourcegraphToken = strings.TrimSpace(field.Value)
	case "internalTools.context7Enabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Context7 Enabled value: %w", err)
		}
		itCfg.Context7Enabled = enabled
	case "internalTools.browserEnabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Browser Enabled value: %w", err)
		}
		itCfg.BrowserEnabled = enabled
	case "internalTools.browserType":
		itCfg.BrowserType = llmtools.NormalizeBrowserType(field.Value)
		if install, ok := llmtools.ResolveBrowserInstall(itCfg.BrowserType, ""); ok && strings.TrimSpace(itCfg.BrowserExecutable) == "" {
			itCfg.BrowserExecutable = install.Executable
			if !llmtools.IsRemoteBrowserType(itCfg.BrowserType) && strings.TrimSpace(itCfg.BrowserUserDataDir) == "" {
				itCfg.BrowserUserDataDir = install.UserDataDir
			}
		}
	case "internalTools.browserExecutable":
		itCfg.BrowserExecutable = strings.TrimSpace(field.Value)
	case "internalTools.browserHeadless":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Browser Headless value: %w", err)
		}
		itCfg.BrowserHeadless = enabled
	case "internalTools.browserTimeout":
		timeout, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Browser Timeout value: %w", err)
		}
		if timeout < 5 || timeout > 300 {
			return fmt.Errorf("browser timeout must be between 5 and 300 seconds")
		}
		itCfg.BrowserTimeout = timeout
	case "internalTools.browserUserDataDir":
		itCfg.BrowserUserDataDir = strings.TrimSpace(field.Value)
	case "internalTools.browserMaxSessions":
		maxSessions, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Browser Max Sessions value: %w", err)
		}
		if maxSessions < 1 || maxSessions > 10 {
			return fmt.Errorf("browser max sessions must be between 1 and 10")
		}
		itCfg.BrowserMaxSessions = maxSessions
	case "internalTools.browserInfo":
		// read-only informational field, nothing to save
		return nil
	case "internalTools.desktopEnabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Desktop Enabled value: %w", err)
		}
		itCfg.DesktopEnabled = enabled
	case "internalTools.desktopBackend":
		backend := strings.TrimSpace(field.Value)
		if backend == "" {
			backend = "auto"
		}
		itCfg.DesktopBackend = backend
	case "internalTools.desktopAllowPhysicalInput":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Desktop Allow Physical Input value: %w", err)
		}
		itCfg.DesktopAllowPhysicalInput = enabled
	case "internalTools.desktopMaxNodes":
		n, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Desktop Max Nodes value: %w", err)
		}
		if n < 1 {
			return fmt.Errorf("desktop max nodes must be greater than zero")
		}
		itCfg.DesktopMaxNodes = n
	case "internalTools.desktopDefaultDepth":
		n, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Desktop Default Depth value: %w", err)
		}
		if n < 1 {
			return fmt.Errorf("desktop default depth must be greater than zero")
		}
		itCfg.DesktopDefaultDepth = n
	case "internalTools.desktopActionTimeout":
		n, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Desktop Action Timeout value: %w", err)
		}
		if n < 1 {
			return fmt.Errorf("desktop action timeout must be greater than zero")
		}
		itCfg.DesktopActionTimeout = n
	case "internalTools.desktopSnapshotTTL":
		n, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Desktop Snapshot TTL value: %w", err)
		}
		if n < 1 {
			return fmt.Errorf("desktop snapshot TTL must be greater than zero")
		}
		itCfg.DesktopSnapshotTTL = n
	case "internalTools.desktopScreenshotScale":
		f, err := parseFloatValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Desktop Screenshot Scale value: %w", err)
		}
		if f <= 0 {
			return fmt.Errorf("desktop screenshot scale must be greater than zero")
		}
		itCfg.DesktopScreenshotScale = f
	case "internalTools.desktopAllowedApps":
		itCfg.DesktopAllowedApps = splitCommaList(field.Value)
	case "internalTools.desktopDeniedApps":
		itCfg.DesktopDeniedApps = splitCommaList(field.Value)
	case "internalTools.info":
		// read-only informational field, nothing to save
		return nil
	default:
		return fmt.Errorf("unsupported InternalTools setting %q", field.Key)
	}

	return config.UpdateInternalTools(itCfg)
}

// parseHeaders parses comma-separated "Key: Value" pairs into a map. Values may
// contain spaces, which credentials such as "Bearer <token>" require.
func parseHeaders(s string) (map[string]string, error) {
	return config.ParseHeaderPairs(s)
}

func saveGeneral(field settings.Field) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	workingDir := cfg.WorkingDir
	logFile := cfg.LogFile
	debugLSP := cfg.DebugLSP
	contextPaths := append([]string(nil), cfg.ContextPaths...)
	dataDir := cfg.Data.Directory

	switch field.Key {
	case "general.workingDir":
		workingDir = strings.TrimSpace(field.Value)
	case "general.logFile":
		logFile = strings.TrimSpace(field.Value)
	case "general.debugLSP":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Debug LSP value: %w", err)
		}
		debugLSP = v
	case "general.contextPaths":
		parts := strings.Split(field.Value, ",")
		contextPaths = make([]string, 0, len(parts))
		for _, p := range parts {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				contextPaths = append(contextPaths, trimmed)
			}
		}
	case "general.data.directory":
		dataDir = strings.TrimSpace(field.Value)
	default:
		return fmt.Errorf("unsupported general setting %q", field.Key)
	}

	return config.UpdateGeneral(workingDir, logFile, debugLSP, contextPaths, dataDir)
}

func savePermissions(field settings.Field) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	perms := cfg.Permissions
	switch field.Key {
	case "permissions.autoApproveTools":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid permissions auto approve tools value: %w", err)
		}
		perms.AutoApproveTools = enabled
	default:
		return fmt.Errorf("unsupported permissions setting %q", field.Key)
	}

	return config.UpdatePermissions(perms)
}

func saveServer(field settings.Field) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	serverCfg := cfg.Server
	switch field.Key {
	case "server.enabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid server enabled value: %w", err)
		}
		serverCfg.Enabled = enabled
	case "server.host":
		host := strings.TrimSpace(field.Value)
		if host == "" {
			return fmt.Errorf("server host cannot be empty")
		}
		serverCfg.Host = host
	case "server.port":
		port, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid server port: %w", err)
		}
		if port < 1 || port > 65535 {
			return fmt.Errorf("server port must be between 1 and 65535")
		}
		serverCfg.Port = port
	case "server.requireAuth":
		requireAuth, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid server require auth value: %w", err)
		}
		serverCfg.RequireAuth = requireAuth
	case "server.basicAuth.enabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid webui access value: %w", err)
		}
		if enabled && len(serverCfg.BasicAuth.Users) == 0 {
			return fmt.Errorf("add at least one user from the Web UI before enabling WebUI Access")
		}
		serverCfg.BasicAuth.Enabled = enabled
	case "server.basicAuth.users", "server.info.disabled":
		// read-only informational fields, nothing to save
		return nil
	default:
		return fmt.Errorf("unsupported server setting %q", field.Key)
	}

	return config.UpdateServer(serverCfg)
}

func saveOpenLit(field settings.Field) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	ol := cfg.OpenLit
	switch field.Key {
	case "openlit.enabled":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid OpenLit enabled value: %w", err)
		}
		ol.Enabled = v
	case "openlit.endpoint":
		ol.Endpoint = strings.TrimSpace(field.Value)
	case "openlit.serviceName":
		ol.ServiceName = strings.TrimSpace(field.Value)
	case "openlit.insecure":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid OpenLit insecure value: %w", err)
		}
		ol.Insecure = v
	default:
		return fmt.Errorf("unsupported OpenLit setting %q", field.Key)
	}
	return config.UpdateOpenLit(ol)
}

// saveTelemetry persists the two directly-editable telemetry fields. The
// debug id (telemetry.debug_id) is read-only and never reaches here — the
// settings component refuses to save a non-Editable field before emitting a
// SaveFieldMsg — but the case is kept explicit (no-op) rather than falling
// into "unsupported setting" in case that changes. The copy/regenerate
// actions are separate FieldAction rows (action:telemetry_copy_id,
// action:telemetry_regenerate_id) handled directly in settingsPage.Update,
// like every other FieldAction in this file, since they run a side effect
// instead of saving a value.
func saveTelemetry(field settings.Field) error {
	switch field.Key {
	case "telemetry.enabled":
		if !telemetry.Available() {
			return fmt.Errorf("remote telemetry is not available in this build")
		}
		value, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Remote Telemetry value: %w", err)
		}
		_, err = config.UpdateTelemetry(value)
		return err
	case "telemetry.min_level":
		return config.UpdateTelemetryMinLevel(field.Value)
	case "telemetry.debug_id":
		return nil
	default:
		return fmt.Errorf("unsupported telemetry setting %q", field.Key)
	}
}

func saveLua(field settings.Field) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	luaCfg := cfg.Lua
	switch field.Key {
	case "lua.enabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Lua enabled value: %w", err)
		}
		luaCfg.Enabled = enabled
	case "lua.scriptPath":
		luaCfg.ScriptPath = strings.TrimSpace(field.Value)
	case "lua.timeout":
		luaCfg.Timeout = strings.TrimSpace(field.Value)
	case "lua.strictMode":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Lua strict mode value: %w", err)
		}
		luaCfg.StrictMode = v
	case "lua.hotReload":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Lua hot reload value: %w", err)
		}
		luaCfg.HotReload = v
	case "lua.logFilteredData":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Lua log filtered data value: %w", err)
		}
		luaCfg.LogFilteredData = v
	case "lua.info.disabled":
		// read-only informational field, nothing to save
		return nil
	default:
		return fmt.Errorf("unsupported Lua setting %q", field.Key)
	}

	return config.UpdateLua(luaCfg)
}

func saveToolDiscovery(field settings.Field) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	tdCfg := cfg.ToolDiscovery
	switch field.Key {
	case "toolDiscovery.enabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Tool Discovery enabled value: %w", err)
		}
		tdCfg.Enabled = enabled
	case "toolDiscovery.mode":
		mode := strings.TrimSpace(field.Value)
		switch mode {
		case "", "auto", "always", "off":
			tdCfg.Mode = mode
		default:
			return fmt.Errorf("invalid Tool Discovery mode %q (expected auto, always or off)", mode)
		}
	case "toolDiscovery.maxDirectTools":
		v, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid max direct tools: %w", err)
		}
		if v < 0 {
			return fmt.Errorf("max direct tools must be >= 0")
		}
		tdCfg.MaxDirectTools = v
	case "toolDiscovery.searchLimit":
		v, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid tool search limit: %w", err)
		}
		if v < 0 {
			return fmt.Errorf("tool search limit must be >= 0")
		}
		tdCfg.SearchLimit = v
	default:
		return fmt.Errorf("unsupported Tool Discovery setting %q", field.Key)
	}

	return config.UpdateToolDiscovery(tdCfg)
}

func saveMCPGateway(field settings.Field) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	gwCfg := cfg.MCPGateway
	switch field.Key {
	case "mcpGateway.enabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid MCP Gateway enabled value: %w", err)
		}
		gwCfg.Enabled = enabled
	case "mcpGateway.favoriteThreshold":
		v, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid favorite threshold: %w", err)
		}
		if v < 0 {
			return fmt.Errorf("favorite threshold must be >= 0")
		}
		gwCfg.FavoriteThreshold = v
	case "mcpGateway.maxFavorites":
		v, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid max favorites: %w", err)
		}
		if v < 0 {
			return fmt.Errorf("max favorites must be >= 0")
		}
		gwCfg.MaxFavorites = v
	case "mcpGateway.favoriteWindowDays":
		v, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid favorite window days: %w", err)
		}
		if v < 0 {
			return fmt.Errorf("favorite window days must be >= 0")
		}
		gwCfg.FavoriteWindowDays = v
	case "mcpGateway.decayDays":
		v, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid decay days: %w", err)
		}
		if v < 0 {
			return fmt.Errorf("decay days must be >= 0")
		}
		gwCfg.DecayDays = v
	case "mcpGateway.info":
		// read-only informational field, nothing to save
		return nil
	default:
		return fmt.Errorf("unsupported MCP Gateway setting %q", field.Key)
	}

	return config.UpdateMCPGateway(gwCfg)
}

func saveSnapshots(field settings.Field) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	snapCfg := cfg.Snapshots
	switch field.Key {
	case "snapshots.enabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid snapshots enabled value: %w", err)
		}
		snapCfg.Enabled = enabled
	case "snapshots.maxSnapshots":
		v, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid max snapshots: %w", err)
		}
		if v < 1 {
			return fmt.Errorf("max snapshots must be greater than zero")
		}
		snapCfg.MaxSnapshots = v
	case "snapshots.maxFileSize":
		size := strings.TrimSpace(field.Value)
		if size == "" {
			return fmt.Errorf("max file size cannot be empty")
		}
		snapCfg.MaxFileSize = size
	case "snapshots.excludePatterns":
		parts := strings.Split(field.Value, ",")
		patterns := make([]string, 0, len(parts))
		for _, p := range parts {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				patterns = append(patterns, trimmed)
			}
		}
		snapCfg.ExcludePatterns = patterns
	case "snapshots.autoCleanupDays":
		v, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid auto cleanup days: %w", err)
		}
		if v < 0 {
			return fmt.Errorf("auto cleanup days must be >= 0")
		}
		snapCfg.AutoCleanupDays = v
	case "snapshots.info":
		// read-only informational field, nothing to save
		return nil
	default:
		return fmt.Errorf("unsupported snapshots setting %q", field.Key)
	}

	return config.UpdateSnapshots(snapCfg)
}

func saveEvaluator(field settings.Field) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	evalCfg := cfg.Evaluator
	switch field.Key {
	case "evaluator.enabled":
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid evaluator enabled value: %w", err)
		}
		evalCfg.Enabled = enabled
	case "evaluator.model":
		modelID := models.ModelID(strings.TrimSpace(field.Value))
		evalCfg.Model = modelID
		if model, ok := models.SupportedModels()[modelID]; ok {
			evalCfg.Provider = string(model.Provider)
		}
	case "evaluator.alphaWeight":
		v, err := strconv.ParseFloat(strings.TrimSpace(field.Value), 64)
		if err != nil {
			return fmt.Errorf("invalid alpha weight: %w", err)
		}
		if v < 0.0 || v > 1.0 {
			return fmt.Errorf("alpha weight must be between 0.0 and 1.0")
		}
		evalCfg.AlphaWeight = v
		evalCfg.Weights.Success = v // alpha is the legacy name of the success weight
	case "evaluator.betaWeight":
		v, err := strconv.ParseFloat(strings.TrimSpace(field.Value), 64)
		if err != nil {
			return fmt.Errorf("invalid beta weight: %w", err)
		}
		if v < 0.0 || v > 1.0 {
			return fmt.Errorf("beta weight must be between 0.0 and 1.0")
		}
		evalCfg.BetaWeight = v
		evalCfg.Weights.Tokens = v // beta is the legacy name of the tokens weight
	case "evaluator.explorationC":
		v, err := strconv.ParseFloat(strings.TrimSpace(field.Value), 64)
		if err != nil {
			return fmt.Errorf("invalid exploration C: %w", err)
		}
		if v < 0.0 {
			return fmt.Errorf("exploration C must be >= 0")
		}
		evalCfg.ExplorationC = v
	case "evaluator.minSessionsForUCB":
		v, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid min sessions for UCB: %w", err)
		}
		if v < 1 {
			return fmt.Errorf("min sessions for UCB must be >= 1")
		}
		evalCfg.MinSessionsForUCB = v
	case "evaluator.maxTokensBaseline":
		v, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid max tokens baseline: %w", err)
		}
		if v < 1 {
			return fmt.Errorf("max tokens baseline must be >= 1")
		}
		evalCfg.MaxTokensBaseline = v
	case "evaluator.maxSkills":
		v, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid max skills: %w", err)
		}
		if v < 1 {
			return fmt.Errorf("max skills must be >= 1")
		}
		evalCfg.MaxSkills = v
	case "evaluator.judgePromptTemplate":
		evalCfg.JudgePromptTemplate = strings.TrimSpace(field.Value)
	case "evaluator.async":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid evaluator async value: %w", err)
		}
		evalCfg.Async = v
	case "evaluator.correctionsPatterns":
		parts := strings.Split(field.Value, ",")
		patterns := make([]string, 0, len(parts))
		for _, p := range parts {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				patterns = append(patterns, trimmed)
			}
		}
		evalCfg.CorrectionsPatterns = patterns
	case "evaluator.idleTimeout":
		d, err := time.ParseDuration(strings.TrimSpace(field.Value))
		if err != nil || d <= 0 {
			return fmt.Errorf("idle timeout must be a positive duration such as 30m")
		}
		evalCfg.IdleTimeout = strings.TrimSpace(field.Value)
	case "evaluator.backfillLimit":
		v, err := parseIntValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid backfill limit: %w", err)
		}
		evalCfg.BackfillLimit = v
	case "evaluator.backfillJudge":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid backfill judge value: %w", err)
		}
		evalCfg.BackfillJudge = v
	case "evaluator.includeSubagents":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid include subagents value: %w", err)
		}
		evalCfg.IncludeSubagents = v
	case "evaluator.templates.enabled":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid templates enabled value: %w", err)
		}
		evalCfg.Templates.Enabled = v
	case "evaluator.contextTrimmer.enabled":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid context trimmer enabled value: %w", err)
		}
		evalCfg.ContextTrimmer.Enabled = v
	case "evaluator.contextTrimmer.minConfidence":
		v, err := strconv.ParseFloat(strings.TrimSpace(field.Value), 64)
		if err != nil || v < 0 || v > 1 {
			return fmt.Errorf("trimmer min confidence must be a number between 0.0 and 1.0")
		}
		evalCfg.ContextTrimmer.MinConfidence = v
	case "evaluator.judge.highReward", "evaluator.judge.lowReward":
		v, err := strconv.ParseFloat(strings.TrimSpace(field.Value), 64)
		if err != nil || v < 0 || v > 1 {
			return fmt.Errorf("judge reward band must be a number between 0.0 and 1.0")
		}
		// Seed the defaults first so editing one field does not turn the daily
		// budget of an untouched judge section into "unlimited".
		evalCfg.Judge = config.JudgeWithDefaults(evalCfg.Judge)
		if field.Key == "evaluator.judge.highReward" {
			evalCfg.Judge.HighReward = v
		} else {
			evalCfg.Judge.LowReward = v
		}
	case "evaluator.judge.minTurns", "evaluator.judge.maxTranscriptTokens", "evaluator.judge.dailyCalls", "evaluator.judge.dailyTokens":
		v, err := parseIntValue(field.Value)
		if err != nil || v < 0 {
			return fmt.Errorf("%s must be a whole number >= 0", field.Key)
		}
		evalCfg.Judge = config.JudgeWithDefaults(evalCfg.Judge)
		switch field.Key {
		case "evaluator.judge.minTurns":
			evalCfg.Judge.MinTurns = v
		case "evaluator.judge.maxTranscriptTokens":
			evalCfg.Judge.MaxTranscriptTokens = v
		case "evaluator.judge.dailyCalls":
			evalCfg.Judge.DailyCalls = v
		default:
			evalCfg.Judge.DailyTokens = int64(v)
		}
	case "evaluator.info":
		// read-only informational field, nothing to save
		return nil
	default:
		return fmt.Errorf("unsupported evaluator setting %q", field.Key)
	}

	return config.UpdateEvaluator(evalCfg)
}

func savePersonaAutoSelect(field settings.Field) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	pasCfg := cfg.PersonaAutoSelect
	switch field.Key {
	case "personaAutoSelect.enabled":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid personaAutoSelect enabled value: %w", err)
		}
		pasCfg.Enabled = v
	case "personaAutoSelect.personaPath":
		pasCfg.PersonaPath = strings.TrimSpace(field.Value)
	case "personaAutoSelect.info":
		return nil
	default:
		return fmt.Errorf("unsupported personaAutoSelect setting %q", field.Key)
	}

	return config.UpdatePersonaAutoSelect(pasCfg)
}

func saveSkillsCatalog(field settings.Field) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	scCfg := cfg.SkillsCatalog
	switch field.Key {
	case "skillsCatalog.enabled":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid catalog enabled value: %w", err)
		}
		scCfg.Enabled = v
	case "skillsCatalog.baseUrl":
		url := strings.TrimSpace(field.Value)
		if url == "" {
			return fmt.Errorf("catalog URL cannot be empty")
		}
		scCfg.BaseURL = url
	case "skillsCatalog.defaultScope":
		scope := strings.TrimSpace(field.Value)
		if scope != "global" && scope != "project" {
			return fmt.Errorf("default scope must be \"global\" or \"project\"")
		}
		scCfg.DefaultScope = scope
	case "skillsCatalog.autoUpdate":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid auto update value: %w", err)
		}
		scCfg.AutoUpdate = v
	case "skillsCatalog.lockFile.info":
		// read-only informational field, nothing to save
		return nil
	default:
		return fmt.Errorf("unsupported skillsCatalog setting %q", field.Key)
	}

	return config.UpdateSkillsCatalog(scCfg)
}

func parseCSV(value string) []string {
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		out = append(out, part)
	}
	return out
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func normalizeRemembrancesConfig(remCfg config.RemembrancesConfig) config.RemembrancesConfig {
	remCfg.DocumentEmbeddingProvider = strings.ToLower(strings.TrimSpace(remCfg.DocumentEmbeddingProvider))
	remCfg.DocumentEmbeddingModel = strings.TrimSpace(remCfg.DocumentEmbeddingModel)
	remCfg.CodeEmbeddingProvider = strings.ToLower(strings.TrimSpace(remCfg.CodeEmbeddingProvider))
	remCfg.CodeEmbeddingModel = strings.TrimSpace(remCfg.CodeEmbeddingModel)

	if remCfg.UseSameModel {
		remCfg.CodeEmbeddingProvider = remCfg.DocumentEmbeddingProvider
		remCfg.CodeEmbeddingModel = remCfg.DocumentEmbeddingModel
		remCfg.CodeEmbeddingBaseURL = remCfg.DocumentEmbeddingBaseURL
		remCfg.CodeEmbeddingAPIKey = remCfg.DocumentEmbeddingAPIKey
	}

	return remCfg
}

func validateRemembrancesConfig(cfg *config.Config, remCfg config.RemembrancesConfig) error {
	if !remCfg.Enabled {
		return nil
	}

	if remCfg.ChunkSize < 100 || remCfg.ChunkSize > 10000 {
		return fmt.Errorf("chunk size must be between 100 and 10000")
	}
	if remCfg.ChunkOverlap < 0 || remCfg.ChunkOverlap > 1000 {
		return fmt.Errorf("chunk overlap must be between 0 and 1000")
	}

	if err := validateRemembrancesEmbedding(cfg, remCfg.DocumentEmbeddingProvider, remCfg.DocumentEmbeddingModel, remCfg.DocumentEmbeddingAPIKey, remCfg.DocumentEmbeddingBaseURL); err != nil {
		return fmt.Errorf("document embedding validation failed: %w", err)
	}

	if err := validateRemembrancesEmbedding(cfg, remCfg.CodeEmbeddingProvider, remCfg.CodeEmbeddingModel, remCfg.CodeEmbeddingAPIKey, remCfg.CodeEmbeddingBaseURL); err != nil {
		return fmt.Errorf("code embedding validation failed: %w", err)
	}

	return nil
}

func validateRemembrancesEmbedding(cfg *config.Config, provider, model, customAPIKey, customBaseURL string) error {
	provider = strings.ToLower(strings.TrimSpace(provider))
	model = strings.TrimSpace(model)
	if provider == "" {
		return fmt.Errorf("provider cannot be empty")
	}
	if model == "" {
		return fmt.Errorf("model cannot be empty")
	}

	var apiKey, baseURL string
	if provider == "openai-compatible" {
		apiKey = strings.TrimSpace(customAPIKey)
		baseURL = strings.TrimSpace(customBaseURL)
		if baseURL == "" {
			return fmt.Errorf("base URL is required for openai-compatible provider")
		}
	} else {
		apiKey, baseURL = remembrancesProviderCredentials(cfg, provider)
	}

	if _, err := embeddings.NewEmbedder(provider, model, apiKey, baseURL); err != nil {
		return err
	}

	return nil
}

func remembrancesProviderCredentials(cfg *config.Config, provider string) (apiKey string, baseURL string) {
	if cfg == nil {
		return "", ""
	}

	switch provider {
	case "openai":
		if providerCfg, ok := cfg.Providers[models.ProviderOpenAI]; ok {
			return strings.TrimSpace(providerCfg.APIKey), ""
		}
	case "google", "gemini":
		if providerCfg, ok := cfg.Providers[models.ProviderGemini]; ok {
			return strings.TrimSpace(providerCfg.APIKey), ""
		}
	case "anthropic", "voyage":
		if providerCfg, ok := cfg.Providers[models.ProviderAnthropic]; ok {
			return strings.TrimSpace(providerCfg.APIKey), ""
		}
	case "ollama":
		baseURL = models.ResolveOllamaBaseURL("")
		if providerCfg, ok := cfg.Providers[models.ProviderOllama]; ok {
			baseURL = models.ResolveOllamaBaseURL(providerCfg.BaseURL)
		}
		return "", baseURL
	}

	return "", ""
}

func parseIntValue(value string) (int, error) {
	parsedValue, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil {
		return 0, err
	}
	return parsedValue, nil
}

func parseBoolValue(value string) (bool, error) {
	parsedValue, err := strconv.ParseBool(strings.TrimSpace(value))
	if err != nil {
		return false, err
	}
	return parsedValue, nil
}

func parseFloatValue(value string) (float64, error) {
	parsedValue, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil {
		return 0, err
	}
	return parsedValue, nil
}

// splitCommaList splits a comma-separated field value into a trimmed,
// non-empty string slice (nil when value has no usable entries).
func splitCommaList(value string) []string {
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func saveBash(field settings.Field) error {
	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	bashCfg := cfg.Bash
	splitCommands := func(val string) []string {
		parts := strings.Split(val, ",")
		result := make([]string, 0, len(parts))
		for _, p := range parts {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				result = append(result, trimmed)
			}
		}
		return result
	}

	switch field.Key {
	case "bash.outputFilter":
		// Toggle shows "enabled"; config stores the inverse "disabled" flag.
		enabled, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid Output Filter value: %w", err)
		}
		bashCfg.OutputFilterDisabled = !enabled
	case "bash.bannedCommands":
		bashCfg.BannedCommands = splitCommands(field.Value)
	case "bash.allowedCommands":
		bashCfg.AllowedCommands = splitCommands(field.Value)
	case "bash.defaultInfo":
		// read-only informational field, nothing to save
		return nil
	default:
		return fmt.Errorf("unsupported bash setting %q", field.Key)
	}

	return config.UpdateBash(bashCfg)
}

func savedFieldKey(field settings.Field) string {
	if !strings.HasPrefix(field.Key, "mcpServers.") && !strings.HasPrefix(field.Key, "lsp.") {
		return field.Key
	}

	parts := strings.Split(field.Key, ".")
	if len(parts) != 3 || (parts[2] != "name" && parts[2] != "language") {
		return field.Key
	}

	return strings.Join([]string{parts[0], strings.TrimSpace(field.Value), parts[2]}, ".")
}

var _ layout.Sizeable = (*settingsPage)(nil)

// mcpServerNameFromFieldKey extracts the server name from a settings field key
// of the form "mcpServers.<name>.<field>".
// mcpRefreshTimeout bounds an interactive MCP reconnect + ListTools round trip.
const mcpRefreshTimeout = 45 * time.Second

func mcpServerNameFromFieldKey(key string) string {
	rest := strings.TrimPrefix(key, "mcpServers.")
	if idx := strings.IndexByte(rest, '.'); idx > 0 {
		return rest[:idx]
	}
	return rest
}

// refreshMCPServer reconnects to a server whose configuration just changed,
// refreshes its entry in the tool catalog and installs the rebuilt tool set on
// the running agent, so the new tools are usable without restarting Pando.
// Discovery runs in the background: a slow or unreachable server must not block
// the TUI, and its failure is already visible as an empty tool list.
func (p *settingsPage) refreshMCPServer(name string) {
	if p.app == nil || strings.TrimSpace(name) == "" {
		return
	}
	app := p.app
	gateway := app.MCPGateway
	cfg := config.Get()
	if gateway == nil || cfg == nil {
		app.RefreshAgentTools()
		return
	}
	srv, ok := cfg.MCPServers[name]
	if !ok {
		app.RefreshAgentTools()
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), mcpRefreshTimeout)
		defer cancel()
		if _, err := gateway.RefreshServer(ctx, name, srv); err != nil {
			logging.Warn("MCP server tool discovery failed", "server", name, "error", err)
		}
		app.RefreshAgentTools()
	}()
}

// skillCatalogClient is the client of the configured skill catalogue.
func skillCatalogClient() *catalog.Client {
	baseURL := "https://skills.sh"
	if cfg := config.Get(); cfg != nil && cfg.SkillsCatalog.BaseURL != "" {
		baseURL = cfg.SkillsCatalog.BaseURL
	}
	return catalog.NewClient(baseURL)
}
