package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/mesnada/depth"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/notify"
	"github.com/digiogithub/pando/internal/pubsub"
	"github.com/digiogithub/pando/internal/safety"
	acpsdk "github.com/madeindigio/acp-go-sdk"
)

// PandoACPAgent implements the ACP Agent interface.
// It allows external ACP clients to connect to Pando and use its capabilities.
type PandoACPAgent struct {
	// version is the agent version string
	version string

	// capabilities defines what this agent offers to clients
	capabilities acpsdk.AgentCapabilities

	// logger for agent events
	logger *log.Logger

	// workDir is the base working directory for file operations
	workDir string

	// sessions maps ACP session IDs to session objects
	sessions map[acpsdk.SessionId]*ACPServerSession

	// sessionsMu protects concurrent access to sessions map
	sessionsMu sync.RWMutex

	// agentService is the Pando LLM agent service
	agentService AgentService

	// sessionService is the Pando session service (minimal interface)
	sessionService SessionService

	// conn is the AgentSideConnection used to stream updates to the client.
	// Set by SetConnection() after the transport creates it.
	conn *acpsdk.AgentSideConnection

	// permissionService handles tool permission approvals for ACP sessions.
	// If nil, permissions are handled by the default TUI flow.
	permissionService PermissionService

	// planService handles plan-related operations for ACP sessions.
	planService PlanService

	// clientSupportsWriteFile indicates the connected client supports fs/write_text_file.
	// Set during Initialize from ClientCapabilities.Fs.WriteTextFile.
	clientSupportsWriteFile bool

	// clientSupportsTerminalOutput indicates the connected client supports
	// terminal transport metadata via _meta.terminal_output / terminal_exit.
	clientSupportsTerminalOutput bool

	// clientName is ClientInfo.Name from Initialize (e.g. "Xcode", "Zed").
	clientName string

	// pendingToolCalls maps tool call IDs to their raw input JSON for edit/write operations.
	// Used to extract the file path when sending WriteTextFile after a successful tool result.
	pendingToolCallsMu sync.Mutex
	pendingToolCalls   map[string]string

	// startedToolCalls tracks tool calls already announced to the client in the
	// live streaming path so we can guarantee a tool_call exists before any
	// tool_call_update for the same ID.
	startedToolCalls map[string]bool

	extensionHandlers map[string]func(ctx context.Context, params json.RawMessage) (any, error)

	// dbCompactor performs database compaction (VACUUM) for the /db-compact slash
	// command. Optional: nil disables the command (the handler reports it is
	// unavailable). Injected via SetDBCompactor by the entrypoint that owns the App.
	dbCompactor DBCompactor

	// resumeWG tracks runs resumed after delegated tasks that are still being
	// forwarded to a client (see TakeResumedRun).
	resumeWG sync.WaitGroup
}

// DBCompactResult reports the outcome of a database compaction. Sizes are in bytes.
type DBCompactResult struct {
	Mode       string
	SizeBefore int64
	SizeAfter  int64
	Freed      int64
}

// DBCompactor compacts the database (VACUUM) and reports the reclaimed space.
// Implemented by the App; kept as a local interface to avoid an import cycle
// between the ACP package and internal/app.
type DBCompactor interface {
	CompactDatabase(ctx context.Context, incremental, enableAutoVacuum bool) (DBCompactResult, error)
}

// SetDBCompactor injects the database compactor used by the /db-compact command.
func (a *PandoACPAgent) SetDBCompactor(c DBCompactor) {
	a.dbCompactor = c
}

const askModeInstruction = "You are in Ask mode. Prefer direct answers and avoid tool use unless the user explicitly requests tool-driven work or a tool is required to answer accurately."

// NewPandoACPAgent creates a new ACP agent instance.
func NewPandoACPAgent(
	version string,
	workDir string,
	logger *log.Logger,
	agentService AgentService,
	sessionService SessionService,
	permSvc PermissionService,
) *PandoACPAgent {
	if logger == nil {
		logger = logging.NewStdLogger("acp", slog.LevelDebug)
	}

	agent := &PandoACPAgent{
		version:           version,
		workDir:           workDir,
		logger:            logger,
		sessions:          make(map[acpsdk.SessionId]*ACPServerSession),
		pendingToolCalls:  make(map[string]string),
		startedToolCalls:  make(map[string]bool),
		agentService:      agentService,
		sessionService:    sessionService,
		permissionService: permSvc,
		planService:       NewPlanService(logger),
		capabilities: acpsdk.AgentCapabilities{
			LoadSession: true,
			// session/resume restores a session without replaying its history,
			// for clients that keep their own transcript (see ResumeSession).
			SessionCapabilities: acpsdk.SessionCapabilities{
				Resume: &acpsdk.SessionResumeCapabilities{},
			},
			// Client-provided MCP servers are connected per session through
			// internal/mcpclient, which speaks stdio, SSE and streamable HTTP.
			McpCapabilities: acpsdk.McpCapabilities{
				Http: true,
				Sse:  true,
			},
			PromptCapabilities: acpsdk.PromptCapabilities{
				Audio:           false,
				EmbeddedContext: true,
				Image:           true,
			},
		},
	}

	agent.extensionHandlers = map[string]func(ctx context.Context, params json.RawMessage) (any, error){
		"_pando.setPersona":       agent.handleExtensionSetPersona,
		"_pando.openCopilotUsage": agent.handleExtensionOpenCopilotUsage,
	}

	return agent
}

// Initialize handles the initialization handshake from an ACP client.
// This is the first method called when a client connects.
func (a *PandoACPAgent) Initialize(ctx context.Context, req acpsdk.InitializeRequest) (acpsdk.InitializeResponse, error) {
	a.logger.Printf("[ACP AGENT] Initialize request from client: %+v", req.ClientInfo)
	a.logger.Printf("[ACP AGENT] Client protocol version: %v", req.ProtocolVersion)
	a.logger.Printf("[ACP AGENT] Client capabilities: fs.readTextFile=%v fs.writeTextFile=%v terminal=%v",
		req.ClientCapabilities.Fs.ReadTextFile,
		req.ClientCapabilities.Fs.WriteTextFile,
		req.ClientCapabilities.Terminal,
	)
	clientName, clientVersion := "", ""
	if req.ClientInfo != nil {
		clientName, clientVersion = req.ClientInfo.Name, req.ClientInfo.Version
	}
	logging.Info("acp: initialize",
		"client_name", clientName,
		"client_version", clientVersion,
		"protocol_version", req.ProtocolVersion,
		"fs_read", req.ClientCapabilities.Fs.ReadTextFile,
		"fs_write", req.ClientCapabilities.Fs.WriteTextFile,
		"terminal", req.ClientCapabilities.Terminal,
	)

	// Store whether this client supports receiving file content via WriteTextFile (6a).
	a.clientSupportsWriteFile = req.ClientCapabilities.Fs.WriteTextFile
	a.clientSupportsTerminalOutput = req.ClientCapabilities.Terminal
	a.clientName = clientName

	agentInfo := &acpsdk.Implementation{
		Name:    "pando",
		Version: a.version,
	}

	result := acpsdk.InitializeResponse{
		ProtocolVersion:   1,
		AgentInfo:         agentInfo,
		AgentCapabilities: a.capabilities,
		AuthMethods:       []acpsdk.AuthMethod{},
	}

	a.logger.Printf("[ACP AGENT] Initialize successful: %+v", result)
	return result, nil
}

// Authenticate handles authentication requests (not implemented yet).
func (a *PandoACPAgent) Authenticate(ctx context.Context, req acpsdk.AuthenticateRequest) (acpsdk.AuthenticateResponse, error) {
	a.logger.Printf("[ACP AGENT] Authenticate called (not implemented)")
	return acpsdk.AuthenticateResponse{}, fmt.Errorf("authentication not implemented")
}

// Cancel handles cancellation notifications.
func (a *PandoACPAgent) Cancel(ctx context.Context, params acpsdk.CancelNotification) error {
	a.logger.Printf("[ACP AGENT] Cancel notification received for session: %s", params.SessionId)

	a.sessionsMu.RLock()
	acpSession, exists := a.sessions[params.SessionId]
	a.sessionsMu.RUnlock()

	if !exists {
		a.logger.Printf("[ACP AGENT] Session not found for cancellation: %s", params.SessionId)
		logging.Warn("acp: cancel for unknown session", "session_id", string(params.SessionId))
		return nil
	}
	logging.Info("acp: cancel requested", "session_id", string(params.SessionId))

	acpSession.Cancel()
	acpSession.CancelDesignSubscription()
	a.agentService.Cancel(acpSession.PandoSessionID())
	if goal, err := a.sessionService.CancelGoal(context.Background(), acpSession.PandoSessionID()); err == nil {
		a.sendGoalStateUpdate(params.SessionId, goalStateFromDB(goal, time.Now()))
	}

	a.logger.Printf("[ACP AGENT] Session cancelled: %s", params.SessionId)
	return nil
}

// ListSessions returns the historical sessions known by Pando.
// Implements the acpsdk.Agent interface (session/list method).
func (a *PandoACPAgent) ListSessions(ctx context.Context, _ acpsdk.ListSessionsRequest) (acpsdk.ListSessionsResponse, error) {
	sessions, err := a.sessionService.ListSessions(ctx)
	if err != nil {
		a.logger.Printf("[ACP AGENT] ListSessions failed: %v", err)
		return acpsdk.ListSessionsResponse{}, err
	}

	infos := make([]acpsdk.SessionInfo, 0, len(sessions))
	for _, s := range sessions {
		title := s.Title
		infos = append(infos, acpsdk.SessionInfo{
			SessionId: acpsdk.SessionId(s.ID),
			Title:     &title,
		})
	}
	return acpsdk.ListSessionsResponse{Sessions: infos}, nil
}

// NewSession handles new session creation requests.
func (a *PandoACPAgent) NewSession(ctx context.Context, req acpsdk.NewSessionRequest) (acpsdk.NewSessionResponse, error) {
	a.logger.Printf("[ACP AGENT] NewSession request: WorkDir=%v", req.Cwd)

	workDir := a.workDir
	if req.Cwd != "" {
		workDir = req.Cwd
	}

	// Create internal Pando session via the minimal SessionService interface
	pandoSessionID, err := a.sessionService.CreateSession(ctx, "ACP Session")
	if err != nil {
		a.logger.Printf("[ACP AGENT] Failed to create Pando session: %v", err)
		logging.Error("acp: session create failed", "cwd", workDir, "error", err)
		return acpsdk.NewSessionResponse{}, fmt.Errorf("failed to create session: %w", err)
	}

	// Keep ACP session ID synchronized with Pando session ID so clients can
	// reliably LoadSession with the same identifier.
	sessionID := acpsdk.SessionId(pandoSessionID)

	acpSession := NewACPServerSession(
		sessionID,
		workDir,
		a.conn, // AgentSideConnection for streaming updates
		pandoSessionID,
	)
	acpSession.SetMode(defaultACPMode)
	acpSession.SetCleanMode(false)
	acpSession.SetAskPermission(false)

	currentMode := acpSession.Mode()
	a.sessionsMu.Lock()
	if existing, exists := a.sessions[sessionID]; exists {
		existing.SetWorkDir(workDir)
		existing.SetAgentConnection(a.conn)
		if existing.Mode() == "" {
			existing.SetMode(defaultACPMode)
		}
		currentMode = existing.Mode()
		acpSession = existing
		a.logger.Printf("[ACP AGENT] NewSession reused existing ACP session mapping: SessionID=%s", sessionID)
	} else {
		a.sessions[sessionID] = acpSession
	}
	a.sessionsMu.Unlock()
	reconcileACPThinkingSession(a.agentService, acpSession)
	a.startDesignUpdates(acpSession)
	if err := a.persistACPState(ctx, acpSession); err != nil {
		return acpsdk.NewSessionResponse{}, err
	}
	// Client-provided MCP servers (e.g. Xcode's xcode-tools) connect in the
	// background; the first prompt waits for them (bounded).
	a.attachSessionMCPServers(acpSession, req.McpServers)

	a.logger.Printf("[ACP AGENT] NewSession created: SessionID=%s, PandoSessionID=%s, WorkDir=%s",
		sessionID, pandoSessionID, workDir)
	logging.Info("acp: session created", "session_id", string(sessionID), "cwd", workDir, "mode", currentMode)

	// Deferred so the notification lands after the session/new response; a bare
	// goroutine here races the response onto the wire and Zed drops commands for
	// an unregistered session. See scheduleAvailableCommandsUpdate.
	a.scheduleAvailableCommandsUpdate(sessionID)

	return acpsdk.NewSessionResponse{
		SessionId:     sessionID,
		ConfigOptions: buildSessionConfigOptions(a.agentService, acpSession),
		Modes:         buildSessionModeState(a.agentService, currentMode),
		Models:        buildSessionModelState(a.agentService, sessionModelValue(a.agentService, acpSession)),
		Meta:          mergeMetaMaps(personaStateToMeta(buildSessionPersonaState(a.agentService, acpSession.Persona())), goalMeta(acpSession.Goal())),
	}, nil
}

// Prompt handles prompt requests from the client.
func (a *PandoACPAgent) Prompt(ctx context.Context, req acpsdk.PromptRequest) (resp acpsdk.PromptResponse, err error) {
	a.logger.Printf("[ACP AGENT] Prompt request: SessionID=%s", req.SessionId)
	defer logPromptOutcome(ctx, string(req.SessionId), time.Now(), &resp, &err)

	a.sessionsMu.RLock()
	acpSession, exists := a.sessions[req.SessionId]
	a.sessionsMu.RUnlock()

	if !exists {
		a.logger.Printf("[ACP AGENT] Session not found: %s", req.SessionId)
		return acpsdk.PromptResponse{}, fmt.Errorf("session not found: %s", req.SessionId)
	}

	promptText, attachments, err := a.extractPromptContent(req.Prompt)
	if err != nil {
		a.logger.Printf("[ACP AGENT] Failed to extract prompt content: %v", err)
		return acpsdk.PromptResponse{}, fmt.Errorf("invalid prompt: %w", err)
	}

	a.logger.Printf("[ACP AGENT] Processing prompt (length=%d, attachments=%d) for session %s",
		len(promptText), len(attachments), req.SessionId)
	logging.Info("acp: prompt started",
		"session_id", string(req.SessionId),
		"mode", acpSession.Mode(),
		"prompt_chars", len(promptText),
		"attachments", len(attachments),
	)

	// Mid-run steering: if a run is already active for this session and the new
	// prompt is not a slash command, queue it as feedback to be injected into the
	// running loop at the next safe boundary instead of starting a new run. We do
	// NOT apply model/persona overrides in this path to avoid mutating the active
	// run mid-flight.
	pandoSessionID := acpSession.PandoSessionID()
	// A warm delegation declares the level its session runs at in _meta; record
	// it so this session's spawn tools count one level deeper and the nesting
	// cap holds inside this long-lived instance (where the env var cannot help).
	if level, ok := depth.FromMeta(req.Meta); ok {
		depth.SetSession(pandoSessionID, level)
	}
	if _, isCmd := parseSlashCommand(promptText); !isCmd && a.agentService.IsSessionBusy(pandoSessionID) {
		if steerErr := a.agentService.Steer(pandoSessionID, promptText, attachments...); steerErr != nil {
			// The run likely finished between the busy check and Steer (race), or
			// steering was rejected. Fall through to normal processing below.
			a.logger.Printf("[ACP AGENT] Steer failed for session %s, falling back to normal run: %v", req.SessionId, steerErr)
		} else {
			pending := a.agentService.PendingSteering(pandoSessionID)
			a.logger.Printf("[ACP AGENT] Queued steering feedback for active session %s (pending=%d)",
				req.SessionId, pending)
			logging.Info("acp: steering queued", "session_id", string(req.SessionId), "pending", pending)
			if sendErr := acpSession.SendUpdate(acpsdk.UpdateAgentMessageText(
				"💬 Feedback queued — it will be injected into the running task at the next step.")); sendErr != nil {
				a.logger.Printf("[ACP AGENT] Failed to send steering acknowledgement: %v", sendErr)
			}
			return a.finishPrompt(ctx, req.SessionId, acpSession, acpsdk.StopReasonEndTurn)
		}
	}

	// Per-session model and persona are NOT applied as global agent state here.
	// They are threaded through SetSessionLLMOverrides at the Run/RunGoal call
	// sites (processPromptWithAgent / processGoalPrompt) so concurrent sessions
	// each running a different model/persona never clobber one another. Clean
	// mode is applied below via the per-session clean flag.

	mode, cleanupPermissions := a.applyRunMode(req.SessionId, acpSession)
	defer cleanupPermissions()

	if _, isCmd := parseSlashCommand(promptText); !isCmd {
		a.maybeSendProposalsHint(acpSession)
	}

	if command, ok := parseSlashCommand(promptText); ok {
		stopReason, err := a.handleSlashCommand(ctx, req.SessionId, acpSession, command)
		if err != nil {
			a.logger.Printf("[ACP AGENT] Slash command failed: %v", err)
			return acpsdk.PromptResponse{}, fmt.Errorf("prompt processing failed: %w", err)
		}
		return a.finishPrompt(ctx, req.SessionId, acpSession, stopReason)
	}

	// The session's client-provided MCP servers may still be connecting
	// (session/new returns before discovery ends); give them a bounded chance
	// so their tools are advertised on this turn.
	a.waitSessionMCPReady(ctx, acpSession, sessionMCPReadyTimeout)

	var stopReason acpsdk.StopReason
	if mode == goalModeID {
		stopReason, err = a.processGoalPrompt(ctx, req.SessionId, acpSession, promptText)
	} else {
		if mode == askModeID {
			promptText = askModeInstruction + "\n\nUser request:\n" + promptText
		}
		stopReason, err = a.processPromptWithAgent(ctx, acpSession, promptText, attachments...)
	}
	if err != nil {
		a.logger.Printf("[ACP AGENT] Prompt processing failed: %v", err)
		return acpsdk.PromptResponse{}, fmt.Errorf("prompt processing failed: %w", err)
	}

	return a.finishPrompt(ctx, req.SessionId, acpSession, stopReason)
}

// logPromptOutcome records how a session/prompt request ended, tagged with its
// session_id like the run logs of the other agent modes, so a stuck or failing
// ACP turn can be traced in the log file and in remote telemetry. A user
// cancellation is logged at Info rather than Error so it does not pollute the
// error stats.
func logPromptOutcome(ctx context.Context, sessionID string, started time.Time, resp *acpsdk.PromptResponse, err *error) {
	durationMs := time.Since(started).Milliseconds()
	if *err == nil {
		logging.Info("acp: prompt completed", "session_id", sessionID, "stop_reason", string(resp.StopReason), "duration_ms", durationMs)
		return
	}
	if isPromptCancellation(ctx, *err) {
		logging.Info("acp: prompt cancelled", "session_id", sessionID, "duration_ms", durationMs, "error", *err)
		return
	}
	logging.Error("acp: prompt failed", "session_id", sessionID, "duration_ms", durationMs, "error", *err)
}

// isPromptCancellation reports whether a prompt error comes from a cancel
// (client session/cancel or a cancelled request context). The agent service
// surfaces a user cancel as a plain "request cancelled by user" error that the
// acp package cannot match by type without an import cycle, hence the message
// check.
func isPromptCancellation(ctx context.Context, err error) bool {
	if errors.Is(err, context.Canceled) || ctx.Err() != nil {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "cancelled by user")
}

// applyRunMode applies the session's mode (clean flag) and approval policy before
// a run starts and returns the effective mode plus the function that undoes the
// permission setup. Shared by session/prompt and by runs resumed after delegated
// tasks, so both honour the same ACP permission settings.
func (a *PandoACPAgent) applyRunMode(sessionID acpsdk.SessionId, acpSession *ACPServerSession) (string, func()) {
	mode := acpSession.Mode()
	if mode == "" {
		mode = defaultACPMode
	}
	acpSession.SetCleanMode(mode == cleanModeID)

	// Configure permissions from the dedicated approval selector.
	askPermission := acpSession.AskPermission()
	if mode == askModeID && !acpSession.PermissionConfigured() {
		askPermission = true
	} else if mode == goalModeID && !acpSession.PermissionConfigured() {
		askPermission = !goalAutoApproveEnabled()
	}

	cleanup := a.configurePermissionMode(sessionID, mode, askPermission)
	a.logger.Printf("[ACP AGENT] Session mode=%q askPermission=%t applied for session %s", mode, askPermission, sessionID)
	return mode, cleanup
}

func (a *PandoACPAgent) finishPrompt(ctx context.Context, sessionID acpsdk.SessionId, acpSession *ACPServerSession, stopReason acpsdk.StopReason) (acpsdk.PromptResponse, error) {
	a.sendPostRunUpdates(ctx, sessionID, acpSession)

	a.logger.Printf("[ACP AGENT] Prompt completed: SessionID=%s, StopReason=%s",
		sessionID, stopReason)

	return acpsdk.PromptResponse{
		StopReason: stopReason,
	}, nil
}

// sendPostRunUpdates sends the notifications that follow every finished run: the
// run status meta, the usage update and the session title. It is the part of
// finishPrompt that does not depend on a pending PromptResponse, so a run resumed
// outside any session/prompt can send the same updates.
func (a *PandoACPAgent) sendPostRunUpdates(ctx context.Context, sessionID acpsdk.SessionId, acpSession *ACPServerSession) {
	a.sendRunStatusMeta(ctx, sessionID, acpSession)

	var sessionInfo ACPSessionInfo
	// Send usage_update and session_info_update after the prompt completes.
	// Fetch the latest session state so we have accurate token counts and the
	// effective max context window for the currently selected provider model.
	a.sendUsageUpdate(ctx, sessionID, acpSession)
	if title := a.currentSessionTitle(ctx, acpSession); title != "" && title != "ACP Session" {
		savedInfo, saveErr := a.sessionService.SaveSessionTitle(ctx, acpSession.PandoSessionID(), title)
		if saveErr != nil {
			a.logger.Printf("[ACP AGENT] Failed to persist generated session title: %v", saveErr)
		} else {
			sessionInfo = savedInfo
		}
	}
	if sessionInfo.ID == "" {
		if fetchedInfo, sessErr := a.sessionService.GetSession(ctx, acpSession.PandoSessionID()); sessErr == nil {
			sessionInfo = fetchedInfo
		} else {
			a.logger.Printf("[ACP AGENT] Could not fetch session for post-prompt updates: %v", sessErr)
		}
	}
	if sessionInfo.Title != "" && sessionInfo.Title != "ACP Session" {
		if sendErr := acpSession.SendUpdate(acpsdk.UpdateSessionTitle(sessionInfo.Title)); sendErr != nil {
			a.logger.Printf("[ACP AGENT] Failed to send session_info_update: %v", sendErr)
		}
	}
}

// LoadSession implements AgentLoader.
// It validates the requested session exists in Pando and registers an ACP
// session mapping so subsequent Prompt calls can find it.
func (a *PandoACPAgent) LoadSession(ctx context.Context, req acpsdk.LoadSessionRequest) (acpsdk.LoadSessionResponse, error) {
	a.logger.Printf("[ACP AGENT] LoadSession: SessionID=%s, Cwd=%s", req.SessionId, req.Cwd)

	_, err := a.sessionService.GetSession(ctx, string(req.SessionId))
	if err != nil {
		a.logger.Printf("[ACP AGENT] LoadSession: session not found: %v", err)
		logging.Warn("acp: load session not found", "session_id", string(req.SessionId), "error", err)
		return acpsdk.LoadSessionResponse{}, fmt.Errorf("session not found: %w", err)
	}

	workDir := a.workDir
	if req.Cwd != "" {
		workDir = req.Cwd
	}

	persistedGoal, goalErr := a.loadGoalState(ctx, string(req.SessionId), false)
	if goalErr != nil && !isGoalNotFound(goalErr) {
		return acpsdk.LoadSessionResponse{}, fmt.Errorf("load goal state: %w", goalErr)
	}

	a.sessionsMu.Lock()
	currentMode := defaultACPMode
	if existing, exists := a.sessions[req.SessionId]; exists {
		existing.SetWorkDir(workDir)
		existing.SetAgentConnection(a.conn)
		existing.SetGoal(persistedGoal)
		if persistedGoal != nil && persistedGoal.Status == "running" {
			existing.SetMode(goalModeID)
		}
		if existing.Mode() != "" {
			currentMode = existing.Mode()
		} else {
			existing.SetMode(currentMode)
		}
		a.logger.Printf("[ACP AGENT] LoadSession: synchronized existing session %s", req.SessionId)
	} else {
		acpSession := NewACPServerSession(req.SessionId, workDir, a.conn, string(req.SessionId))
		if persistedGoal != nil {
			acpSession.SetGoal(persistedGoal)
			if persistedGoal.Status == "running" {
				currentMode = goalModeID
			}
		}
		acpSession.SetMode(currentMode)
		acpSession.SetAskPermission(false)
		a.sessions[req.SessionId] = acpSession
		a.logger.Printf("[ACP AGENT] LoadSession: registered session %s", req.SessionId)
	}
	a.sessionsMu.Unlock()
	logging.Info("acp: session loaded", "session_id", string(req.SessionId), "cwd", workDir, "mode", currentMode)

	var currentPersona string
	var acpSession *ACPServerSession
	a.sessionsMu.RLock()
	if sess, ok := a.sessions[req.SessionId]; ok {
		currentPersona = sess.Persona()
		acpSession = sess
	}
	a.sessionsMu.RUnlock()
	a.startDesignUpdates(acpSession)
	hadPersistedACPState, err := a.restoreACPState(ctx, acpSession)
	if err != nil {
		return acpsdk.LoadSessionResponse{}, err
	}
	reconcileACPThinkingSession(a.agentService, acpSession)
	if hadPersistedACPState {
		if err := a.persistACPState(ctx, acpSession); err != nil {
			return acpsdk.LoadSessionResponse{}, err
		}
	}
	a.attachSessionMCPServers(acpSession, req.McpServers)

	// Stream the full conversation history back to the client as required by the ACP protocol:
	// "Stream the entire conversation history back to the client via notifications".
	// The available_commands_update is sent after replay (and after the load
	// response is flushed) so it does not interleave with history and is not
	// dropped for a session Zed has not registered yet. See
	// scheduleAvailableCommandsUpdate.
	//
	// Exception: clients that persist and re-render their own transcript
	// (Xcode) append the replay to what they already show, so every earlier
	// message appears twice after reopening a conversation. Skip the replay for
	// them; the agent still has the full history server-side.
	replay := !clientKeepsOwnTranscript(a.clientName)
	if !replay {
		a.logger.Printf("[ACP AGENT] LoadSession: skipping history replay for client %q (keeps its own transcript)", a.clientName)
		logging.Info("acp: load session replay skipped", "session_id", string(req.SessionId), "client_name", a.clientName)
	}
	go func() {
		if replay {
			a.streamSessionHistory(context.Background(), req.SessionId, string(req.SessionId))
		}
		a.scheduleAvailableCommandsUpdate(req.SessionId)
	}()

	return acpsdk.LoadSessionResponse{
		ConfigOptions: buildSessionConfigOptions(a.agentService, acpSession),
		Modes:         buildSessionModeState(a.agentService, currentMode),
		Models:        buildSessionModelState(a.agentService, a.mustSessionModel(req.SessionId)),
		Meta:          mergeMetaMaps(personaStateToMeta(buildSessionPersonaState(a.agentService, currentPersona)), goalMeta(acpSession.Goal())),
	}, nil
}

// SetSessionMode handles session mode changes.
// The updated mode is applied when the next Prompt call begins.
func (a *PandoACPAgent) SetSessionMode(ctx context.Context, req acpsdk.SetSessionModeRequest) (acpsdk.SetSessionModeResponse, error) {
	a.logger.Printf("[ACP AGENT] SetSessionMode: SessionID=%s, ModeID=%s", req.SessionId, req.ModeId)

	a.sessionsMu.RLock()
	acpSession, exists := a.sessions[req.SessionId]
	a.sessionsMu.RUnlock()

	if !exists {
		return acpsdk.SetSessionModeResponse{}, fmt.Errorf("session not found: %s", req.SessionId)
	}

	modeID := strings.TrimSpace(string(req.ModeId))
	if err := validateModeID(modeID); err != nil {
		return acpsdk.SetSessionModeResponse{}, fmt.Errorf("unknown mode: %s", req.ModeId)
	}

	acpSession.SetMode(modeID)
	acpSession.SetCleanMode(modeID == cleanModeID)
	acpSession.SetAskPermission(defaultAskPermissionForMode(modeID))
	acpSession.SetPermissionConfigured(false)
	a.logger.Printf("[ACP AGENT] Session mode set: SessionID=%s, Mode=%s (mode will take effect on next prompt)", req.SessionId, modeID)
	logging.Info("acp: session mode set", "session_id", string(req.SessionId), "mode", modeID)

	a.sendCurrentModeUpdate(ctx, req.SessionId, modeID)
	a.sendSessionConfigOptionsUpdate(ctx, req.SessionId)

	return acpsdk.SetSessionModeResponse{}, nil
}

// SetSessionConfigOption handles runtime configuration changes from the client.
func (a *PandoACPAgent) SetSessionConfigOption(ctx context.Context, req acpsdk.SetSessionConfigOptionRequest) (acpsdk.SetSessionConfigOptionResponse, error) {
	sessionID, configID, value, err := parseSessionConfigOptionRequest(req)
	if err != nil {
		return acpsdk.SetSessionConfigOptionResponse{}, err
	}

	acpSession, err := a.getSession(sessionID)
	if err != nil {
		return acpsdk.SetSessionConfigOptionResponse{}, err
	}

	switch configID {
	case sessionConfigModelID:
		// CORE-19: a locked or hidden coder model is not switchable here either.
		if err := config.ErrIfModelSelectionLocked(); err != nil {
			return acpsdk.SetSessionConfigOptionResponse{}, err
		}
		if err := a.validateModel(value); err != nil {
			return acpsdk.SetSessionConfigOptionResponse{}, err
		}
		a.setSessionModelValue(acpSession, value)
	case sessionConfigModeID:
		if err := validateModeID(value); err != nil {
			return acpsdk.SetSessionConfigOptionResponse{}, err
		}
		acpSession.SetMode(value)
		acpSession.SetCleanMode(value == cleanModeID)
		if !acpSession.PermissionConfigured() {
			acpSession.SetAskPermission(defaultAskPermissionForMode(value))
		}
		a.sendCurrentModeUpdate(ctx, sessionID, value)
	case sessionConfigAskPermissionID:
		enabled, err := parseAskPermissionValue(value)
		if err != nil {
			return acpsdk.SetSessionConfigOptionResponse{}, err
		}
		acpSession.SetAskPermission(enabled)
		acpSession.SetPermissionConfigured(true)
	case sessionConfigThinkingStreamModeID:
		model, ok := selectedACPModelForSession(a.agentService, acpSession)
		mode, err := validateACPThinkingConfigValue(model, ok, resolvedModelValue(a.agentService, acpSession.Model()), configID, value)
		if err != nil {
			return acpsdk.SetSessionConfigOptionResponse{}, err
		}
		acpSession.SetThinkingStreamMode(mode)
	case sessionConfigReasoningEffortID:
		model, ok := selectedACPModelForSession(a.agentService, acpSession)
		effort, err := validateACPThinkingConfigValue(model, ok, resolvedModelValue(a.agentService, acpSession.Model()), configID, value)
		if err != nil {
			return acpsdk.SetSessionConfigOptionResponse{}, err
		}
		acpSession.SetReasoningEffort(effort)
	case sessionConfigThinkingModeID:
		model, ok := selectedACPModelForSession(a.agentService, acpSession)
		mode, err := validateACPThinkingConfigValue(model, ok, resolvedModelValue(a.agentService, acpSession.Model()), configID, value)
		if err != nil {
			return acpsdk.SetSessionConfigOptionResponse{}, err
		}
		acpSession.SetThinkingMode(mode)
	case sessionConfigAgentID:
		value = normalizePersonaValue(value)
		if err := a.validatePersona(value); err != nil {
			return acpsdk.SetSessionConfigOptionResponse{}, err
		}
		acpSession.SetPersona(value)
	default:
		return acpsdk.SetSessionConfigOptionResponse{}, fmt.Errorf("unknown config option: %s", configID)
	}

	reconcileACPThinkingSession(a.agentService, acpSession)
	if err := a.persistACPState(ctx, acpSession); err != nil {
		return acpsdk.SetSessionConfigOptionResponse{}, err
	}
	logging.Info("acp: session config option set", "session_id", string(sessionID), "option", configID, "value", value)
	configOptions := buildSessionConfigOptions(a.agentService, acpSession)
	a.sendSessionConfigOptionsUpdate(ctx, sessionID)
	return acpsdk.SetSessionConfigOptionResponse{ConfigOptions: configOptions}, nil
}

// UnstableSetSessionModel implements AgentExperimental.
// It stores the requested model on the ACP session for use in future prompts.
func (a *PandoACPAgent) UnstableSetSessionModel(ctx context.Context, req acpsdk.UnstableSetSessionModelRequest) (acpsdk.UnstableSetSessionModelResponse, error) {
	return a.setSessionModel(ctx, req.SessionId, string(req.ModelId))
}

// SetSessionModel implements Agent.
// It stores the requested model on the ACP session for use in future prompts.
func (a *PandoACPAgent) SetSessionModel(ctx context.Context, req acpsdk.SetSessionModelRequest) (acpsdk.SetSessionModelResponse, error) {
	return a.setSessionModel(ctx, req.SessionId, string(req.ModelId))
}

func (a *PandoACPAgent) setSessionModel(ctx context.Context, sessionID acpsdk.SessionId, modelID string) (acpsdk.SetSessionModelResponse, error) {
	a.logger.Printf("[ACP AGENT] SetSessionModel: SessionID=%s, ModelID=%s", sessionID, modelID)

	// CORE-19: a locked or hidden coder model is not switchable by a client.
	if err := config.ErrIfModelSelectionLocked(); err != nil {
		return acpsdk.SetSessionModelResponse{}, err
	}

	a.sessionsMu.RLock()
	acpSession, exists := a.sessions[sessionID]
	a.sessionsMu.RUnlock()

	if !exists {
		return acpsdk.SetSessionModelResponse{}, fmt.Errorf("session not found: %s", sessionID)
	}

	a.setSessionModelValue(acpSession, modelID)
	reconcileACPThinkingSession(a.agentService, acpSession)
	a.agentService.SetSessionLLMOverrides(acpSession.PandoSessionID(), sessionLLMOverridesFor(acpSession))
	a.logger.Printf("[ACP AGENT] SetSessionModel: model set to %s for session %s", modelID, sessionID)
	logging.Info("acp: session model set", "session_id", string(sessionID), "model", modelID)
	if err := a.persistACPState(ctx, acpSession); err != nil {
		return acpsdk.SetSessionModelResponse{}, err
	}
	a.sendSessionConfigOptionsUpdate(ctx, sessionID)
	a.sendUsageUpdate(ctx, sessionID, acpSession)
	return acpsdk.SetSessionModelResponse{}, nil
}

// CloseSession implements Agent.
// It cancels ongoing work, removes the session mapping, and cleans up
// permission handlers and auto-approve state associated with this session.
func (a *PandoACPAgent) CloseSession(ctx context.Context, req acpsdk.CloseSessionRequest) (acpsdk.CloseSessionResponse, error) {
	a.logger.Printf("[ACP AGENT] CloseSession: SessionID=%s", req.SessionId)

	a.sessionsMu.RLock()
	acpSession, exists := a.sessions[req.SessionId]
	a.sessionsMu.RUnlock()

	if !exists {
		return acpsdk.CloseSessionResponse{}, fmt.Errorf("session not found: %s", req.SessionId)
	}

	acpSession.Cancel()
	a.agentService.Cancel(acpSession.PandoSessionID())

	sid := string(req.SessionId)
	if a.permissionService != nil {
		a.permissionService.RemoveAutoApproveSession(sid)
		a.permissionService.UnregisterSessionHandler(sid)
	}
	a.agentService.SetSessionLLMOverrides(acpSession.PandoSessionID(), SessionLLMOverrides{})
	a.detachSessionMCPServers(acpSession)

	a.sessionsMu.Lock()
	delete(a.sessions, req.SessionId)
	a.sessionsMu.Unlock()

	// Closing a session is a completion signal for the self-improvement
	// evaluator (guards and idempotency live in the evaluator).
	if c, ok := a.sessionService.(interface {
		MarkCompleted(ctx context.Context, sessionID, reason string) error
	}); ok {
		_ = c.MarkCompleted(ctx, acpSession.PandoSessionID(), "acp_close")
	}

	a.logger.Printf("[ACP AGENT] CloseSession: session %s closed", req.SessionId)
	logging.Info("acp: session closed", "session_id", string(req.SessionId))
	return acpsdk.CloseSessionResponse{}, nil
}

// ResumeSession implements Agent.
// It registers an existing session for use without replaying history.
func (a *PandoACPAgent) ResumeSession(ctx context.Context, req acpsdk.ResumeSessionRequest) (acpsdk.ResumeSessionResponse, error) {
	a.logger.Printf("[ACP AGENT] ResumeSession: SessionID=%s, Cwd=%s", req.SessionId, req.Cwd)

	_, err := a.sessionService.GetSession(ctx, string(req.SessionId))
	if err != nil {
		a.logger.Printf("[ACP AGENT] ResumeSession: session not found: %v", err)
		logging.Warn("acp: resume session not found", "session_id", string(req.SessionId), "error", err)
		return acpsdk.ResumeSessionResponse{}, fmt.Errorf("session not found: %w", err)
	}

	workDir := a.workDir
	if req.Cwd != "" {
		workDir = req.Cwd
	}

	persistedGoal, goalErr := a.loadGoalState(ctx, string(req.SessionId), false)
	if goalErr != nil && !isGoalNotFound(goalErr) {
		return acpsdk.ResumeSessionResponse{}, fmt.Errorf("load goal state: %w", goalErr)
	}

	a.sessionsMu.Lock()
	currentMode := defaultACPMode
	if existing, exists := a.sessions[req.SessionId]; exists {
		existing.SetWorkDir(workDir)
		existing.SetAgentConnection(a.conn)
		existing.SetGoal(persistedGoal)
		if persistedGoal != nil && persistedGoal.Status == "running" {
			existing.SetMode(goalModeID)
		}
		if existing.Mode() != "" {
			currentMode = existing.Mode()
		} else {
			existing.SetMode(currentMode)
		}
	} else {
		acpSession := NewACPServerSession(req.SessionId, workDir, a.conn, string(req.SessionId))
		if persistedGoal != nil {
			acpSession.SetGoal(persistedGoal)
			if persistedGoal.Status == "running" {
				currentMode = goalModeID
			}
		}
		acpSession.SetMode(currentMode)
		// Same default as NewSession/LoadSession: a resumed session must not
		// start prompting for permissions a loaded one would not.
		acpSession.SetAskPermission(false)
		a.sessions[req.SessionId] = acpSession
	}
	a.sessionsMu.Unlock()

	a.logger.Printf("[ACP AGENT] ResumeSession: session %s resumed", req.SessionId)
	logging.Info("acp: session resumed", "session_id", string(req.SessionId), "cwd", workDir, "mode", currentMode)
	acpSession, _ := a.getSession(req.SessionId)
	a.startDesignUpdates(acpSession)
	hadPersistedACPState, err := a.restoreACPState(ctx, acpSession)
	if err != nil {
		return acpsdk.ResumeSessionResponse{}, err
	}
	reconcileACPThinkingSession(a.agentService, acpSession)
	if hadPersistedACPState {
		if err := a.persistACPState(ctx, acpSession); err != nil {
			return acpsdk.ResumeSessionResponse{}, err
		}
	}
	a.attachSessionMCPServers(acpSession, req.McpServers)
	// No history replay (that is the point of resume), but slash commands are
	// still announced once the response is flushed, as in LoadSession.
	go a.scheduleAvailableCommandsUpdate(req.SessionId)
	configOptions := buildSessionConfigOptions(a.agentService, acpSession)
	return acpsdk.ResumeSessionResponse{
		ConfigOptions: buildUnstableSessionConfigOptions(configOptions),
		Modes:         buildSessionModeState(a.agentService, currentMode),
		Models:        buildUnstableSessionModelState(buildSessionModelState(a.agentService, a.mustSessionModel(req.SessionId))),
		Meta:          mergeMetaMaps(personaStateToMeta(buildSessionPersonaState(a.agentService, acpSession.Persona())), goalMeta(acpSession.Goal())),
	}, nil
}

// SetSessionPersona stores the requested persona on the ACP session for use in future prompts.
// This is a Pando-specific extension, not part of the standard ACP protocol.
func (a *PandoACPAgent) SetSessionPersona(ctx context.Context, sessionID acpsdk.SessionId, personaName string) error {
	a.logger.Printf("[ACP AGENT] SetSessionPersona: SessionID=%s, Persona=%s", sessionID, personaName)

	acpSession, err := a.getSession(sessionID)
	if err != nil {
		return err
	}
	personaName = normalizePersonaValue(personaName)
	if err := a.validatePersona(personaName); err != nil {
		return err
	}

	acpSession.SetPersona(personaName)
	a.logger.Printf("[ACP AGENT] SetSessionPersona: persona set to %q for session %s", personaName, sessionID)
	logging.Info("acp: session persona set", "session_id", string(sessionID), "persona", personaName)
	a.sendSessionConfigOptionsUpdate(ctx, sessionID)
	return nil
}

func (a *PandoACPAgent) HandleExtensionMethod(ctx context.Context, method string, params json.RawMessage) (any, error) {
	handler, ok := a.extensionHandlers[method]
	if !ok {
		return nil, fmt.Errorf("unknown extension method: %s", method)
	}
	return handler(ctx, params)
}

func (a *PandoACPAgent) getSession(sessionID acpsdk.SessionId) (*ACPServerSession, error) {
	a.sessionsMu.RLock()
	acpSession, exists := a.sessions[sessionID]
	a.sessionsMu.RUnlock()
	if !exists {
		return nil, fmt.Errorf("session not found: %s", sessionID)
	}
	return acpSession, nil
}

func (a *PandoACPAgent) validatePersona(personaName string) error {
	if personaName == "" {
		return nil
	}

	available := a.agentService.ListPersonas()
	for _, p := range available {
		if p == personaName {
			return nil
		}
	}
	return fmt.Errorf("unknown persona: %s", personaName)
}

func (a *PandoACPAgent) validateModel(modelID string) error {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return fmt.Errorf("model is required")
	}
	if modelID == autoModelValue {
		if !autoModeEnabled() {
			return fmt.Errorf("unknown model: %s (auto mode is disabled)", modelID)
		}
		return nil
	}
	for _, model := range a.agentService.AvailableModels() {
		if strings.TrimSpace(model.ID) == modelID {
			return nil
		}
	}
	return fmt.Errorf("unknown model: %s", modelID)
}

func (a *PandoACPAgent) sendCurrentModeUpdate(_ context.Context, sessionID acpsdk.SessionId, modeID string) {
	if a.conn == nil {
		return
	}
	acpSession, err := a.getSession(sessionID)
	if err != nil {
		return
	}
	if err := a.safeSessionUpdate(acpSession, sessionID, acpsdk.UpdateCurrentMode(acpsdk.SessionModeId(modeID))); err != nil {
		a.logger.Printf("[ACP AGENT] Failed to send current_mode_update for session %s: %v", sessionID, err)
	}
}

func (a *PandoACPAgent) sendSessionConfigOptionsUpdate(_ context.Context, sessionID acpsdk.SessionId) {
	if a.conn == nil {
		return
	}
	acpSession, err := a.getSession(sessionID)
	if err != nil {
		return
	}
	reconcileACPThinkingSession(a.agentService, acpSession)
	update := acpsdk.UpdateConfigOptions(buildSessionConfigOptions(a.agentService, acpSession))
	if err := a.safeSessionUpdate(acpSession, sessionID, update); err != nil {
		a.logger.Printf("[ACP AGENT] Failed to send config_option_update for session %s: %v", sessionID, err)
	}
}

func (a *PandoACPAgent) setSessionModelValue(acpSession *ACPServerSession, modelID string) {
	if acpSession == nil {
		return
	}
	acpSession.SetModel(modelID)
	reconcileACPThinkingSession(a.agentService, acpSession)
	// Push the pick to the agent right away. A model the agent switched to at
	// runtime lives in the same per-session override the next prompt would read,
	// so leaving it in place would let reconcileACPSessionModel undo this
	// explicit user choice before the next turn starts.
	a.agentService.SetSessionLLMOverrides(acpSession.PandoSessionID(), sessionLLMOverridesFor(acpSession))
}

func (a *PandoACPAgent) safeSessionUpdate(acpSession *ACPServerSession, sessionID acpsdk.SessionId, update acpsdk.SessionUpdate) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic sending session update: %v", r)
		}
	}()
	if acpSession == nil {
		return fmt.Errorf("session not found: %s", sessionID)
	}
	sendErr := acpSession.SendUpdate(update)
	if sendErr != nil && isEntityReleasedError(sendErr) {
		// The ACP client released this session entity (e.g. Zed closed the thread).
		// Remove it from our map so we stop sending updates to a ghost session.
		a.sessionsMu.Lock()
		delete(a.sessions, sessionID)
		a.sessionsMu.Unlock()
		acpSession.CancelDesignSubscription()
		a.logger.Printf("[ACP AGENT] Session %s removed: ACP client released the entity", sessionID)
	}
	return sendErr
}

// isEntityReleasedError returns true when the error originates from the ACP
// client reporting that the session entity was already released. Zed encodes
// this as a JSON-RPC -32603 error with data="entity released".
func isEntityReleasedError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "entity released")
}

func (a *PandoACPAgent) currentUsageSnapshot(ctx context.Context, acpSession *ACPServerSession) (used int, size int, ok bool) {
	if acpSession == nil {
		return 0, 0, false
	}
	sessionInfo, err := a.sessionService.GetSession(ctx, acpSession.PandoSessionID())
	if err != nil {
		a.logger.Printf("[ACP AGENT] Could not fetch session usage snapshot: %v", err)
		return 0, 0, false
	}
	used = int(sessionInfo.PromptTokens + sessionInfo.CompletionTokens)
	size = a.maxContextWindowForSession(acpSession, sessionInfo)
	return used, size, true
}

func (a *PandoACPAgent) maxContextWindowForSession(acpSession *ACPServerSession, sessionInfo ACPSessionInfo) int {
	if acpSession != nil {
		if model, ok := selectedACPModel(a.agentService, acpSession.Model()); ok && model.ContextWindow > 0 {
			return int(model.ContextWindow)
		}
	}
	if sessionInfo.ContextWindow > 0 {
		return int(sessionInfo.ContextWindow)
	}
	if model, ok := selectedACPModel(a.agentService, ""); ok && model.ContextWindow > 0 {
		return int(model.ContextWindow)
	}
	return 0
}

func (a *PandoACPAgent) sendUsageUpdate(ctx context.Context, sessionID acpsdk.SessionId, acpSession *ACPServerSession) {
	if acpSession == nil {
		return
	}
	used, size, ok := a.currentUsageSnapshot(ctx, acpSession)
	if !ok {
		return
	}
	if used < 0 {
		used = 0
	}
	if err := a.safeSessionUpdate(acpSession, sessionID, acpsdk.UpdateUsage(used, size)); err != nil {
		a.logger.Printf("[ACP AGENT] Failed to send usage_update for session %s: %v", sessionID, err)
	}
}

func (a *PandoACPAgent) currentSessionTitle(ctx context.Context, acpSession *ACPServerSession) string {
	if acpSession == nil {
		return ""
	}
	msgs, err := a.sessionService.GetMessages(ctx, acpSession.PandoSessionID())
	if err != nil || len(msgs) == 0 {
		return ""
	}
	for _, msg := range msgs {
		if msg.Role != message.User || msg.IsSystemUpdate() {
			continue
		}
		text := strings.TrimSpace(msg.Content().Text)
		if text != "" {
			return text
		}
	}
	return ""
}

func (a *PandoACPAgent) normalizeSystemMessage(ctx context.Context, acpSession *ACPServerSession, msg string) (*acpsdk.SessionUpdate, string, bool) {
	normalized := strings.TrimSpace(msg)
	if normalized == "" {
		return nil, "", true
	}
	lowerMsg := strings.ToLower(normalized)

	switch {
	case strings.Contains(lowerMsg, "selected persona:"):
		return nil, "", true
	case strings.Contains(lowerMsg, "auto-compacting context") || strings.Contains(lowerMsg, "compacting context"):
		return nil, "Compacting...", false
	case strings.Contains(lowerMsg, "context compacted"):
		if used, size, ok := a.currentUsageSnapshot(ctx, acpSession); ok {
			if used < 0 {
				used = 0
			}
			update := acpsdk.UpdateUsage(used, size)
			return &update, "\n\nCompacting completed.", false
		}
		return nil, "\n\nCompacting completed.", false
	case strings.Contains(lowerMsg, "continuing with trimmed history"):
		return nil, "Context compaction failed; continuing with trimmed history.", false
	case strings.Contains(lowerMsg, "retrying with fallback model"):
		return nil, normalized, false
	case strings.Contains(lowerMsg, "retrying due to rate limit"):
		return nil, normalized, false
	case strings.Contains(lowerMsg, "rate limit") && strings.Contains(lowerMsg, "attempt"):
		return nil, normalized, false
	case strings.Contains(lowerMsg, "authentication failed"):
		return nil, normalized, false
	case strings.Contains(lowerMsg, "oauth required"):
		return nil, "Authentication required. Please sign in again.", false
	case strings.Contains(lowerMsg, "quota exceeded") || strings.Contains(lowerMsg, "too many requests"):
		return nil, normalized, false
	default:
		return nil, normalized, false
	}
}

func (a *PandoACPAgent) sendRunStatusMeta(_ context.Context, sessionID acpsdk.SessionId, acpSession *ACPServerSession) {
	if a.conn == nil || acpSession == nil {
		return
	}
	messages := a.agentService.LastRunSystemMessages(acpSession.PandoSessionID())
	if len(messages) == 0 {
		return
	}
	meta := map[string]any{
		"pando:serverEvents": messages,
	}
	update := acpsdk.UpdateSessionInfo(acpsdk.SessionInfoUpdate{Meta: meta})
	if err := a.safeSessionUpdate(acpSession, sessionID, update); err != nil {
		a.logger.Printf("[ACP AGENT] Failed to send session_info_update meta for session %s: %v", sessionID, err)
	}
}

func parseSessionConfigOptionRequest(req acpsdk.SetSessionConfigOptionRequest) (acpsdk.SessionId, string, string, error) {
	switch {
	case req.ValueId != nil:
		return req.ValueId.SessionId, string(req.ValueId.ConfigId), strings.TrimSpace(string(req.ValueId.Value)), nil
	case req.Boolean != nil:
		return req.Boolean.SessionId, string(req.Boolean.ConfigId), boolToAskPermissionValue(req.Boolean.Value), nil
	default:
		return "", "", "", fmt.Errorf("invalid config option request")
	}
}

func parseAskPermissionValue(value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case askPermissionYesValue, "true":
		return true, nil
	case askPermissionNoValue, "false":
		return false, nil
	default:
		return false, fmt.Errorf("invalid askPermission value: %s", value)
	}
}

func defaultAskPermissionForMode(modeID string) bool {
	switch strings.TrimSpace(modeID) {
	case askModeID:
		return true
	case goalModeID:
		return !goalAutoApproveEnabled()
	default:
		return false
	}
}

func goalAutoApproveEnabled() bool {
	cfg := config.Get()
	if cfg == nil {
		return true
	}
	return cfg.Goal.AutoApprove
}

func dangerousGoalPatterns() []string {
	cfg := config.Get()
	if cfg == nil {
		return nil
	}
	return cfg.Goal.DangerousPatterns
}

func isDangerousPermissionRequest(req PermissionRequestData) bool {
	// Running a command outside the host sandbox always needs the user, even
	// in goal mode (see bash's sandbox_permissions escalation).
	if req.Action == actionExecuteUnsandboxed {
		return true
	}
	if !strings.EqualFold(strings.TrimSpace(req.ToolName), "bash") || req.Params == nil {
		return false
	}

	var params struct {
		Command string `json:"command"`
	}
	data, err := json.Marshal(req.Params)
	if err != nil {
		return false
	}
	if err := json.Unmarshal(data, &params); err != nil {
		return false
	}

	return safety.IsDangerousShellCommand(params.Command, dangerousGoalPatterns())
}

func (a *PandoACPAgent) configurePermissionMode(sessionID acpsdk.SessionId, mode string, askPermission bool) func() {
	if a.permissionService == nil {
		return func() {}
	}

	sid := string(sessionID)
	cleanup := func() {
		a.permissionService.RemoveAutoApproveSession(sid)
		a.permissionService.UnregisterSessionHandler(sid)
	}
	cleanup()

	switch {
	case askPermission:
		if a.conn == nil {
			a.logger.Printf("[ACP AGENT] Ask permission enabled for session %s but no ACP connection is available; using default permission handling", sessionID)
			return cleanup
		}
		bridge := NewACPPermissionBridge(a.conn, sessionID, a.logger)
		a.permissionService.RegisterSessionHandler(sid, bridge.Handle)
	case mode == goalModeID:
		goalBridge := func(req PermissionRequestData) bool {
			if !goalAutoApproveEnabled() {
				if a.conn == nil {
					a.logger.Printf("[ACP AGENT] Goal mode requires permission prompts for session %s but no ACP connection is available; denying tool %s", sessionID, req.ToolName)
					return false
				}
				return NewACPPermissionBridge(a.conn, sessionID, a.logger).Handle(req)
			}
			if !isDangerousPermissionRequest(req) {
				return true
			}
			if a.conn == nil {
				a.logger.Printf("[ACP AGENT] Dangerous goal-mode tool call requires confirmation but no ACP connection is available; denying tool %s", req.ToolName)
				return false
			}
			return NewACPPermissionBridge(a.conn, sessionID, a.logger).Handle(req)
		}
		a.permissionService.RegisterSessionHandler(sid, goalBridge)
	default:
		a.permissionService.AutoApproveSession(sid)
	}

	return cleanup
}

func validateModeID(modeID string) error {
	switch strings.TrimSpace(modeID) {
	case agentModeID, askModeID, goalModeID, cleanModeID:
		return nil
	default:
		return fmt.Errorf("unknown mode: %s", modeID)
	}
}

func (a *PandoACPAgent) mustSessionAskPermission(sessionID acpsdk.SessionId) bool {
	acpSession, err := a.getSession(sessionID)
	if err != nil {
		return false
	}
	return acpSession.AskPermission()
}

func (a *PandoACPAgent) mustSessionModel(sessionID acpsdk.SessionId) string {
	acpSession, err := a.getSession(sessionID)
	if err != nil {
		return ""
	}
	return sessionModelValue(a.agentService, acpSession)
}

func (a *PandoACPAgent) mustSessionThinkingStreamMode(sessionID acpsdk.SessionId) string {
	acpSession, err := a.getSession(sessionID)
	if err != nil {
		return defaultACPThinkingStreamMode
	}
	return acpSession.ThinkingStreamMode()
}

type extensionSetPersonaParams struct {
	SessionID string `json:"sessionId"`
	Name      string `json:"name"`
}

func (a *PandoACPAgent) handleExtensionSetPersona(ctx context.Context, params json.RawMessage) (any, error) {
	var req extensionSetPersonaParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("invalid params: %w", err)
		}
	}
	if strings.TrimSpace(req.SessionID) == "" {
		return nil, fmt.Errorf("sessionId is required")
	}

	if err := a.SetSessionPersona(ctx, acpsdk.SessionId(req.SessionID), strings.TrimSpace(req.Name)); err != nil {
		return nil, err
	}
	return personaGetResult{Active: strings.TrimSpace(req.Name)}, nil
}

func (a *PandoACPAgent) handleExtensionOpenCopilotUsage(context.Context, json.RawMessage) (any, error) {
	const url = "https://github.com/settings/copilot/features"
	if err := a.agentService.OpenCopilotUsage(); err != nil {
		return nil, err
	}
	return usageOpenResult{Opened: true, URL: url}, nil
}

// SetConnection stores a reference to the AgentSideConnection so the agent can
// stream session updates back to the client. Called by transport_stdio.go
// immediately after NewAgentSideConnection() returns.
//
// Re-send available commands for known sessions after a transport reconnect so
// clients that restore thread state can repopulate their slash-command UI.
// Unknown or released sessions are tolerated by sendAvailableCommandsUpdate,
// which keeps this best-effort replay from reintroducing hard reconnect errors.
// getConn returns the current AgentSideConnection under sessionsMu, for callers
// that run concurrently with SetConnection (e.g. async sessionUpdate goroutines).
func (a *PandoACPAgent) getConn() *acpsdk.AgentSideConnection {
	a.sessionsMu.RLock()
	defer a.sessionsMu.RUnlock()
	return a.conn
}

func (a *PandoACPAgent) SetConnection(conn *acpsdk.AgentSideConnection) {
	a.sessionsMu.Lock()
	a.conn = conn
	sessionIDs := make([]acpsdk.SessionId, 0, len(a.sessions))
	for id, sess := range a.sessions {
		sess.SetAgentConnection(conn)
		sessionIDs = append(sessionIDs, id)
	}
	a.sessionsMu.Unlock()

	if conn == nil {
		return
	}

	for _, sessionID := range sessionIDs {
		go a.sendAvailableCommandsUpdate(context.Background(), sessionID)
	}
}

// GetVersion returns the agent version.
func (a *PandoACPAgent) GetVersion() string {
	return a.version
}

// GetCapabilities returns the agent capabilities.
func (a *PandoACPAgent) GetCapabilities() acpsdk.AgentCapabilities {
	return a.capabilities
}

// StartNotificationBroadcast subscribes to the global notify bus and fans out
// each Notification to all currently active ACP sessions via a
// SessionSessionInfoUpdate with _meta["pando:notification"] carrying the payload.
// This allows ACP clients to receive LLM retry info, tool errors, LSP diagnostics,
// etc. in real time alongside the normal session stream.
//
// Call this in a goroutine after creating the agent; it blocks until ctx is done.
func (a *PandoACPAgent) StartNotificationBroadcast(ctx context.Context) {
	ch := notify.Subscribe(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-ch:
			if !ok {
				return
			}
			if event.Type != pubsub.CreatedEvent {
				continue
			}
			n := event.Payload
			meta := map[string]any{
				"pando:notification": map[string]any{
					"id":      n.ID,
					"time":    n.Time,
					"level":   string(n.Level),
					"source":  string(n.Source),
					"message": n.Message,
					"ttl":     int64(n.TTL),
				},
			}
			var visibleMessage string
			if n.Source == notify.SourceLLMProvider {
				if _, normalized, suppress := a.normalizeSystemMessage(ctx, nil, n.Message); !suppress {
					visibleMessage = normalized
				}
			}
			update := acpsdk.UpdateSessionInfo(acpsdk.SessionInfoUpdate{
				Meta: meta,
			})

			a.sessionsMu.RLock()
			sessions := make([]*ACPServerSession, 0, len(a.sessions))
			for _, sess := range a.sessions {
				sessions = append(sessions, sess)
			}
			a.sessionsMu.RUnlock()

			for _, sess := range sessions {
				if err := sess.SendUpdate(update); err != nil {
					if isEntityReleasedError(err) {
						a.sessionsMu.Lock()
						delete(a.sessions, sess.ID)
						a.sessionsMu.Unlock()
						sess.CancelDesignSubscription()
						a.logger.Printf("[ACP AGENT] Session %s removed during broadcast: ACP client released the entity", sess.ID)
					} else {
						a.logger.Printf("[ACP AGENT] Failed to broadcast notification to session %s: %v", sess.ID, err)
					}
					continue
				}
				if visibleMessage != "" {
					if err := sess.SendUpdate(acpsdk.UpdateAgentMessageText(visibleMessage)); err != nil {
						a.logger.Printf("[ACP AGENT] Failed to broadcast visible notification to session %s: %v", sess.ID, err)
					}
				}
			}
		}
	}
}
