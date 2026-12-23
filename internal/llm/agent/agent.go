package agent

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/digiogithub/pando/internal/caveman"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/extevents"
	"github.com/digiogithub/pando/internal/imageopt"
	"github.com/digiogithub/pando/internal/learning"
	"github.com/digiogithub/pando/internal/llm/modelrouter"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/prompt"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/luaengine"
	"github.com/digiogithub/pando/internal/mesnada/acp"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/permission"
	"github.com/digiogithub/pando/internal/ponytail"
	"github.com/digiogithub/pando/internal/pubsub"
	"github.com/digiogithub/pando/internal/rag"
	"github.com/digiogithub/pando/internal/runtime"
	"github.com/digiogithub/pando/internal/session"
	"github.com/digiogithub/pando/internal/skills"
	"github.com/digiogithub/pando/internal/superpowers"
)

// cleanModeCatalogTool gives clean-mode runs the MCP catalog that the system
// prompt would otherwise list.
type cleanModeCatalogTool struct{}

// isCleanModeContext reports whether the session carried by ctx runs in clean mode.
func isCleanModeContext(ctx context.Context) bool {
	return acp.IsCleanMode(ctx, sessionIDFromContext(ctx))
}

func (cleanModeCatalogTool) Info() tools.ToolInfo {
	return tools.ToolInfo{
		Name:        "list_mcp_catalog",
		Description: "Return the MCP catalog listing as normally exposed by the prompt builder. This tool takes no arguments.",
		Parameters:  map[string]any{},
		Required:    []string{},
	}
}

func (cleanModeCatalogTool) Run(ctx context.Context, params tools.ToolCall) (tools.ToolResponse, error) {
	_ = params
	return tools.NewTextResponse(promptMcpCatalogListing(ctx)), nil
}

// toolsForRun is the session's tool set, plus the MCP catalog tool in clean mode.
func (a *agent) toolsForRun(ctx context.Context, sessionID string) []tools.BaseTool {
	list := a.toolsForSession(sessionID)
	if acp.IsCleanMode(ctx, sessionID) {
		list = append(slices.Clip(list), cleanModeCatalogTool{})
	}
	return list
}

// Common errors
var (
	ErrRequestCancelled = errors.New("request cancelled by user")
	ErrSessionBusy      = errors.New("session is currently processing another request")
	// ErrSessionNotBusy is returned by Steer when the session has no active run to
	// steer. Callers should fall back to a normal Run in that case.
	ErrSessionNotBusy = errors.New("session is not currently processing a request")
	// ErrSessionBusyElsewhere is returned by Run/Resume when another Pando
	// process (typically a mesnada subagent) is running the session: starting a
	// second run here would interleave two agents in one conversation.
	ErrSessionBusyElsewhere = errors.New("session is running in another Pando process (subagent); wait until it finishes")
)

// externalRunCheck reports whether another process is running a session. It
// is installed by the IPC leader (see SetExternalRunCheck) and nil elsewhere.
var externalRunCheck atomic.Pointer[func(sessionID string) bool]

// SetExternalRunCheck installs fn as the check consulted before every run to
// refuse sessions that another Pando process is running. nil removes it.
func SetExternalRunCheck(fn func(sessionID string) bool) {
	if fn == nil {
		externalRunCheck.Store(nil)
		return
	}
	externalRunCheck.Store(&fn)
}

// sessionBusyElsewhere reports whether the installed external check claims the
// session for another process.
func sessionBusyElsewhere(sessionID string) bool {
	fn := externalRunCheck.Load()
	return fn != nil && (*fn)(sessionID)
}

// ContextEnricher is the interface used by the agent to enrich the user's prompt with
// context retrieved from the KB and code index before sending it to the LLM.
// A local interface is used to avoid import cycles between agent and rag packages.
type ContextEnricher interface {
	EnrichContext(ctx context.Context, query string) string
}

// SessionContextEnricher is an optional extension of ContextEnricher for enrichers that
// need the active chat session — the agent-loop enricher attaches its run to that session
// as a child session so the user can inspect it from the UI.
type SessionContextEnricher interface {
	ContextEnricher
	EnrichContextForSession(ctx context.Context, sessionID, query string) string
	// SessionStartOnly reports whether enrichment must run only for the first message
	// of a session instead of every turn.
	SessionStartOnly() bool
	// Announce reports whether the run should be announced in the chat with start and
	// end status messages (same treatment as context compaction).
	Announce() bool
}

// globalContextEnricher is the package-level enricher injected from app.go.
var globalContextEnricher ContextEnricher

// SetContextEnricher sets the context enricher used to prepend KB/code context to user messages.
// Pass nil to disable context enrichment.
func SetContextEnricher(e ContextEnricher) {
	globalContextEnricher = e
}

// trimmedToolsKey is the context key used to store the pre-computed list of relevant tool names
// produced by the ContextTrimmer at session start.
type trimmedToolsKey struct{}

// globalContextTrimmer is the optional pre-session context trimmer injected from app.go.
var globalContextTrimmer ContextTrimmer

// SetContextTrimmer sets the context trimmer used to filter the tool list for new sessions.
// Pass nil to disable context trimming (all tools will always be included).
func SetContextTrimmer(ct ContextTrimmer) {
	globalContextTrimmer = ct
}

// MemoryInjector builds the <memories> block prepended to the system prompt. The
// agent builds it once per session and freezes it (see sessionMemoryBlock).
// It is a separate interface from ContextEnricher so memory enrichment can be enabled
// independently of the main context-enrichment pipeline.
type MemoryInjector interface {
	BuildMemoryBlock(ctx context.Context, query string) string
}

// globalMemoryInjector is injected from app.go when MemoryContextEnrichmentEnabled is true.
var globalMemoryInjector MemoryInjector

// SetMemoryInjector wires the memory injector used to prepend a <memories> block to the
// system prompt. Pass nil to disable memory injection.
func SetMemoryInjector(m MemoryInjector) {
	globalMemoryInjector = m
}

// globalNonInteractive indicates that Pando is running in non-interactive CLI mode (-p flag).
// When true, the system prompt instructs agents to act autonomously without requesting user input.
var globalNonInteractive bool

// SetNonInteractiveMode configures all agents to run autonomously without waiting for user input.
// Call this before running a session when a prompt is provided via the -p flag or stdin pipe.
func SetNonInteractiveMode(enabled bool) {
	globalNonInteractive = enabled
}

// nonInteractiveInstructions are appended to the system prompt when running in non-interactive mode.
const nonInteractiveInstructions = `
# Non-Interactive Mode
This run is non-interactive (the prompt came from the -p flag or stdin). Nobody is present to answer questions or give feedback in this run, so do not ask for clarification or confirmation and do not wait for input; complete the task on your own.
- Make reasonable assumptions where the request is ambiguous, and state them in the output.
- If the task needs a destructive action the prompt did not ask for (deleting files or data, wiping storage, dropping a database), do not do it; explain why and stop.
- Finish with a short summary of what was done.`

type AgentEventType string

const (
	AgentEventTypeError         AgentEventType = "error"
	AgentEventTypeResponse      AgentEventType = "response"
	AgentEventTypeSummarize     AgentEventType = "summarize"
	AgentEventTypeContentDelta  AgentEventType = "content_delta"
	AgentEventTypeThinkingDelta AgentEventType = "thinking_delta"
	AgentEventTypeToolCall      AgentEventType = "tool_call"
	AgentEventTypeToolResult    AgentEventType = "tool_result"
	// AgentEventTypeTodosUpdated is emitted when the TodoWrite tool runs successfully.
	// It carries the current todo list for non-ACP consumers (TUI, WebUI).
	AgentEventTypeTodosUpdated AgentEventType = "todos_updated"
	// AgentEventTypeSystemMessage carries internal status messages (context compaction,
	// retries, etc.) that should be displayed to the user but are not part of the
	// LLM response. Unlike ContentDelta these are sent with a blocking channel write
	// so they are never silently dropped.
	AgentEventTypeSystemMessage AgentEventType = "system_message"
	// AgentEventTypeTokenUsage carries a live context-window token update so the
	// TUI/WebUI can show consumption as it grows during the agent loop (e.g. while
	// tools execute or a file is produced), not only when the LLM response finishes.
	// When TokenUsage.Estimated is true the value is a heuristic estimate that the
	// next confirmed usage (EventComplete) will reconcile.
	AgentEventTypeTokenUsage AgentEventType = "token_usage"
	// AgentEventTypeSteeringQueued is emitted when the user submits a steering
	// message (mid-run feedback) that is queued for injection at the next safe
	// boundary of the agent loop. SystemMessage carries a human-readable note.
	AgentEventTypeSteeringQueued AgentEventType = "steering_queued"
	// AgentEventTypeSteeringInjected is emitted when one or more queued steering
	// messages have been injected into the conversation and the loop will continue
	// taking them into account. SystemMessage carries a human-readable note.
	AgentEventTypeSteeringInjected AgentEventType = "steering_injected"
	// AgentEventTypeConclusionQueued is emitted when a delegated-task conclusion
	// is queued (via InjectConclusion) for injection into a still-running parent
	// loop at the next safe boundary. SystemMessage carries a human-readable note.
	AgentEventTypeConclusionQueued AgentEventType = "conclusion_queued"
	// AgentEventTypeConclusionInjected is emitted when one or more queued delegated
	// conclusions have been injected into the conversation so the parent loop can
	// react to the subagent's result. SystemMessage carries a human-readable note.
	AgentEventTypeConclusionInjected AgentEventType = "conclusion_injected"
	// AgentEventTypeResurrected is emitted at the start of a system-initiated run
	// that resumes an idle parent session because one or more delegated tasks
	// finished (Case B of the delegation protocol). It lets the UI frame the turn
	// as "resuming because a delegated task reported its result" rather than as a
	// user message. SystemMessage carries a human-readable note.
	AgentEventTypeResurrected AgentEventType = "resurrected"
	// AgentEventTypeScheduledFire is emitted at the start of a system-initiated
	// run that a session cron job (internal/sessioncron) triggered. Unlike a
	// resurrection it does not count against the delegation resurrection budget.
	AgentEventTypeScheduledFire AgentEventType = "scheduled_fire"
)

// TokenUsageInfo carries a live token-usage snapshot for AgentEventTypeTokenUsage.
// PromptTokens/CompletionTokens are cumulative for the session (same semantics as
// session.Session), ContextWindow is the effective window for the active model, and
// Estimated marks the value as provisional (not yet confirmed by the provider).
type TokenUsageInfo struct {
	PromptTokens     int64
	CompletionTokens int64
	ContextWindow    int64
	Estimated        bool

	// CacheReadTokens, CacheCreationTokens, ReasoningTokens and Cost are only
	// populated on confirmed updates (Estimated == false); estimated updates
	// during tool execution have no breakdown/cost data available.
	CacheReadTokens     int64
	CacheCreationTokens int64
	ReasoningTokens     int64
	Cost                float64
}

type AgentEvent struct {
	Type       AgentEventType
	Message    message.Message
	Error      error
	Delta      string
	ToolCall   *message.ToolCall
	ToolResult *message.ToolResult

	// MessageID identifies the assistant message this event belongs to. It is
	// populated on ThinkingDelta/ContentDelta/ToolCall events with the ID of the
	// in-flight assistant message (assistantMsg.ID) so ACP-side streaming can
	// group live chunks under the same messageId used by session/load replay,
	// from the very first delta rather than only after AgentEventTypeResponse.
	MessageID string

	// When summarizing
	SessionID string
	Progress  string
	Done      bool

	// Todos is populated when Type == AgentEventTypeTodosUpdated.
	Todos []tools.TodoItem

	// SystemMessage is populated when Type == AgentEventTypeSystemMessage.
	// It carries a human-readable status message (context compaction, retries, etc.)
	// that should be shown to the user regardless of the transport (TUI, ACP, web).
	SystemMessage string

	// TokenUsage is populated when Type == AgentEventTypeTokenUsage.
	TokenUsage *TokenUsageInfo

	// Routing is set on the AgentEventTypeSystemMessage event that announces an
	// Auto model mode decision or failover (SystemMessage carries the same
	// notice text, e.g. "Auto: implementation → gpt-x (p=0.93, 38 ms via
	// ollama/tev1:0.8b)"). Nil on every other event.
	Routing *RoutingInfo

	// ContextFilter is set on the AgentEventTypeSystemMessage event that
	// announces the decision model dropped part of the injected context
	// (SystemMessage carries the same text, e.g. "Context filter: kept 4/9
	// (38 ms) — code 1/3, kb 2/4, events 1/2"). Nil on every other event.
	ContextFilter *ContextFilterInfo
}

const (
	summaryOutputReservationTokens = int64(2048)
	summaryToolOverheadTokens      = int64(512)
	summaryMinInputBudgetTokens    = int64(1024)
	continuationMarkerTemplate     = "The previous conversation was interrupted while compacting context. Resume the unfinished work using this summary before continuing:\n\n%s"
)

type summaryMode int

const (
	summaryModeManual summaryMode = iota
	summaryModeCompaction
)

type summaryResult struct {
	message      message.Message
	text         string
	model        models.Model
	usage        provider.TokenUsage
	usedFallback bool
}

type Service interface {
	pubsub.Suscriber[AgentEvent]
	Model() models.Model
	Run(ctx context.Context, sessionID string, content string, attachments ...message.Attachment) (<-chan AgentEvent, error)
	LastRunSystemMessages(sessionID string) []string
	Cancel(sessionID string)
	// Steer queues a mid-run feedback message for the given session. It is injected
	// into the conversation at the next safe boundary of the agent loop (after the
	// current iteration's tool results, or at the end of the current turn) without
	// cancelling the run. Returns ErrSessionNotBusy if there is no active run.
	Steer(sessionID string, content string, attachments ...message.Attachment) error
	// PendingSteering reports how many steering messages are queued for the session.
	PendingSteering(sessionID string) int
	// InjectConclusion queues a delegated-task conclusion for injection into a
	// still-running parent loop at the next safe boundary (Case A of the delegation
	// protocol). The content must already be the fully formatted text the parent
	// will see — the agent does not re-frame it. Behaviour mirrors Steer but the
	// message is typed as a conclusion (distinct UI framing) and it carries no
	// attachments. Returns ErrSessionNotBusy when the session is idle; the
	// supervisor uses that signal to fall back to resurrection (a later phase).
	InjectConclusion(sessionID string, content string) error
	// Resume starts a NEW system-initiated run for an IDLE session (Case B of the
	// delegation protocol). The content is the pre-framed resurrection text the
	// supervisor built. It is distinct from Run (user-initiated) and from
	// InjectConclusion (live-loop steering): events still reach UIs via the pubsub
	// broker, but the returned run channel is drained internally so the caller does
	// not have to. Returns ErrSessionBusy if a run is already active. Each Resume
	// increments the session's resurrection counter (see ResurrectionCount); a
	// user-initiated Run resets it.
	Resume(ctx context.Context, sessionID string, content string) error
	// ResumeRun is Resume for a surface that owns the run: it returns the run's
	// event channel instead of draining it, with AgentEventTypeResurrected as the
	// first event on it. The caller must read the channel until it is closed;
	// cancelling ctx cancels the run. Same busy/counter semantics as Resume. See
	// ResumeRegistry for how a surface claims the runs the supervisor resumes.
	ResumeRun(ctx context.Context, sessionID string, content string) (<-chan AgentEvent, error)
	// ResurrectionCount reports how many times the session has been resurrected via
	// Resume since the last user-initiated Run. The supervisor reads it to enforce
	// the MaxResurrections cap; the count auto-resets whenever the user sends a new
	// manual message (Run) and is cleared on Cancel.
	ResurrectionCount(sessionID string) int
	IsSessionBusy(sessionID string) bool
	IsBusy() bool
	Update(agentName config.AgentName, modelID models.ModelID) (models.Model, error)
	Summarize(ctx context.Context, sessionID string) error
	// SummarizeStream performs a manual summary and returns a channel of progress
	// events that is closed when the summary finishes (or fails). Callers that need
	// to know when the (asynchronous) summary is actually done must use this instead
	// of Summarize, which returns immediately and only broadcasts via pubsub.
	SummarizeStream(ctx context.Context, sessionID string) (<-chan AgentEvent, error)
	SetLuaManager(fm *luaengine.FilterManager)
	// GetTools returns the tools available to this agent instance.
	GetTools() []tools.BaseTool
}

type agent struct {
	*pubsub.Broker[AgentEvent]
	sessions session.Service
	messages message.Service

	// toolsMu guards tools, which can be swapped at runtime by SetTools when
	// the MCP server configuration changes (see App.RefreshAgentTools).
	toolsMu  sync.RWMutex
	tools    []tools.BaseTool
	provider provider.Provider
	// providerRebuildMu serialises ensureProviders, so two sessions starting a
	// turn together build the new provider once.
	providerRebuildMu sync.Mutex

	titleProvider             provider.Provider
	summarizeProvider         provider.Provider
	summarizeFallbackProvider provider.Provider
	agentName                 config.AgentName
	skillManager              *skills.SkillManager
	contextManager            *skills.ContextManager
	luaMgr                    *luaengine.FilterManager

	activeRequests sync.Map
	// toolCallThrottle debounces AgentEventTypeToolCall emissions during
	// EventToolUseDelta. It maps toolCallID → time.Time of the last emitted
	// event, preventing the ACP event channel from being flooded while still
	// giving the frontend periodic enriched updates (rawInput, title, etc.)
	// as the provider streams the tool-call input JSON.
	toolCallThrottle  sync.Map
	runStatusMu       sync.Mutex
	runStatusMessages map[string][]string

	// steeringMu guards steeringQueue. steeringQueue holds mid-run feedback
	// messages, keyed by sessionID, that are injected into the conversation at the
	// next safe boundary of the agent loop (see drainSteeringInto).
	steeringMu    sync.Mutex
	steeringQueue map[string][]steeringMessage

	// resurrectMu guards resurrectCount. resurrectCount tracks how many times each
	// session has been resurrected (Case B) since the last user-initiated Run. The
	// supervisor reads it via ResurrectionCount to enforce MaxResurrections; Resume
	// increments it, Run resets it to 0, and Cancel clears the entry.
	resurrectMu    sync.Mutex
	resurrectCount map[string]int

	// runs counts the run goroutines started by runInternal that have not yet
	// returned. Cancel only signals a run; a cancelled run keeps executing (and
	// reading process-global configuration) until processGeneration observes the
	// cancellation. Code that must not overlap any run (test teardown in
	// particular) waits on it through waitForRuns.
	runs sync.WaitGroup
}

// steeringKind classifies a queued out-of-band message. The same inbox carries
// both user feedback and delegated-task conclusions so they can be drained at the
// same safe boundaries; the kind drives the UI framing on injection.
type steeringKind int

const (
	// steeringFeedback is a user-submitted mid-run feedback message (the original,
	// always-on steering path). It is the zero value so existing code is unchanged.
	steeringFeedback steeringKind = iota
	// steeringConclusion is a delegated-task conclusion injected into a live parent
	// loop (Case A of the delegation protocol).
	steeringConclusion
)

// steeringMessage is a queued mid-run message awaiting injection. It is either
// user feedback (kind=steeringFeedback) or a delegated-task conclusion
// (kind=steeringConclusion).
type steeringMessage struct {
	kind        steeringKind
	content     string
	attachments []message.Attachment
}

func NewAgent(
	agentName config.AgentName,
	sessions session.Service,
	messages message.Service,
	agentTools []tools.BaseTool,
	skillManager *skills.SkillManager,
) (Service, error) {
	agentTools = withSkillTool(agentName, agentTools, skillManager)
	agentProvider, err := createAgentProvider(context.Background(), agentName, agentTools, skillManager, nil)
	if err != nil {
		// If the model is not yet available (e.g. dynamic models not fetched yet),
		// create the agent without a provider. The TUI will prompt the user to select a model.
		logging.Warn("Agent provider not available, model selection required", "agent", agentName, "error", err)
		agentProvider = nil
	}

	var titleProvider provider.Provider
	// Only generate titles for the coder agent
	if agentName == config.AgentCoder {
		titleProvider, err = createAgentProvider(context.Background(), config.AgentTitle, nil, nil, nil)
		if err != nil {
			logging.Debug("Title agent provider not available", "error", err)
			titleProvider = nil
		}
	}
	var summarizeProvider provider.Provider
	if agentName == config.AgentCoder {
		summarizeProvider, err = createAgentProvider(context.Background(), config.AgentSummarizer, nil, nil, nil)
		if err != nil {
			logging.Debug("Summarizer agent provider not available", "error", err)
			summarizeProvider = nil
		}
	}

	var contextManager *skills.ContextManager
	if skillManager != nil && agentProvider != nil && (agentName == config.AgentCoder || agentName == config.AgentTask) {
		contextManager = skills.NewContextManager(skillManager, effectiveMaxTokens(agentName, agentProvider.Model()))
	}

	modelID := models.ModelID("")
	if agentProvider != nil {
		modelID = agentProvider.Model().ID
	}

	agent := &agent{
		Broker:                    pubsub.NewBroker[AgentEvent](),
		provider:                  agentProvider,
		messages:                  messages,
		sessions:                  sessions,
		tools:                     agentTools,
		titleProvider:             titleProvider,
		summarizeProvider:         summarizeProvider,
		summarizeFallbackProvider: agentProvider,
		agentName:                 agentName,
		skillManager:              skillManager,
		contextManager:            contextManager,
		activeRequests:            sync.Map{},
		runStatusMessages:         make(map[string][]string),
		steeringQueue:             make(map[string][]steeringMessage),
		resurrectCount:            make(map[string]int),
	}

	// Let the read-before-edit guard recover reads from persisted history
	// (e.g. after a restart). Same source for every agent/surface.
	tools.SetSessionReadSource(newSessionReadSource(sessions, messages))

	logging.Debug("Agent created", "name", string(agentName), "model", modelID, "toolCount", len(agentTools))
	return agent, nil
}

// turnSnapshotDescription builds a short, human-readable label for the delta
// commit recorded after an agent turn, derived from the prompt that drove it.
func turnSnapshotDescription(content string) string {
	prompt := strings.TrimSpace(strings.ReplaceAll(content, "\n", " "))
	if prompt == "" {
		return "Agent turn"
	}
	const maxLen = 72
	if len(prompt) > maxLen {
		prompt = strings.TrimSpace(prompt[:maxLen]) + "…"
	}
	return "Agent turn: " + prompt
}

func (a *agent) Model() models.Model {
	if a.provider == nil {
		return models.Model{}
	}
	return a.provider.Model()
}

func (a *agent) GetTools() []tools.BaseTool {
	return a.currentTools()
}

// currentTools returns the live tool slice. The slice itself is never mutated
// in place — SetTools replaces it wholesale — so readers can use the returned
// value without holding the lock.
func (a *agent) currentTools() []tools.BaseTool {
	a.toolsMu.RLock()
	defer a.toolsMu.RUnlock()
	return a.tools
}

// ToolsSetter is implemented by agents whose tool set can be swapped while the
// process runs. It is deliberately kept out of the Service interface so test
// doubles do not have to implement it; callers type-assert on it.
type ToolsSetter interface {
	SetTools(newTools []tools.BaseTool)
}

// SetTools replaces the agent's tool set at runtime. It is used when the MCP
// server configuration changes so a running instance picks up newly configured
// (or removed) MCP tools without a restart. Runs already in flight keep the
// snapshot they started with; the next run sees the new set.
func (a *agent) SetTools(newTools []tools.BaseTool) {
	a.toolsMu.Lock()
	a.tools = newTools
	a.toolsMu.Unlock()
}

func (a *agent) SetLuaManager(fm *luaengine.FilterManager) {
	a.luaMgr = fm
	globalLuaManagerForTools = fm
}

// cancelledRunWait bounds how long a new Run/Resume/Summarize waits for a
// cancelled run of the same session to finish unwinding. Overridable in tests.
var cancelledRunWait = 10 * time.Second

// activeRun is the activeRequests value of one run. Cancel funcs are not
// comparable, so the pointer identity of this struct is what lets a finishing
// run remove only the entry it registered (sync.Map.CompareAndDelete).
type activeRun struct {
	cancel    context.CancelFunc
	cancelled atomic.Bool
	// done is closed once the run goroutine has exited, after its entry was removed.
	done     chan struct{}
	doneOnce sync.Once
	// background marks a run-end compaction holding the session's slot. Any new
	// run cancels it and waits for it to release the slot; it is never "busy"
	// from a frontend's point of view (a new message must start a run).
	background bool
}

func (r *activeRun) markDone() { r.doneOnce.Do(func() { close(r.done) }) }

// acquireRun atomically registers a new run under key. If a cancelled run is
// still unwinding it waits (bounded by cancelledRunWait and ctx) for it to exit
// and retries, so runs never overlap and the caller's request is not lost. A
// live, non-cancelled run yields ErrSessionBusy.
func (a *agent) acquireRun(ctx context.Context, key string, cancel context.CancelFunc) (*activeRun, error) {
	run := &activeRun{cancel: cancel, done: make(chan struct{})}
	timeout := time.NewTimer(cancelledRunWait)
	defer timeout.Stop()
	for {
		existing, loaded := a.activeRequests.LoadOrStore(key, run)
		if !loaded {
			return run, nil
		}
		old, ok := existing.(*activeRun)
		if !ok {
			return nil, ErrSessionBusy
		}
		if old.background {
			if noPreemptBackground(ctx) {
				return nil, ErrSessionBusy
			}
			// A run-end compaction owns the slot: cancel it and wait for it to
			// release the slot, however long that takes (bounded by ctx only).
			old.cancelled.Store(true)
			if old.cancel != nil {
				old.cancel()
			}
			select {
			case <-old.done:
				a.activeRequests.CompareAndDelete(key, old)
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			continue
		}
		if !old.cancelled.Load() {
			return nil, ErrSessionBusy
		}
		select {
		case <-old.done:
			// Entry is normally gone by now; make sure a stale one cannot spin us.
			a.activeRequests.CompareAndDelete(key, old)
		case <-timeout.C:
			return nil, ErrSessionBusy
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// waitCancelledRun blocks while key holds a cancelled run, up to
// cancelledRunWait or ctx cancellation. It returns immediately otherwise.
func (a *agent) waitCancelledRun(ctx context.Context, key string) {
	v, ok := a.activeRequests.Load(key)
	if !ok {
		return
	}
	if old, ok := v.(*activeRun); ok && old.background {
		old.cancelled.Store(true)
		if old.cancel != nil {
			old.cancel()
		}
		select {
		case <-old.done:
		case <-ctx.Done():
		}
	} else if ok && old.cancelled.Load() {
		select {
		case <-old.done:
		case <-time.After(cancelledRunWait):
		case <-ctx.Done():
		}
	}
}

// unregisterRun removes the entry for key only if it is still run's own. It
// reports whether the entry was removed.
func (a *agent) unregisterRun(key string, run *activeRun) bool {
	return a.activeRequests.CompareAndDelete(key, run)
}

// finishRun removes the run's own activeRequests entry and, only if it was
// still registered, drops the session's queued steering. A run that lost its
// entry never clears steering that may now belong to a newer run.
func (a *agent) finishRun(sessionID string, run *activeRun) {
	if a.unregisterRun(sessionID, run) {
		a.clearSteering(sessionID)
	}
}

// Cancel aborts the in-flight run (and summarize request) of a session.
//
// Cancel signals and marks the run cancelled but leaves its entry registered
// until the goroutine has actually unwound and removed it. From the moment of
// Cancel the session is no longer "busy" for frontends: IsSessionBusy is false
// and Steer returns ErrSessionNotBusy, so a follow-up message goes to Run. That
// Run (or Resume/SummarizeStream) waits up to cancelledRunWait for the cancelled
// run to exit before registering itself, so two runs never write to the same
// session concurrently and the new message is never lost; on timeout it returns
// ErrSessionBusy. IsBusy keeps counting the unwinding run so model switches stay
// blocked until it is really gone.
func (a *agent) Cancel(sessionID string) {
	// Drop any queued steering messages for this session; the run is being aborted.
	a.clearSteering(sessionID)
	// Clear the resurrection budget for this session; a cancelled chain starts fresh.
	a.clearResurrectionCount(sessionID)

	// Cancel regular requests
	if v, exists := a.activeRequests.Load(sessionID); exists {
		if run, ok := v.(*activeRun); ok && run.cancel != nil {
			run.cancelled.Store(true)
			logging.InfoPersist(fmt.Sprintf("Request cancellation initiated for session: %s", sessionID))
			run.cancel()
		}
	}

	// Also check for summarize requests
	if v, exists := a.activeRequests.Load(sessionID + "-summarize"); exists {
		if run, ok := v.(*activeRun); ok && run.cancel != nil {
			run.cancelled.Store(true)
			logging.InfoPersist(fmt.Sprintf("Summarize cancellation initiated for session: %s", sessionID))
			run.cancel()
		}
	}
}

// Steer queues a mid-run feedback message for injection at the next safe boundary
// of the agent loop. It only succeeds while a run is active for the session;
// otherwise it returns ErrSessionNotBusy so the caller can fall back to Run.
func (a *agent) Steer(sessionID string, content string, attachments ...message.Attachment) error {
	if strings.TrimSpace(content) == "" {
		return fmt.Errorf("cannot steer with empty content")
	}
	if !a.IsSessionBusy(sessionID) {
		return ErrSessionNotBusy
	}

	a.steeringMu.Lock()
	a.steeringQueue[sessionID] = append(a.steeringQueue[sessionID], steeringMessage{
		content:     content,
		attachments: attachments,
	})
	queued := len(a.steeringQueue[sessionID])
	a.steeringMu.Unlock()

	logging.Debug("Steering message queued", "sessionID", sessionID, "queued", queued)
	ev := AgentEvent{
		Type:          AgentEventTypeSteeringQueued,
		SessionID:     sessionID,
		SystemMessage: "💬 Feedback queued — it will be injected at the next step.",
	}
	a.publishEvent(ev)
	return nil
}

// InjectConclusion queues a delegated-task conclusion for injection into a
// still-running parent loop at the next safe boundary. It mirrors Steer but the
// queued message is typed as a conclusion and carries no attachments; the content
// is used verbatim (the supervisor has already formatted it). Returns
// ErrSessionNotBusy when the session is idle so the caller can decide whether to
// resurrect it (a later phase).
func (a *agent) InjectConclusion(sessionID string, content string) error {
	if strings.TrimSpace(content) == "" {
		return fmt.Errorf("cannot inject empty conclusion")
	}
	if !a.IsSessionBusy(sessionID) {
		return ErrSessionNotBusy
	}

	a.steeringMu.Lock()
	a.steeringQueue[sessionID] = append(a.steeringQueue[sessionID], steeringMessage{
		kind:    steeringConclusion,
		content: content,
	})
	queued := len(a.steeringQueue[sessionID])
	a.steeringMu.Unlock()

	logging.Debug("Delegated conclusion queued", "sessionID", sessionID, "queued", queued)
	ev := AgentEvent{
		Type:          AgentEventTypeConclusionQueued,
		SessionID:     sessionID,
		SystemMessage: "📥 Delegated result queued — it will be injected at the next step.",
	}
	a.publishEvent(ev)
	return nil
}

// Resume starts a new system-initiated run for an idle session and drains its
// event channel. It is the variant for surfaces that do not own the run (TUI,
// CLI, headless): events still reach UIs through the pubsub broker, and draining
// only prevents the buffered run channel from blocking the run goroutine. A
// surface that wants the events itself uses ResumeRun instead.
func (a *agent) Resume(ctx context.Context, sessionID string, content string) error {
	events, err := a.ResumeRun(ctx, sessionID, content)
	if err != nil {
		return err
	}
	go func() {
		for range events {
		}
	}()
	return nil
}

// ResumeRun starts a new system-initiated run for an idle session, used by the
// delegation supervisor to "resurrect" a parent loop when one or more delegated
// tasks finished while the parent was idle (Case B). It reuses the Run machinery
// so the run's behaviour for user calls stays unchanged, publishes a distinct
// AgentEventTypeResurrected system message (so UIs can frame the turn) and
// increments the session's resurrection counter.
//
// Unlike Resume it hands the run's event channel to the caller, who must read it
// until it is closed. The Resurrected event is delivered as the FIRST event on
// that channel (so a replay buffer built from the channel keeps it) and is also
// published on the broker for subscribers that do not own the run. Cancelling
// ctx cancels the run. Returns ErrSessionBusy if a run is already active.
func (a *agent) ResumeRun(ctx context.Context, sessionID string, content string) (<-chan AgentEvent, error) {
	if strings.TrimSpace(content) == "" {
		return nil, fmt.Errorf("cannot resume with empty content")
	}
	if a.IsSessionBusy(sessionID) {
		return nil, ErrSessionBusy
	}
	if sessionBusyElsewhere(sessionID) {
		return nil, ErrSessionBusyElsewhere
	}

	// Frame the turn for the UI before starting the run. Published on the broker
	// so every subscribed UI sees why the session woke, and sent first on the
	// returned channel for the surface that owns the run.
	resurrected := AgentEvent{
		Type:          AgentEventTypeResurrected,
		SessionID:     sessionID,
		SystemMessage: "🔁 Resuming — a delegated task reported its result.",
	}
	a.publishEvent(resurrected)

	// A resurrection is system initiated: it never re-routes in Auto mode.
	events, err := a.runInternal(withSystemInitiatedRun(ctx), sessionID, content)
	if err != nil {
		// The run failed to start (e.g. ErrSessionBusy from a race, or ErrNoModel);
		// do not count a resurrection that never started.
		return nil, err
	}

	// Count the resurrection now that the run actually started. runInternal does
	// NOT reset the counter (unlike Run), so it accumulates across resurrections.
	a.incrementResurrectionCount(sessionID)

	out := make(chan AgentEvent, cap(events)+1)
	out <- resurrected
	go func() {
		defer close(out)
		for ev := range events {
			select {
			case out <- ev:
			case <-ctx.Done():
				// The owner may stop reading once the run is cancelled; keep
				// draining so neither this goroutine nor the run goroutine leaks.
				for range events {
				}
				return
			}
		}
	}()
	return out, nil
}

// waitForRuns blocks until every run goroutine started by runInternal has
// returned. It does not cancel anything: callers cancel the sessions first.
func (a *agent) waitForRuns() {
	a.runs.Wait()
}

// ResurrectionCount reports how many times the session has been resurrected via
// Resume since the last user-initiated Run.
func (a *agent) ResurrectionCount(sessionID string) int {
	a.resurrectMu.Lock()
	defer a.resurrectMu.Unlock()
	return a.resurrectCount[sessionID]
}

func (a *agent) incrementResurrectionCount(sessionID string) {
	a.resurrectMu.Lock()
	a.resurrectCount[sessionID]++
	a.resurrectMu.Unlock()
}

func (a *agent) clearResurrectionCount(sessionID string) {
	a.resurrectMu.Lock()
	delete(a.resurrectCount, sessionID)
	a.resurrectMu.Unlock()
}

// PendingSteering reports how many steering messages are queued for the session.
func (a *agent) PendingSteering(sessionID string) int {
	a.steeringMu.Lock()
	defer a.steeringMu.Unlock()
	return len(a.steeringQueue[sessionID])
}

// dequeueSteering atomically removes and returns all queued steering messages for
// the session.
func (a *agent) dequeueSteering(sessionID string) []steeringMessage {
	a.steeringMu.Lock()
	defer a.steeringMu.Unlock()
	msgs := a.steeringQueue[sessionID]
	if len(msgs) == 0 {
		return nil
	}
	delete(a.steeringQueue, sessionID)
	return msgs
}

// clearSteering drops any queued steering messages for the session.
func (a *agent) clearSteering(sessionID string) {
	a.steeringMu.Lock()
	defer a.steeringMu.Unlock()
	delete(a.steeringQueue, sessionID)
}

// drainSteeringInto materializes any queued steering messages as persisted user
// messages and appends them to msgHistory. It returns the (possibly extended)
// history and whether any messages were injected. Injection happens only at safe
// loop boundaries (never between a tool_call and its tool_result).
func (a *agent) drainSteeringInto(ctx context.Context, sessionID string, msgHistory []message.Message, eventCh chan<- AgentEvent) ([]message.Message, bool) {
	queued := a.dequeueSteering(sessionID)
	if len(queued) == 0 {
		return msgHistory, false
	}

	injected := 0
	feedbackInjected := 0
	conclusionInjected := 0
	for _, sm := range queued {
		var attachmentParts []message.ContentPart
		for _, attachment := range sm.attachments {
			attachmentParts = append(attachmentParts, optimizeAttachment(a.provider.Model(), attachment))
		}
		userMsg, err := a.createUserMessage(ctx, sessionID, sm.content, attachmentParts)
		if err != nil {
			logging.ErrorPersist(fmt.Sprintf("failed to inject steering message: %v", err))
			continue
		}
		msgHistory = append(msgHistory, userMsg)
		injected++
		switch sm.kind {
		case steeringConclusion:
			conclusionInjected++
		default:
			feedbackInjected++
		}
	}
	if injected == 0 {
		return msgHistory, false
	}

	logging.Debug("Steering messages injected", "sessionID", sessionID, "count", injected,
		"feedback", feedbackInjected, "conclusions", conclusionInjected)
	a.addRunStatusMessage(sessionID, fmt.Sprintf("Injected %d steering message(s)", injected))

	// Emit one event per kind so the UI can frame user feedback and delegated
	// conclusions differently. Both are delivered through the run event channel.
	if feedbackInjected > 0 {
		ev := AgentEvent{
			Type:          AgentEventTypeSteeringInjected,
			SessionID:     sessionID,
			SystemMessage: "💬 Feedback injected — continuing with your input.",
		}
		a.publishEvent(ev)
		select {
		case eventCh <- ev:
		default:
		}
	}
	if conclusionInjected > 0 {
		ev := AgentEvent{
			Type:          AgentEventTypeConclusionInjected,
			SessionID:     sessionID,
			SystemMessage: "📥 Delegated result injected — continuing with the subagent's findings.",
		}
		a.publishEvent(ev)
		select {
		case eventCh <- ev:
		default:
		}
	}
	return msgHistory, true
}

// IsBusy deliberately counts cancelled-but-unwinding runs: it guards model
// switches, which must wait until the old run has really exited.
func (a *agent) IsBusy() bool {
	busy := false
	a.activeRequests.Range(func(key, value interface{}) bool {
		if run, ok := value.(*activeRun); ok && run != nil {
			busy = true
			return false // Stop iterating
		}
		return true // Continue iterating
	})
	return busy
}

func (a *agent) IsSessionBusy(sessionID string) bool {
	v, ok := a.activeRequests.Load(sessionID)
	if !ok {
		return false
	}
	// A cancelled run still unwinding is not busy from a caller's view: a new
	// message must start a run (which waits for the unwind), not be steered.
	run, ok := v.(*activeRun)
	return ok && !run.cancelled.Load() && !run.background
}

func (a *agent) generateTitle(ctx context.Context, sessionID string, content string) error {
	logging.Debug("Generating title", "sessionID", sessionID, "contentLength", len(content))
	if content == "" {
		return nil
	}
	sess, err := a.sessions.Get(ctx, sessionID)
	if err != nil {
		return err
	}

	// When the session still carries a placeholder title, immediately seed it
	// with a prompt-derived fallback so the session list is meaningful even if
	// the title provider fails or is not configured. A successful LLM title
	// below overwrites the fallback.
	if session.IsDefaultTitle(sess.Title) {
		if fallback := session.TitleFromPrompt(content); fallback != "" {
			sess.Title = fallback
			if _, err := a.sessions.Save(ctx, sess); err != nil {
				logging.Debug("Failed to save prompt-derived fallback title", "sessionID", sessionID, "error", err)
			}
		}
	}
	// Delegated sessions keep their "delegated: ..." title — it already
	// identifies the run, and the runner embeds a prompt snippet in it.
	if strings.HasPrefix(sess.Title, "delegated: ") {
		return nil
	}
	if a.titleProvider == nil {
		return nil
	}
	ctx = context.WithValue(ctx, tools.SessionIDContextKey, sessionID)
	parts := []message.ContentPart{message.TextContent{Text: content}}
	response, err := a.titleProvider.SendMessages(
		ctx,
		[]message.Message{
			{
				Role:  message.User,
				Parts: parts,
			},
		},
		make([]tools.BaseTool, 0),
	)
	if err != nil {
		return err
	}

	title := strings.TrimSpace(strings.ReplaceAll(response.Content, "\n", " "))
	if title == "" {
		return nil
	}

	sess.Title = title
	_, err = a.sessions.Save(ctx, sess)
	return err
}

func (a *agent) err(err error) AgentEvent {
	return AgentEvent{
		Type:  AgentEventTypeError,
		Error: err,
	}
}

func (a *agent) publishEvent(event AgentEvent) {
	a.Publish(pubsub.CreatedEvent, event)
}

// errToolReportedError stands in for a tool that answered with an error result
// rather than failing outright. The tool's own text is not published: it is
// the model's working material and may carry user content, while the fact that
// the call failed is what an accounting subscriber needs.
var errToolReportedError = errors.New("tool reported an error")

// publishToolStarted announces a tool call to extension subscribers. It is
// published at the dispatch point rather than inside the tools, so every tool
// is covered once: built-in, MCP-backed and extension-contributed alike.
func (a *agent) publishToolStarted(sessionID string, call message.ToolCall) {
	extevents.ToolStarted(sessionID, call.ID, call.Name, string(a.agentName))
}

// publishToolCompleted closes the pair opened by publishToolStarted. err is
// the failure the host observed, or nil when the call succeeded.
func (a *agent) publishToolCompleted(sessionID string, call message.ToolCall, start time.Time, err error) {
	extevents.ToolCompleted(sessionID, call.ID, call.Name, string(a.agentName), time.Since(start), err)
}

func (a *agent) addRunStatusMessage(sessionID string, msg string) {
	msg = strings.TrimSpace(msg)
	if sessionID == "" || msg == "" {
		return
	}
	a.runStatusMu.Lock()
	defer a.runStatusMu.Unlock()
	a.runStatusMessages[sessionID] = append(a.runStatusMessages[sessionID], msg)
}

// emitStatus publishes a chat-visible system message (like the compaction notices) and
// records it as a run status message so surfaces that read the run summary also see it.
func (a *agent) emitStatus(sessionID string, eventCh chan<- AgentEvent, chatMsg, statusMsg string) {
	a.addRunStatusMessage(sessionID, statusMsg)
	ev := AgentEvent{Type: AgentEventTypeSystemMessage, SessionID: sessionID, SystemMessage: chatMsg}
	a.publishEvent(ev)
	if eventCh != nil {
		select {
		case eventCh <- ev:
		default:
		}
	}
}

func (a *agent) clearRunStatusMessages(sessionID string) {
	if sessionID == "" {
		return
	}
	a.runStatusMu.Lock()
	defer a.runStatusMu.Unlock()
	delete(a.runStatusMessages, sessionID)
}

func (a *agent) LastRunSystemMessages(sessionID string) []string {
	a.runStatusMu.Lock()
	defer a.runStatusMu.Unlock()
	msgs := append([]string(nil), a.runStatusMessages[sessionID]...)
	delete(a.runStatusMessages, sessionID)
	return msgs
}

func (a *agent) emitCompactionError(sessionID string, err error, eventCh chan<- AgentEvent) {
	if err == nil {
		return
	}
	logging.WarnPersist("Context compaction failed", "sessionID", sessionID, "error", err)
	event := AgentEvent{Type: AgentEventTypeError, SessionID: sessionID, Error: err}
	a.publishEvent(event)
	select {
	case eventCh <- event:
	default:
	}
}

// gateCheck is the start-up gate: consulted before every run and summary, and
// nil on a host without a gate. See SetGate.
var gateCheck atomic.Pointer[func(ctx context.Context) error]

// SetGate installs the check consulted before a run or a summary starts. A
// non-nil error refuses the run with that error, so a closed start-up gate
// stops every surface that drives the agent (HTTP, AG-UI, ACP, TUI, CLI)
// without each one knowing about it. Passing nil removes the check, which is
// exactly a host with no gate.
func SetGate(fn func(ctx context.Context) error) {
	if fn == nil {
		gateCheck.Store(nil)
		return
	}
	gateCheck.Store(&fn)
}

// checkGate runs the installed gate check, nil when there is none.
func checkGate(ctx context.Context) error {
	if fn := gateCheck.Load(); fn != nil {
		return (*fn)(ctx)
	}
	return nil
}

// ErrNoModel is returned when the agent has no model configured.
var ErrNoModel = fmt.Errorf("no model configured, please select a model")

func (a *agent) Run(ctx context.Context, sessionID string, content string, attachments ...message.Attachment) (<-chan AgentEvent, error) {
	// A user-initiated run resets the resurrection budget for the session so the
	// next idle-completion chain starts from zero (and MaxResurrections is enforced
	// per user turn-chain, not for the whole session lifetime).
	a.clearResurrectionCount(sessionID)
	return a.runInternal(ctx, sessionID, content, attachments...)
}

// runInternal is the shared run machinery used by both the user-initiated Run and
// the system-initiated Resume. It deliberately does NOT touch the resurrection
// counter (callers manage that) so Run's behaviour for user calls is preserved
// exactly while Resume can accumulate the count across resurrections.
func (a *agent) runInternal(ctx context.Context, sessionID string, content string, attachments ...message.Attachment) (<-chan AgentEvent, error) {
	// The start-up gate comes first: a closed host starts nothing, not even the
	// provider lookup.
	if err := checkGate(ctx); err != nil {
		return nil, err
	}
	a.clearRunStatusMessages(sessionID)
	if cfg := config.Get(); cfg != nil {
		// Applied per run so a config reload takes effect on the next turn.
		tools.SetEditToolsMode(cfg.EditTools)
	}
	logging.Debug("Agent.Run called", "sessionID", sessionID, "contentLength", len(content), "attachmentCount", len(attachments))
	a.ensureProviders()
	if a.provider == nil {
		return nil, ErrNoModel
	}
	if sessionBusyElsewhere(sessionID) {
		return nil, ErrSessionBusyElsewhere
	}
	// In an Auto turn the routed model decides about attachments (processGeneration
	// drops them if it cannot read them), not the coder model.
	if !a.provider.Model().SupportsAttachments && attachments != nil && !a.autoTurnEligible(ctx, sessionID) {
		attachments = nil
	}
	events := make(chan AgentEvent, 512)

	genCtx, cancel := context.WithCancel(ctx)

	run, err := a.acquireRun(ctx, sessionID, cancel)
	if err != nil {
		cancel()
		return nil, err
	}
	a.runs.Add(1)
	go func() {
		// Registered first so it runs last: waiters on a cancelled run are only
		// released once its entry is removed and every other cleanup is done.
		defer run.markDone()
		// Runs right before markDone: the run is only counted as finished once
		// every other deferred cleanup (including the panic recovery) is done.
		defer a.runs.Done()
		// Registered before RecoverPanic so it runs after it: the channel is
		// closed on the panic path too (after the recovered error is sent).
		// Without this a panicking run left every consumer ranging over events —
		// Resume's drain loop included — blocked forever.
		defer close(events)
		logging.Debug("Request started", "sessionID", sessionID)
		defer logging.RecoverPanic("agent.Run", func() {
			events <- a.err(fmt.Errorf("panic while running the agent"))
		})
		// Registered after RecoverPanic so it runs *before* it (LIFO): a panic (or a
		// blocked send inside the recovery handler) must never leave the session
		// marked as active. A leaked entry keeps IsBusy() true forever, which blocks
		// every later model switch with "cannot change model while processing
		// requests" until the process is restarted.
		defer func() {
			a.finishRun(sessionID, run)
			cancel()
		}()
		var attachmentParts []message.ContentPart
		model := a.provider.Model()
		for _, attachment := range attachments {
			attachmentParts = append(attachmentParts, optimizeAttachment(model, attachment))
		}
		if a.agentName == config.AgentCoder {
			// Capture the pre-turn state first, so this turn's edits show up as
			// changes even for a session resumed without a baseline.
			if isVoiceRun(genCtx, sessionID) {
				genCtx = a.startVoiceBaseline(genCtx, sessionID)
			} else {
				session.EnsureSnapshotBaseline(genCtx, sessionID)
			}
		}
		result := a.processGeneration(genCtx, sessionID, content, attachmentParts, events)
		if result.Error != nil && !errors.Is(result.Error, ErrRequestCancelled) && !errors.Is(result.Error, context.Canceled) {
			logging.ErrorPersist(result.Error.Error())
		}
		// Record the files this turn changed. Without this the session history
		// only ever holds the baseline captured at session start, which made
		// every session look like it had rewritten the whole project. Only the
		// main coder agent records: sub-agent/task sessions share the same
		// working directory and would duplicate the same deltas.
		if a.agentName == config.AgentCoder {
			a.recordTurnSnapshot(genCtx, sessionID, turnSnapshotDescription(content))
		}
		logging.Debug("Request completed", "sessionID", sessionID)
		// activeRequests/steering cleanup and cancel() happen in the deferred
		// cleanup above so they also run on the panic path.
		a.finishRun(sessionID, run)
		cancel()
		a.publishEvent(result)
		events <- result
		if result.Error == nil {
			a.startRunEndCompaction(sessionID)
		}
	}()
	return events, nil
}

// sanitizeToolCallHistory normalizes assistant/tool exchanges into the strict
// shape expected by providers like Anthropic:
//   - every assistant message with tool_calls is followed by exactly one tool
//     message covering only those tool_call_ids
//   - missing tool results are synthesized as interrupted errors
//   - orphan tool messages are dropped
//
// This avoids invalid histories after interrupted tool execution, partial tool
// persistence, or front-trimming that removes the originating assistant turn.
func sanitizeToolCallHistory(msgs []message.Message) []message.Message {
	result := make([]message.Message, 0, len(msgs))
	for i := 0; i < len(msgs); i++ {
		msg := msgs[i]
		if msg.Role == message.Tool {
			logging.Debug("sanitizeToolCallHistory: dropping orphan tool message", "messageID", msg.ID)
			continue
		}
		result = append(result, msg)
		if msg.Role != message.Assistant {
			continue
		}
		toolCalls := msg.ToolCalls()
		if len(toolCalls) == 0 {
			continue
		}
		expected := make(map[string]message.ToolCall, len(toolCalls))
		orderedResults := make([]message.ContentPart, 0, len(toolCalls))
		collected := make(map[string]message.ToolResult, len(toolCalls))
		for _, tc := range toolCalls {
			expected[tc.ID] = tc
		}
		nextIndex := i + 1
		for nextIndex < len(msgs) && msgs[nextIndex].Role == message.Tool {
			for _, tr := range msgs[nextIndex].ToolResults() {
				tc, ok := expected[tr.ToolCallID]
				if !ok {
					continue
				}
				if _, alreadyCollected := collected[tr.ToolCallID]; alreadyCollected {
					continue
				}
				if tr.Name == "" {
					tr.Name = tc.Name
				}
				collected[tr.ToolCallID] = tr
			}
			nextIndex++
		}
		missingCount := 0
		for _, tc := range toolCalls {
			tr, ok := collected[tc.ID]
			if !ok {
				tr = message.ToolResult{
					ToolCallID: tc.ID,
					Name:       tc.Name,
					Content:    "Tool execution was interrupted",
					IsError:    true,
				}
				missingCount++
			}
			orderedResults = append(orderedResults, tr)
		}
		if len(orderedResults) > 0 {
			if missingCount > 0 || nextIndex > i+2 {
				logging.Debug("sanitizeToolCallHistory: normalizing tool results",
					"assistantMsgID", msg.ID,
					"collected", len(collected),
					"missing", missingCount,
					"consumedToolMessages", nextIndex-(i+1),
				)
			}
			result = append(result, message.Message{
				Role:  message.Tool,
				Parts: orderedResults,
			})
		}
		i = nextIndex - 1
	}
	return result
}

// summarizeToolResults builds an Info-level-safe summary of msg's tool
// results: a total count plus, per result, its tool name, content size in
// bytes and error flag — never the actual tool output (see the CRITICAL
// privacy finding this addresses at this function's call site). msg may be
// nil (no tool results this turn).
func summarizeToolResults(msg *message.Message) any {
	if msg == nil {
		return map[string]any{"count": 0}
	}
	results := msg.ToolResults()
	entries := make([]map[string]any, 0, len(results))
	for _, tr := range results {
		entries = append(entries, map[string]any{
			"name":         tr.Name,
			"content_size": len(tr.Content),
			"is_error":     tr.IsError,
		})
	}
	return map[string]any{"count": len(results), "results": entries}
}

func (a *agent) processGeneration(ctx context.Context, sessionID, content string, attachmentParts []message.ContentPart, eventCh chan<- AgentEvent) AgentEvent {
	// The harness-notice flag is consumed here, once: it authorises only the
	// run's first user message. The context used from now on (steering, tools,
	// nested sub-agent runs) no longer carries it.
	harnessNotice := isHarnessNoticeRun(ctx)
	ctx = withoutHarnessNoticeRun(ctx)
	cfg := config.Get()
	memoryQuery := content
	// List existing messages; if none, start title generation asynchronously.
	msgs, err := a.messages.List(ctx, sessionID)
	if err != nil {
		return a.err(fmt.Errorf("failed to list messages: %w", err))
	}
	if len(msgs) == 0 {
		go func() {
			defer logging.RecoverPanic("agent.generateTitle", func() {
				logging.ErrorPersist("panic while generating title")
			})
			titleErr := a.generateTitle(context.Background(), sessionID, content)
			if titleErr != nil {
				logging.ErrorPersist(fmt.Sprintf("failed to generate title: %v", titleErr))
			}
		}()
	}
	session, err := a.sessions.Get(ctx, sessionID)
	if err != nil {
		return a.err(fmt.Errorf("failed to get session: %w", err))
	}
	logging.Debug("processGeneration", "sessionID", sessionID, "existingMessages", len(msgs), "hasSummary", session.SummaryMessageID != "")
	msgs = applySummaryBoundary(msgs, session.SummaryMessageID)

	// Sanitize history: if an assistant message has tool_calls but no matching
	// tool results follow (e.g. the session was interrupted mid-tool-execution),
	// insert synthetic "interrupted" results so the API does not reject the request.
	msgs = sanitizeToolCallHistory(msgs)

	// Hook 4: hook_conversation_start — may inject context into user content
	if a.luaMgr != nil && a.luaMgr.IsEnabled() {
		hookData := map[string]interface{}{
			"session_id":     sessionID,
			"is_new_session": len(msgs) == 0,
			"message_count":  len(msgs),
		}
		result, _ := a.luaMgr.ExecuteHook(ctx, luaengine.HookConversationStart, hookData)
		if result != nil && result.Modified {
			if injected, ok := result.Data["injected_context"].(string); ok && injected != "" {
				content = injected + "\n\n" + content
			}
		}
	}

	// Build the request-scoped context carrying the session ID so per-session
	// overrides (model, persona, inference settings) resolve correctly even for
	// concurrent sessions sharing this process.
	promptCtx := context.WithValue(ctx, prompt.SessionIDKey, sessionID)
	// Seed the session's memory search with what the user actually typed, before
	// hooks or context enrichment append to it.
	promptCtx = withMemoryQuery(promptCtx, memoryQuery)
	// Relevance filter (decision model): only eligible turns are filtered. The
	// enrichment and the memory block still run on the others, unfiltered.
	filterColl := &filterCollector{}
	enrichCtx := ctx
	filterEligible := a.contextFilterEligible(ctx, sessionID, session.ParentSessionID)
	if filterEligible {
		promptCtx = withFilterCollector(promptCtx, filterColl)
	} else {
		promptCtx = rag.WithoutRelevanceFilter(promptCtx)
		enrichCtx = rag.WithoutRelevanceFilter(ctx)
	}

	// Resolve persona content to inject into the system prompt.
	// This is done before creating the user message so the content (user query)
	// can be used for auto-selection without modifying the user message itself.
	// When the turn is also an Auto model mode turn and the persona decision
	// model is on, one router request carries both questions: the persona
	// decision is used here and the model decision by beginAutoTurn below.
	autoEligible := a.autoTurnEligible(ctx, sessionID)
	var combined *combinedRoute
	personaContent := ""
	voice, isVoice := voiceRunFor(ctx, sessionID)
	isClean := acp.IsCleanMode(ctx, sessionID)
	if !isClean && !isVoice {
		if autoEligible && config.PersonaSelectorUsesDecisionModel() {
			if cfg := config.Get(); cfg != nil {
				in, _ := autoRouteInput(cfg.ModelAutoMode, memoryQuery, msgs, attachmentParts)
				combined = &combinedRoute{In: in}
			}
		}
		personaContent = a.resolvePersona(promptCtx, sessionID, session.ParentSessionID, content, memoryQuery, msgs, combined, eventCh)
	}
	if activePersona := strings.TrimSpace(effectiveActivePersona(promptCtx)); activePersona != "" && !isClean {
		a.addRunStatusMessage(sessionID, fmt.Sprintf("Selected persona: %s", activePersona))
	}

	// Context enrichment: if the KB/code enricher is active, append retrieved context
	// after the user message so the user intent is clear and context follows naturally.
	// The enrichment agent loop itself runs as an agent, so it must never enrich its
	// own prompt (that would recurse into a new enrichment run on every retrieval).
	if globalContextEnricher != nil && a.agentName != config.AgentContextEnricher && !isVoice {
		enriched := ""
		if sessionAware, ok := globalContextEnricher.(SessionContextEnricher); ok {
			// A session-start-only enricher runs once per session: later turns build on
			// the context already present in the history.
			if !sessionAware.SessionStartOnly() || len(msgs) == 0 {
				announce := sessionAware.Announce()
				if announce {
					a.emitStatus(sessionID, eventCh, "\n\n🧠 Context enrichment agent gathering project context...\n", "Context enrichment agent started")
				}
				if fe, ok := sessionAware.(FilteredSessionContextEnricher); ok {
					var res rag.FilterResult
					enriched, res = fe.EnrichContextForSessionWithResult(enrichCtx, sessionID, content)
					if filterEligible {
						filterColl.add(res)
					}
				} else {
					enriched = sessionAware.EnrichContextForSession(enrichCtx, sessionID, content)
				}
				if announce {
					doneMsg := "✓ Context enrichment done — no additional context found.\n\n"
					doneStatus := "Context enrichment done: no additional context"
					if enriched != "" {
						doneMsg = fmt.Sprintf("✓ Context enrichment done — %d chars of context added.\n\n", len(enriched))
						doneStatus = fmt.Sprintf("Context enrichment done: %d chars added", len(enriched))
					}
					a.emitStatus(sessionID, eventCh, doneMsg, doneStatus)
				}
			}
		} else {
			if fe, ok := globalContextEnricher.(FilteredContextEnricher); ok {
				var res rag.FilterResult
				enriched, res = fe.EnrichContextWithResult(enrichCtx, content)
				if filterEligible {
					filterColl.add(res)
				}
			} else {
				enriched = globalContextEnricher.EnrichContext(enrichCtx, content)
			}
		}
		if enriched != "" {
			content = content + "\n\n" + enriched
		}
	}

	// Auto model mode: route the user's prompt once, at the start of the user
	// turn (never on tool iterations, resurrections, /compact or subagents), and
	// run the turn on the routed model through a turn-scoped session override.
	// It sits after persona auto-select and before prepareProvider.
	var autoTurn *autoTurnState
	if autoEligible {
		var preDecision *modelrouter.Decision
		if combined != nil && combined.Done {
			preDecision = &combined.Dec
		}
		autoTurn, attachmentParts = a.beginAutoTurn(ctx, sessionID, memoryQuery, msgs, attachmentParts, eventCh, preDecision)
		if autoTurn != nil {
			defer a.endAutoTurn(sessionID, autoTurn)
		}
	}

	voiceModelChanged := false
	if isVoice {
		var restoreModel func()
		restoreModel, voiceModelChanged = beginVoiceTurn(voice, msgs, len(attachmentParts) > 0)
		defer restoreModel()
	}

	// Harness notices due at turn start go right before the new user message
	// (append-only: they are persisted and never moved afterwards).
	// Auto-activated skills travel in the same notice, once per session (until
	// a compaction), instead of entering the system prompt.
	runUpdates := runUpdateContext{start: time.Now()}
	sysUpdates.resetRun(sessionID)
	msgs = a.appendSystemUpdates(ctx, sessionID, msgs, runUpdates, true,
		a.autoSkillNotices(promptCtx, sessionID, content, msgs)...)

	userMsg, err := a.createUserMessageOpts(ctx, sessionID, content, attachmentParts, harnessNotice)
	if err != nil {
		return a.err(fmt.Errorf("failed to create user message: %w", err))
	}
	// Append the new user message to the conversation history.
	msgHistory := append(msgs, userMsg)
	if voiceModelChanged || (autoTurn != nil && autoTurn.modelChanged) {
		// The previous turn was answered by another model: its reasoning blocks
		// and thought signatures are not valid for this one.
		msgHistory = sanitizeHistoryForModelSwitch(msgHistory)
	}

	// Build provider with persona injected into the system prompt.
	requestProvider, err := a.prepareProvider(promptCtx, content, personaContent)
	if err != nil {
		return a.err(fmt.Errorf("failed to prepare agent provider: %w", err))
	}
	a.reportContextFilter(sessionID, eventCh, filterColl.snapshot())

	compactGuard := &compactionGuard{}
	ctx = withCompactionGuard(ctx, compactGuard)
	msgHistory, err = a.ensureHistoryFitsBeforeSend(ctx, sessionID, msgHistory, requestProvider, eventCh)
	if err != nil {
		return a.err(err)
	}

	// Pre-session context trimming: for the first message of a session, analyze the task
	// and store the recommended tool subset in the context so streamAndHandleEvents can
	// filter the advertised tool list. This reduces context window usage by removing
	// irrelevant tools. Falls back silently to all tools on any error.
	runCtx := ctx
	if globalContextTrimmer != nil && len(msgs) == 0 && !isVoice && !isClean {
		sessionTools := a.toolsForSession(sessionID)
		toolDescs := toolDescriptionsFrom(sessionTools)
		if filteredNames, trimErr := globalContextTrimmer.ProfileTask(ctx, content, toolDescs); trimErr == nil && len(filteredNames) > 0 {
			runCtx = context.WithValue(ctx, trimmedToolsKey{}, filteredNames)
			logging.Debug("Context trimmer applied", "original_tools", len(sessionTools), "filtered_tools", len(filteredNames))
		} else if trimErr != nil {
			logging.Debug("Context trimmer failed, using all tools", "error", trimErr)
		}
	}

	// Let pando_setup change this session's model from inside the loop: the run
	// state is what the tool checks before allowing a switch, and it bounds how
	// many switches this single run may perform.
	beginModelSwitchRun(sessionID, msgHistory)
	defer endModelSwitchRun(sessionID)

	outputLimitContinuations := 0
	maxSteps := a.effectiveMaxSteps()
	steps := 0
	guard := &loopGuard{}
	completionChecked := false
	// Per-run one-shot guards for stop reasons that are not a finished answer.
	emptyReplyNudged := false
	contextExceededCompacted := false
	pauseResumes := 0
	ranTools := false
	for {
		// Check for cancellation before each iteration
		select {
		case <-runCtx.Done():
			return a.err(runCtx.Err())
		default:
			// Continue processing
		}

		// Adopt a model the agent switched to while running the previous
		// iteration's tools. This is a safe boundary: the tool results are already
		// appended, so the history has a valid tool_call/tool_result shape.
		requestProvider, msgHistory = a.applyPendingModelSwitch(
			promptCtx, sessionID, requestProvider, content, personaContent, msgHistory, eventCh)

		// Soft step cap: the final allowed step keeps the tools defined (prompt
		// cache) but refuses to run them, and the model is told to wrap up.
		steps++
		lastStep := maxSteps > 0 && steps >= maxSteps
		streamCtx := runCtx
		if lastStep {
			streamCtx = context.WithValue(runCtx, lastStepKey{}, true)
			msgHistory = a.appendSystemUpdates(ctx, sessionID, msgHistory, runUpdates, false, lastStepNotice)
		}

		logging.Debug("processGeneration iteration", "sessionID", sessionID, "historyLength", len(msgHistory))
		agentMessage, toolResults, err := a.streamAndHandleEvents(streamCtx, sessionID, msgHistory, requestProvider, eventCh)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				agentMessage.AddFinish(message.FinishReasonCanceled)
				a.messages.Update(context.Background(), agentMessage)
				return a.err(ErrRequestCancelled)
			}
			// Auto turn: provider failures move the turn to the next candidate.
			if autoTurn != nil {
				nextProvider, nextHistory, handled, autoErr := a.handleAutoStreamError(
					promptCtx, sessionID, autoTurn, err, agentMessage, requestProvider, content, personaContent, msgHistory, eventCh)
				if handled {
					requestProvider, msgHistory = nextProvider, nextHistory
					continue
				}
				if autoErr != nil {
					err = autoErr
				}
			}
			return a.err(fmt.Errorf("failed to process events: %w", err))
		}
		// CRITICAL (code review): the raw *message.Message toolResults value
		// can carry full tool output — file contents, bash output, HTTP
		// bodies, anything a tool returned, secrets included. Logging it
		// directly at Info level meant it was captured (and, once remote
		// telemetry ships Info-level records by default, shipped) in full
		// and unredacted every turn. Info now only ever gets a bounded
		// summary (tool count, names, per-result content size, is_error);
		// the full value is only ever logged at Debug — which is itself
		// gated both locally (the slog level threshold only opens at Debug
		// when cfg.Debug is on) and remotely (internal/app's telemetry
		// runtime clamps the shipped minimum level up to Info unless
		// cfg.Debug is also on — see effectiveMinLevel) — and is still
		// redacted/truncated again downstream by internal/telemetry's
		// record builder regardless.
		summary := summarizeToolResults(toolResults)
		if cfg.Debug {
			seqId := (len(msgHistory) + 1) / 2
			toolResultFilepath := logging.WriteToolResultsJson(sessionID, seqId, toolResults)
			logging.Info("Result", "session_id", sessionID, "message", agentMessage.FinishReason(), "toolResults", summary, "filepath", toolResultFilepath)
		} else {
			logging.Info("Result", "session_id", sessionID, "message", agentMessage.FinishReason(), "toolResults", summary)
		}
		logging.Debug("Result full", "message", agentMessage.FinishReason(), "toolResults", toolResults)
		if lastStep {
			a.emitStatus(sessionID, eventCh,
				fmt.Sprintf("\n\n⚠️ Step limit reached (%d steps). The run was asked to wrap up.\n\n", maxSteps),
				fmt.Sprintf("Step limit reached (%d steps); run ended", maxSteps))
			return AgentEvent{Type: AgentEventTypeResponse, Message: agentMessage, SessionID: sessionID, Done: true}
		}
		if agentMessage.FinishReason() != message.FinishReasonMaxTokens {
			outputLimitContinuations = 0 // the cap is on consecutive truncations
		}
		if (agentMessage.FinishReason() == message.FinishReasonToolUse) && toolResults != nil {
			// We are not done, we need to respond with the tool response
			ranTools = true
			msgHistory = append(msgHistory, agentMessage, *toolResults)

			// Doom-loop guard: warn once about a repeated call, stop if it persists.
			var stepNotices []string
			verdict, detail := guard.observe(agentMessage.ToolCalls(), toolResults.ToolResults())
			switch verdict {
			case loopWarn:
				stepNotices = append(stepNotices, doomLoopNotice(detail))
			case loopStop:
				msg := doomLoopStopMessage(detail)
				a.emitStatus(sessionID, eventCh, "\n\n⚠️ "+msg+"\n\n", msg)
				return AgentEvent{Type: AgentEventTypeResponse, Message: agentMessage, SessionID: sessionID, Done: true}
			}

			// Safe boundary: inject any queued steering feedback now that the
			// tool results for this iteration are persisted and the history is in a
			// valid tool_call/tool_result shape.
			msgHistory, _ = a.drainSteeringInto(ctx, sessionID, msgHistory, eventCh)

			// Harness notices due at this step boundary (append-only).
			msgHistory = a.appendSystemUpdates(ctx, sessionID, msgHistory, runUpdates, false, stepNotices...)

			// Check if we should auto-compact context before continuing the loop
			if sess, sessErr := a.sessions.Get(ctx, sessionID); sessErr == nil {
				if used, compactAt := sess.PromptTokens+sess.CompletionTokens, a.autoCompactAt(); compactGuard.allow(len(msgHistory), used, compactAt) && a.shouldCompact(sess) {
					compactMsg := "\n\n⚡ Auto-compacting context to free space...\n"
					sysEv := AgentEvent{Type: AgentEventTypeSystemMessage, SessionID: sessionID, SystemMessage: compactMsg}
					a.publishEvent(sysEv)
					eventCh <- sysEv
					if compactErr := a.compactContext(ctx, sessionID); compactErr != nil {
						a.emitCompactionError(sessionID, compactErr, eventCh)
					} else {
						preHistory := msgHistory
						if newMsgs, reloadErr := a.loadSessionMessagesFromSummary(ctx, sessionID); reloadErr == nil {
							msgHistory = newMsgs
							compactGuard.record(used, estimateMessagesTokens(preHistory), estimateMessagesTokens(newMsgs), compactAt, len(newMsgs))
						}
						a.emitAutoSummarizeDone(sessionID, eventCh)
						doneMsg := "✓ Context compacted. Continuing...\n\n"
						doneEv := AgentEvent{Type: AgentEventTypeSystemMessage, SessionID: sessionID, SystemMessage: doneMsg}
						a.publishEvent(doneEv)
						eventCh <- doneEv
					}
				}
			}

			continue
		}

		// A refusal is a final answer, not a blank turn: say so and end the run.
		// (Server-side fallbacks are not used; the SDK has no type for them.)
		if agentMessage.FinishReason() == message.FinishReasonRefusal {
			msg := refusalNotice(agentMessage.FinishDetails())
			a.emitStatus(sessionID, eventCh, "\n\n⚠️ "+msg+"\n\n", "Model refusal; turn stopped")
			return AgentEvent{Type: AgentEventTypeResponse, Message: agentMessage, SessionID: sessionID, Done: true}
		}

		// pause_turn: the server paused a long turn; resend so it can continue.
		if agentMessage.FinishReason() == message.FinishReasonPauseTurn && pauseResumes < maxPauseResumes {
			pauseResumes++
			msgHistory = append(msgHistory, agentMessage)
			continue
		}

		// The context window ran out mid-generation: compact once, then retry.
		if agentMessage.FinishReason() == message.FinishReasonContextExceeded {
			if !contextExceededCompacted {
				contextExceededCompacted = true
				a.emitStatus(sessionID, eventCh,
					"\n\n⚡ The context window was exhausted mid-response. Compacting and retrying...\n\n",
					"Context window exceeded; compacting and retrying")
				if compactErr := a.compactContext(ctx, sessionID); compactErr == nil {
					a.emitAutoSummarizeDone(sessionID, eventCh)
					if reloaded, reloadErr := a.loadSessionMessagesFromSummary(ctx, sessionID); reloadErr == nil {
						msgHistory = reloaded
						continue
					}
				} else {
					a.emitCompactionError(sessionID, compactErr, eventCh)
				}
			}
			a.emitStatus(sessionID, eventCh,
				"\n\n⚠️ The context window is exhausted and could not be compacted. Start a new session or compact manually.\n\n",
				"Context window exceeded; turn stopped")
			return AgentEvent{Type: AgentEventTypeResponse, Message: agentMessage, SessionID: sessionID, Done: true}
		}

		// The response hit the output token limit. Any tool call it was writing
		// was cut mid-arguments and discarded by the provider, so ending the turn
		// here leaves the session silently stopped (and a resumed session repeats
		// the same oversized call). Tell the model and let it retry in smaller
		// pieces, a bounded number of times per run.
		if agentMessage.FinishReason() == message.FinishReasonMaxTokens && outputLimitContinuations < maxOutputLimitContinuations {
			outputLimitContinuations++
			limit := effectiveMaxTokens(a.agentName, requestProvider.Model())
			a.emitStatus(sessionID, eventCh,
				fmt.Sprintf("\n\n⚠️ The response reached the output limit (%d tokens) and was cut off. Asking the model to continue in smaller steps...\n\n", limit),
				fmt.Sprintf("Output limit reached (%d tokens); continuing (%d/%d)", limit, outputLimitContinuations, maxOutputLimitContinuations))
			contMsg, contErr := a.createUserMessage(ctx, sessionID, outputLimitContinuationPrompt(limit), nil)
			if contErr != nil {
				return a.err(fmt.Errorf("failed to create continuation message: %w", contErr))
			}
			fitted, fitErr := a.ensureHistoryFitsBeforeSend(ctx, sessionID, append(msgHistory, agentMessage, contMsg), requestProvider, eventCh)
			if fitErr != nil {
				return a.err(fitErr)
			}
			msgHistory = fitted
			continue
		}
		if agentMessage.FinishReason() == message.FinishReasonMaxTokens {
			a.emitStatus(sessionID, eventCh,
				"\n\n⚠️ The response reached the output limit again and was stopped. Ask for the remaining work in smaller parts, or raise MaxTokens for the coder agent.\n\n",
				"Output limit reached repeatedly; turn stopped")
		}

		// End of turn: before finishing, check for queued steering feedback. If the
		// user provided input while the model was responding, inject it as a new
		// user turn and continue the loop instead of returning, so the run keeps
		// going without the user having to resend.
		if newHistory, injected := a.drainSteeringInto(ctx, sessionID, append(msgHistory, agentMessage), eventCh); injected {
			fitted, fitErr := a.ensureHistoryFitsBeforeSend(ctx, sessionID, newHistory, requestProvider, eventCh)
			if fitErr != nil {
				return a.err(fitErr)
			}
			msgHistory = fitted
			continue
		}

		// Single completion check (opt-in): when the run ends with unfinished
		// todo items, ask once to finish or state what is left.
		if !completionChecked && agentMessage.FinishReason() == message.FinishReasonEndTurn && a.completionCheckEnabled() {
			if open := unfinishedTodos(sessionID); len(open) > 0 {
				completionChecked = true
				msgHistory = a.appendSystemUpdates(ctx, sessionID, append(msgHistory, agentMessage), runUpdates, false, completionCheckNotice(open))
				continue
			}
		}

		// An end_turn with neither text nor tool calls after tool work is not an
		// answer. Ask once per run for the final answer instead of finishing
		// silently.
		if !emptyReplyNudged && ranTools && isEmptyReply(agentMessage) &&
			(agentMessage.FinishReason() == message.FinishReasonEndTurn || agentMessage.FinishReason() == message.FinishReasonUnknown) {
			emptyReplyNudged = true
			msgHistory = a.appendSystemUpdates(ctx, sessionID, append(msgHistory, agentMessage), runUpdates, false, emptyReplyNotice)
			continue
		}

		return AgentEvent{
			Type:      AgentEventTypeResponse,
			Message:   agentMessage,
			SessionID: sessionID,
			Done:      true,
		}
	}
}

// maxPauseResumes bounds how many times a single run resends the conversation
// after the server answers with stop_reason pause_turn.
const maxPauseResumes = 5

// emptyReplyNotice is the one harness notice sent when the model ends its turn
// without text or tool calls after having used tools.
const emptyReplyNotice = "Your last reply was empty. Give the final answer to the user now, or continue the work with a tool call if something is still open."

// isEmptyReply reports whether an assistant message has neither visible text
// nor tool calls.
func isEmptyReply(m message.Message) bool {
	return strings.TrimSpace(m.Content().Text) == "" && len(m.ToolCalls()) == 0
}

// refusalNotice is the user-visible text for a model refusal.
func refusalNotice(details string) string {
	msg := "The model declined this request."
	if d := strings.TrimSpace(details); d != "" {
		msg += " (" + d + ")"
	}
	return msg + " Rephrase it, or switch to another model and retry."
}

// maxOutputLimitContinuations bounds how many consecutive times a single run
// continues after a response is cut by the output token limit.
const maxOutputLimitContinuations = 3

// outputLimitContinuationPrompt is the user turn injected after a response was
// cut by the output token limit.
func outputLimitContinuationPrompt(limit int) string {
	return fmt.Sprintf("Your previous response reached the output limit of %d tokens and was cut off. "+
		"Any tool call you were writing at that point was discarded and NOT executed: nothing was written or saved. "+
		"Continue from where you were. For a large file or document, write a shorter first part, "+
		"then add the rest with further edits or appends, keeping each tool call well under the limit.", limit)
}

func (a *agent) ensureHistoryFitsBeforeSend(ctx context.Context, sessionID string, msgHistory []message.Message, requestProvider provider.Provider, eventCh chan<- AgentEvent) ([]message.Message, error) {
	// Append-only: leave the history untouched while it fits the provider budget
	// (also after a switch to a larger window). Over budget, compact first so the
	// model sees a summary; front-trimming (which drops the oldest messages and
	// breaks the cached prefix) is only the fallback when compaction fails.
	if estimateMessagesTokens(msgHistory) <= providerInputBudget(a.agentName, requestProvider.Model()) {
		return sanitizeToolCallHistory(msgHistory), nil
	}

	guard := compactionGuardFrom(ctx)
	estimate, budget := estimateMessagesTokens(msgHistory), providerInputBudget(a.agentName, requestProvider.Model())
	if !guard.allow(len(msgHistory), estimate, budget) {
		// Compaction already proved ineffective in this run (the fixed overhead
		// alone sits at the limit): trim instead of looping on summaries.
		trimmed := fitMessagesToProviderBudget(msgHistory, a.agentName, requestProvider.Model())
		if estimateMessagesTokens(trimmed) <= budget {
			return trimmed, nil
		}
		return nil, fmt.Errorf("session exceeds %s context budget and compaction is not making progress", requestProvider.Model().ID)
	}

	compactMsg := "\n\n⚡ Auto-compacting context before sending request...\n"
	a.addRunStatusMessage(sessionID, "Auto-compacting context before sending request")
	compactEv := AgentEvent{Type: AgentEventTypeSystemMessage, SessionID: sessionID, SystemMessage: compactMsg}
	a.publishEvent(compactEv)
	eventCh <- compactEv

	if err := a.compactContext(ctx, sessionID); err != nil {
		trimmed := fitMessagesToProviderBudget(msgHistory, a.agentName, requestProvider.Model())
		if estimateMessagesTokens(trimmed) <= providerInputBudget(a.agentName, requestProvider.Model()) {
			warnMsg := "⚠️ Context compaction failed; continuing with aggressively trimmed history.\n\n"
			a.addRunStatusMessage(sessionID, "Context compaction failed; continuing with trimmed history")
			warnEv := AgentEvent{Type: AgentEventTypeSystemMessage, SessionID: sessionID, SystemMessage: warnMsg}
			a.publishEvent(warnEv)
			eventCh <- warnEv
			return trimmed, nil
		}
		return nil, fmt.Errorf("session exceeds %s context budget and compaction failed: %w", requestProvider.Model().ID, err)
	}

	reloaded, err := a.loadSessionMessagesFromSummary(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	reloaded = fitMessagesToProviderBudget(reloaded, a.agentName, requestProvider.Model())
	if estimateMessagesTokens(reloaded) > providerInputBudget(a.agentName, requestProvider.Model()) {
		return nil, fmt.Errorf("session remains too large for %s after compaction", requestProvider.Model().ID)
	}

	guard.record(estimate, estimate, estimateMessagesTokens(reloaded), budget, len(reloaded))
	a.emitAutoSummarizeDone(sessionID, eventCh)
	doneMsg := "✓ Context compacted before sending request.\n\n"
	a.addRunStatusMessage(sessionID, "Context compacted before sending request")
	doneEv := AgentEvent{Type: AgentEventTypeSystemMessage, SessionID: sessionID, SystemMessage: doneMsg}
	a.publishEvent(doneEv)
	eventCh <- doneEv
	return reloaded, nil
}

func (a *agent) loadSessionMessagesFromSummary(ctx context.Context, sessionID string) ([]message.Message, error) {
	msgs, err := a.messages.List(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("failed to reload session messages: %w", err)
	}
	sess, err := a.sessions.Get(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("failed to reload session: %w", err)
	}
	return applySummaryBoundary(msgs, sess.SummaryMessageID), nil
}

func applySummaryBoundary(msgs []message.Message, summaryMessageID string) []message.Message {
	active, ok := activeMessages(msgs, summaryMessageID)
	if !ok {
		return sanitizeMessagesForPrompt(msgs)
	}
	if len(active) > 0 {
		active[0].Role = message.User
	}
	return sanitizeMessagesForPrompt(active)
}

// imageOptionsForModel builds the imageopt.Options for the given model from the
// [Image] config section, clamping the long side to the model's vision limit.
func imageOptionsForModel(model models.Model) imageopt.Options {
	cfg := config.Get()
	ic := config.ImageConfig{AutoResize: true, MaxWidth: 2000, MaxHeight: 2000, MaxBase64Bytes: 5242880, Quality: 85}
	if cfg != nil {
		ic = cfg.Image
	}
	longSide := model.ImageLongSideLimit()
	if ic.MaxWidth > 0 && ic.MaxWidth < longSide {
		longSide = ic.MaxWidth
	}
	if ic.MaxHeight > 0 && ic.MaxHeight < longSide {
		longSide = ic.MaxHeight
	}
	return imageopt.Options{
		AutoResize:     ic.AutoResize,
		MaxLongSidePx:  longSide,
		MaxWidth:       ic.MaxWidth,
		MaxHeight:      ic.MaxHeight,
		MaxBase64Bytes: ic.MaxBase64Bytes,
		Quality:        ic.Quality,
	}
}

// buildImageToolResult converts an image-type tool response (base64 image in
// Content) into a ToolResult whose image lives in Images (optimized to the
// model's vision tier) and whose Content is a short textual placeholder. This
// keeps raw base64 out of the prompt text and the TUI, and lets vision models
// actually see the image. Falls back to the raw text result if decoding fails.
func buildImageToolResult(model models.Model, toolCall message.ToolCall, resp tools.ToolResponse) message.ToolResult {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(resp.Content))
	if err != nil || len(raw) == 0 {
		return message.ToolResult{
			ToolCallID: toolCall.ID, Name: toolCall.Name,
			Content: resp.Content, Metadata: resp.Metadata, IsError: resp.IsError, Input: toolCall.Input,
		}
	}
	mime := imageopt.DetectMIME(raw)
	if mime == "" {
		mime = imageopt.MIMEPNG
	}
	data := raw
	meta := imageopt.Meta{MIMEType: mime, Bytes: len(raw)}
	if out, outMIME, m, nErr := imageopt.Normalize(raw, mime, imageOptionsForModel(model)); nErr == nil {
		data, mime, meta = out, outMIME, m
	}
	placeholder := fmt.Sprintf("[image %dx%d %s]", meta.Width, meta.Height, mimeShort(mime))
	return message.ToolResult{
		ToolCallID: toolCall.ID,
		Name:       toolCall.Name,
		Content:    placeholder,
		Metadata:   resp.Metadata,
		IsError:    resp.IsError,
		Images:     []message.BinaryContent{{MIMEType: mime, Data: data}},
		Input:      toolCall.Input,
	}
}

func mimeShort(mime string) string {
	if i := strings.LastIndex(mime, "/"); i >= 0 {
		return mime[i+1:]
	}
	return mime
}

// optimizeAttachment normalizes an image attachment (resize/recompress to the
// model's vision tier) before it becomes a BinaryContent part. Non-image or
// undecodable attachments pass through untouched.
func optimizeAttachment(model models.Model, att message.Attachment) message.BinaryContent {
	data, mime := att.Content, att.MimeType
	if imageopt.DetectMIME(data) != "" {
		if out, outMIME, meta, err := imageopt.Normalize(data, mime, imageOptionsForModel(model)); err == nil {
			data, mime = out, outMIME
			if meta.Resized {
				logging.Debug("Optimized image attachment", "file", att.FileName, "w", meta.Width, "h", meta.Height, "bytes", meta.Bytes)
			}
		}
	}
	return message.BinaryContent{Path: att.FilePath, MIMEType: mime, Data: data}
}

func sanitizeMessagesForPrompt(msgs []message.Message) []message.Message {
	sanitized := make([]message.Message, 0, len(msgs))
	for _, msg := range msgs {
		msgCopy := msg
		if msg.Role == message.Tool {
			parts := make([]message.ContentPart, 0, len(msg.Parts))
			for _, part := range msg.Parts {
				tr, ok := part.(message.ToolResult)
				if !ok {
					parts = append(parts, part)
					continue
				}
				parts = append(parts, tr.SanitizedForPrompt())
			}
			msgCopy.Parts = parts
		}
		sanitized = append(sanitized, msgCopy)
	}
	return sanitized
}

func effectiveContextWindow(agentName config.AgentName, model models.Model) int64 {
	cfg := config.Get()
	if cfg != nil {
		if agentCfg, ok := cfg.Agents[agentName]; ok && agentCfg.ContextWindowOverride > 0 {
			return agentCfg.ContextWindowOverride
		}
	}
	return model.ContextWindow
}

func providerInputBudget(agentName config.AgentName, model models.Model) int64 {
	contextWindow := effectiveContextWindow(agentName, model)
	if contextWindow <= 0 {
		return 0
	}
	reserved := int64(effectiveMaxTokens(agentName, model)) + summaryToolOverheadTokens
	budget := contextWindow - reserved
	if budget < summaryMinInputBudgetTokens {
		if contextWindow <= summaryMinInputBudgetTokens {
			return contextWindow
		}
		return summaryMinInputBudgetTokens
	}
	return budget
}

func fitMessagesToProviderBudget(msgs []message.Message, agentName config.AgentName, model models.Model) []message.Message {
	budget := providerInputBudget(agentName, model)
	if budget <= 0 {
		return sanitizeToolCallHistory(msgs)
	}
	trimmed := append([]message.Message(nil), msgs...)
	for len(trimmed) > 1 && estimateMessagesTokens(trimmed) > budget {
		trimmed = trimmed[1:]
	}
	return sanitizeToolCallHistory(trimmed)
}

// createUserMessage stores user-authored text: harness tags are defused.
func (a *agent) createUserMessage(ctx context.Context, sessionID, content string, attachmentParts []message.ContentPart) (message.Message, error) {
	return a.createUserMessageOpts(ctx, sessionID, content, attachmentParts, false)
}

// createUserMessageOpts is createUserMessage with an explicit harnessNotice
// flag. A harness-authored notice (scheduled fire) is stored verbatim: hooks
// must not rewrite it and its own envelope must survive neutralisation. Only
// processGeneration passes true, and only for the scheduled run's first message
// (the flag is never read from ctx here), so steering, continuations and nested
// runs can never take this path.
func (a *agent) createUserMessageOpts(ctx context.Context, sessionID, content string, attachmentParts []message.ContentPart, harnessNotice bool) (message.Message, error) {
	if harnessNotice && message.IsSystemUpdateText(content) {
		parts := []message.ContentPart{message.TextContent{Text: content}}
		parts = append(parts, attachmentParts...)
		return a.messages.Create(ctx, sessionID, message.CreateMessageParams{
			Role:  message.User,
			Parts: parts,
		})
	}
	// Hook 5: hook_user_prompt — may modify user content before creating message
	if a.luaMgr != nil && a.luaMgr.IsEnabled() {
		hookData := map[string]interface{}{
			"session_id":   sessionID,
			"user_content": content,
		}
		result, _ := a.luaMgr.ExecuteHook(ctx, luaengine.HookUserPrompt, hookData)
		if result != nil && result.Modified {
			if modified, ok := result.Data["modified_content"].(string); ok && modified != "" {
				content = modified
			}
		}
	}

	// Only the harness may create <system-update> notices: defuse any such tags
	// in user-typed text so UIs and the evaluator do not mistake it for one.
	content = message.NeutralizeHarnessTags(content)
	parts := []message.ContentPart{message.TextContent{Text: content}}
	parts = append(parts, attachmentParts...)
	return a.messages.Create(ctx, sessionID, message.CreateMessageParams{
		Role:  message.User,
		Parts: parts,
	})
}

func (a *agent) streamAndHandleEvents(ctx context.Context, sessionID string, msgHistory []message.Message, requestProvider provider.Provider, eventCh chan<- AgentEvent) (message.Message, *message.Message, error) {
	logging.Debug("streamAndHandleEvents started", "sessionID", sessionID, "historyLength", len(msgHistory), "model", requestProvider.Model().ID)
	ctx = context.WithValue(ctx, tools.SessionIDContextKey, sessionID)
	if cache, ok := tools.GetSessionCacheByID(sessionID); ok {
		ctx = context.WithValue(ctx, tools.SessionCacheContextKey, cache)
	}

	// Apply context-trimmed tool list if a pre-session profile was computed.
	// Only the advertised tool list is filtered; tool execution still looks up from a.currentTools()
	// so any tool can always be invoked (e.g. if the LLM calls one based on prior context).
	// The session's own MCP tools (ACP per-session servers) are merged in here.
	sessionTools := a.toolsForRun(ctx, sessionID)
	activeTools := sessionTools
	if filteredNames, ok := ctx.Value(trimmedToolsKey{}).([]string); ok && len(filteredNames) > 0 {
		activeTools = filterToolsByNames(sessionTools, filteredNames)
		logging.Debug("streamAndHandleEvents: using trimmed tool list", "active", len(activeTools), "total", len(sessionTools))
	}

	// Advertise the per-model tool profile (e.g. edit vs apply_patch). Only the
	// advertised list changes: dispatch below still resolves from the full
	// session tool list, so hidden tools stay callable by name.
	activeTools = AdvertisedToolsForModel(activeTools, requestProvider.Model())

	providerEventChan := requestProvider.StreamResponse(ctx, msgHistory, activeTools)

	assistantMsg, err := a.messages.Create(ctx, sessionID, message.CreateMessageParams{
		Role:  message.Assistant,
		Parts: []message.ContentPart{},
		Model: requestProvider.Model().ID,
	})
	if err != nil {
		return assistantMsg, nil, fmt.Errorf("failed to create assistant message: %w", err)
	}

	// Add the session and message ID into the context if needed by tools.
	ctx = context.WithValue(ctx, tools.MessageIDContextKey, assistantMsg.ID)

	// Process each event in the stream.
	for event := range providerEventChan {
		if processErr := a.processEvent(ctx, sessionID, &assistantMsg, event, requestProvider, eventCh); processErr != nil {
			a.finishMessage(ctx, &assistantMsg, message.FinishReasonCanceled)
			if event.Type == provider.EventError {
				// Tag provider failures so Auto failover can tell them apart from
				// storage errors raised while processing events.
				processErr = &streamProviderError{err: processErr}
			}
			return assistantMsg, nil, processErr
		}
		if ctx.Err() != nil {
			a.finishMessage(context.Background(), &assistantMsg, message.FinishReasonCanceled)
			return assistantMsg, nil, ctx.Err()
		}
	}

	toolResults := make([]message.ToolResult, len(assistantMsg.ToolCalls()))
	toolCalls := assistantMsg.ToolCalls()
	toolCtx := ctx
	if len(toolCalls) > 0 {
		var toolCtxErr error
		toolCtx, toolCtxErr = withToolWorkspaceContext(ctx)
		if toolCtxErr != nil {
			return assistantMsg, nil, provider.MarkToolError(toolCtxErr)
		}
	}

	// Capture the last confirmed token totals so we can emit live, provisional
	// context-window estimates as each tool result is produced. The next confirmed
	// usage (EventComplete on the following request) reconciles these estimates.
	tokenBasePrompt, tokenBaseCompletion, tokenContextWindow := a.tokenEstimateBase(ctx, sessionID, requestProvider.Model())
	if tokenContextWindow > 0 {
		toolCtx = tools.WithRemainingContextBudget(toolCtx, max(0, tokenContextWindow-tokenBasePrompt-tokenBaseCompletion))
	}
	var estimatedToolTokens int64
	for i, toolCall := range toolCalls {
		select {
		case <-toolCtx.Done():
			a.finishMessage(context.Background(), &assistantMsg, message.FinishReasonCanceled)
			// Make all future tool calls cancelled
			for j := i; j < len(toolCalls); j++ {
				toolResults[j] = message.ToolResult{
					ToolCallID: toolCalls[j].ID,
					Content:    "Tool execution canceled by user",
					IsError:    true,
				}
			}
			goto out
		default:
			// Continue processing
			// The call is bracketed by a started/completed pair on the tool
			// topic. Publishing is a non-blocking hand-off and costs one atomic
			// load when no extension subscribes.
			a.publishToolStarted(sessionID, toolCall)
			toolStart := time.Now()
			tool := findToolForCall(a.toolsForRun(ctx, sessionID), toolCall.Name)

			// Tool not found
			if tool == nil {
				toolResults[i] = message.ToolResult{
					ToolCallID: toolCall.ID,
					Name:       toolCall.Name,
					Content:    fmt.Sprintf("Tool not found: %s", toolCall.Name),
					IsError:    true,
					Input:      toolCall.Input,
				}
				a.publishToolCompleted(sessionID, toolCall, toolStart, fmt.Errorf("tool not found: %s", toolCall.Name))
				a.publishEvent(AgentEvent{Type: AgentEventTypeToolResult, SessionID: sessionID, ToolResult: &toolResults[i]})
				select {
				case eventCh <- AgentEvent{Type: AgentEventTypeToolResult, SessionID: sessionID, ToolResult: &toolResults[i]}:
				default:
				}
				continue
			}
			if ctx.Value(lastStepKey{}) != nil {
				toolResults[i] = message.ToolResult{
					ToolCallID: toolCall.ID,
					Name:       toolCall.Name,
					Content:    toolRefusedAtLastStep,
					IsError:    true,
					Input:      toolCall.Input,
				}
				a.publishToolCompleted(sessionID, toolCall, toolStart, errors.New("step limit reached"))
				a.publishEvent(AgentEvent{Type: AgentEventTypeToolResult, SessionID: sessionID, ToolResult: &toolResults[i]})
				select {
				case eventCh <- AgentEvent{Type: AgentEventTypeToolResult, SessionID: sessionID, ToolResult: &toolResults[i]}:
				default:
				}
				continue
			}
			waitVoiceBaseline(toolCtx)
			// A panicking tool becomes an error tool result, not a crash.
			toolResult, toolErr := runToolRecovered(toolCtx, tool, tools.ToolCall{
				ID:    toolCall.ID,
				Name:  toolCall.Name,
				Input: toolCall.Input,
			})
			if toolErr != nil || toolResult.IsError {
				completionErr := toolErr
				if completionErr == nil {
					completionErr = errToolReportedError
				}
				a.publishToolCompleted(sessionID, toolCall, toolStart, completionErr)
			} else {
				a.publishToolCompleted(sessionID, toolCall, toolStart, nil)
			}
			if toolErr != nil {
				if errors.Is(toolErr, permission.ErrorPermissionDenied) {
					toolResults[i] = message.ToolResult{
						ToolCallID: toolCall.ID,
						Name:       toolCall.Name,
						Content:    "Permission denied",
						IsError:    true,
						Input:      toolCall.Input,
					}
					a.publishEvent(AgentEvent{Type: AgentEventTypeToolResult, SessionID: sessionID, ToolResult: &toolResults[i]})
					select {
					case eventCh <- AgentEvent{Type: AgentEventTypeToolResult, SessionID: sessionID, ToolResult: &toolResults[i]}:
					default:
					}
					for j := i + 1; j < len(toolCalls); j++ {
						toolResults[j] = message.ToolResult{
							ToolCallID: toolCalls[j].ID,
							Name:       toolCalls[j].Name,
							Content:    "Tool execution canceled by user",
							IsError:    true,
							Input:      toolCalls[j].Input,
						}
						a.publishEvent(AgentEvent{Type: AgentEventTypeToolResult, SessionID: sessionID, ToolResult: &toolResults[j]})
						select {
						case eventCh <- AgentEvent{Type: AgentEventTypeToolResult, SessionID: sessionID, ToolResult: &toolResults[j]}:
						default:
						}
					}
					a.finishMessage(ctx, &assistantMsg, message.FinishReasonPermissionDenied)
					break
				}
				toolResults[i] = message.ToolResult{
					ToolCallID: toolCall.ID,
					Name:       toolCall.Name,
					Content:    toolErr.Error(),
					IsError:    true,
					Input:      toolCall.Input,
				}
				a.publishEvent(AgentEvent{Type: AgentEventTypeToolResult, SessionID: sessionID, ToolResult: &toolResults[i]})
				select {
				case eventCh <- AgentEvent{Type: AgentEventTypeToolResult, SessionID: sessionID, ToolResult: &toolResults[i]}:
				default:
				}
				continue
			}
			if toolResult.Type == tools.ToolResponseTypeImage {
				// Image tool responses (e.g. screenshots) are routed as real image
				// blocks to the model; the base64 never enters the prompt text or
				// the session cache.
				toolResults[i] = buildImageToolResult(a.provider.Model(), toolCall, toolResult)
			} else {
				// Auto-cache large responses to reduce context token usage
				if toolErr == nil {
					if cache := tools.GetSessionCache(ctx); cache != nil {
						toolResult = tools.InterceptToolResponse(cache, toolCall.ID, toolCall.Name, toolResult)
					}
				}
				toolResults[i] = message.ToolResult{
					ToolCallID: toolCall.ID,
					Name:       toolCall.Name,
					Content:    toolResult.Content,
					Metadata:   toolResult.Metadata,
					IsError:    toolResult.IsError,
					Input:      toolCall.Input,
				}
			}
			a.publishEvent(AgentEvent{Type: AgentEventTypeToolResult, SessionID: sessionID, ToolResult: &toolResults[i]})
			select {
			case eventCh <- AgentEvent{Type: AgentEventTypeToolResult, SessionID: sessionID, ToolResult: &toolResults[i]}:
			default:
			}

			// Emit a live (estimated) context-window update so the TUI/WebUI counter
			// grows as this tool result enters the conversation, before the next LLM
			// request confirms the real usage.
			estimatedToolTokens += estimateToolResultTokens(toolResults[i])
			a.publishTokenUsage(sessionID, eventCh, TokenUsageInfo{
				PromptTokens:     tokenBasePrompt + estimatedToolTokens,
				CompletionTokens: tokenBaseCompletion,
				ContextWindow:    tokenContextWindow,
				Estimated:        true,
			})

			// Emit todos_updated event so TUI and WebUI can display the current plan.
			if toolCall.Name == tools.TodoWriteToolName && !toolResult.IsError {
				if currentTodos := tools.GetSessionTodos(sessionID); currentTodos != nil {
					// The model wrote this list itself: it is not news to it.
					sysUpdates.noteTodoWrite(sessionID, currentTodos)
					todosEvent := AgentEvent{
						Type:      AgentEventTypeTodosUpdated,
						SessionID: sessionID,
						Todos:     currentTodos,
					}
					a.publishEvent(todosEvent)
					select {
					case eventCh <- todosEvent:
					default:
					}
				}
			}
		}
	}
out:
	logging.Debug("Tool calls processed", "sessionID", sessionID, "toolCallCount", len(toolCalls), "toolResultCount", len(toolResults))
	if len(toolResults) == 0 {
		return assistantMsg, nil, nil
	}
	parts := make([]message.ContentPart, 0)
	for _, tr := range toolResults {
		parts = append(parts, tr)
	}
	msg, err := a.messages.Create(context.Background(), assistantMsg.SessionID, message.CreateMessageParams{
		Role:  message.Tool,
		Parts: parts,
	})
	if err != nil {
		return assistantMsg, nil, provider.MarkToolError(fmt.Errorf("failed to create cancelled tool message: %w", err))
	}

	return assistantMsg, &msg, err
}

func withToolWorkspaceContext(ctx context.Context) (context.Context, error) {
	resolver, ok := ctx.Value(tools.RuntimeResolverContextKey).(runtime.RuntimeResolver)
	if !ok || resolver == nil {
		resolver = runtime.NewResolver()
		ctx = context.WithValue(ctx, tools.RuntimeResolverContextKey, resolver)
	}

	cfg := config.ContainerConfig{}
	if loaded := config.Get(); loaded != nil {
		cfg = loaded.Container
	}

	_, workspaceFS, err := resolver.Resolve(cfg)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace filesystem: %w", err)
	}
	return context.WithValue(ctx, tools.WorkspaceFSContextKey, workspaceFS), nil
}

func (a *agent) finishMessage(ctx context.Context, msg *message.Message, finishReson message.FinishReason) {
	msg.AddFinish(finishReson)
	_ = a.messages.Update(ctx, *msg)
}

func (a *agent) processEvent(
	ctx context.Context,
	sessionID string,
	assistantMsg *message.Message,
	event provider.ProviderEvent,
	requestProvider provider.Provider,
	eventCh chan<- AgentEvent,
) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		// Continue processing.
	}

	switch event.Type {
	case provider.EventThinkingDelta:
		logging.Debug("Event: ThinkingDelta", "sessionID", sessionID, "contentLength", len(event.Thinking))
		assistantMsg.AppendReasoningContent(event.Thinking)
		a.publishEvent(AgentEvent{Type: AgentEventTypeThinkingDelta, SessionID: sessionID, Delta: event.Thinking, MessageID: assistantMsg.ID})
		select {
		case eventCh <- AgentEvent{Type: AgentEventTypeThinkingDelta, SessionID: sessionID, Delta: event.Thinking, MessageID: assistantMsg.ID}:
		default:
		}
		return a.messages.Update(ctx, *assistantMsg)
	case provider.EventContentDelta:
		logging.Debug("Event: ContentDelta", "sessionID", sessionID, "contentLength", len(event.Content))
		assistantMsg.AppendContent(event.Content)
		a.publishEvent(AgentEvent{Type: AgentEventTypeContentDelta, SessionID: sessionID, Delta: event.Content, MessageID: assistantMsg.ID})
		select {
		case eventCh <- AgentEvent{Type: AgentEventTypeContentDelta, SessionID: sessionID, Delta: event.Content, MessageID: assistantMsg.ID}:
		default:
		}
		return a.messages.Update(ctx, *assistantMsg)
	case provider.EventToolUseStart:
		logging.Debug("Event: ToolUseStart", "sessionID", sessionID, "toolName", event.ToolCall.Name, "toolID", event.ToolCall.ID)
		assistantMsg.AddToolCall(*event.ToolCall)
		a.publishEvent(AgentEvent{Type: AgentEventTypeToolCall, SessionID: sessionID, ToolCall: event.ToolCall, MessageID: assistantMsg.ID})
		select {
		case eventCh <- AgentEvent{Type: AgentEventTypeToolCall, SessionID: sessionID, ToolCall: event.ToolCall, MessageID: assistantMsg.ID}:
		default:
		}
		return a.messages.Update(ctx, *assistantMsg)
	case provider.EventToolUseDelta:
		// Accumulate tool call input in the assistant message so persistence stays consistent.
		assistantMsg.AppendToolCallInput(event.ToolCall.ID, event.ToolCall.Input)
		// Emit an AgentEventTypeToolCall event at most once every 100ms per
		// tool call. This gives the ACP prompt handler periodic enriched
		// updates (rawInput, title, locations) without saturating the
		// 256-slot event channel.
		const throttleInterval = 100 * time.Millisecond
		now := time.Now()
		throttleKey := event.ToolCall.ID
		lastEmit, loaded := a.toolCallThrottle.Load(throttleKey)
		if !loaded || now.Sub(lastEmit.(time.Time)) >= throttleInterval {
			a.toolCallThrottle.Store(throttleKey, now)
			// Retrieve the updated tool call from the assistant message so the
			// event carries the fully accumulated input so far.
			for _, tc := range assistantMsg.ToolCalls() {
				if tc.ID == event.ToolCall.ID {
					tcCopy := tc
					a.publishEvent(AgentEvent{Type: AgentEventTypeToolCall, SessionID: sessionID, ToolCall: &tcCopy, MessageID: assistantMsg.ID})
					select {
					case eventCh <- AgentEvent{Type: AgentEventTypeToolCall, SessionID: sessionID, ToolCall: &tcCopy, MessageID: assistantMsg.ID}:
					default:
					}
					break
				}
			}
		}
	case provider.EventToolUseStop:
		logging.Debug("Event: ToolUseStop", "sessionID", sessionID, "toolID", event.ToolCall.ID)
		assistantMsg.FinishToolCall(event.ToolCall.ID)
		// Clean up the throttle entry for this tool call to avoid leaking memory
		// across the session lifetime.
		a.toolCallThrottle.Delete(event.ToolCall.ID)
		// Send updated tool_call event with complete input to frontend
		for _, tc := range assistantMsg.ToolCalls() {
			if tc.ID == event.ToolCall.ID {
				a.publishEvent(AgentEvent{Type: AgentEventTypeToolCall, SessionID: sessionID, ToolCall: &tc, MessageID: assistantMsg.ID})
				select {
				case eventCh <- AgentEvent{Type: AgentEventTypeToolCall, SessionID: sessionID, ToolCall: &tc, MessageID: assistantMsg.ID}:
				default:
				}
				break
			}
		}
		return a.messages.Update(ctx, *assistantMsg)
	case provider.EventError:
		if errors.Is(event.Error, context.Canceled) {
			logging.InfoPersist(fmt.Sprintf("Event processing canceled for session: %s", sessionID))
			return context.Canceled
		}
		logging.ErrorPersist(event.Error.Error())
		return event.Error
	case provider.EventComplete:
		logging.Debug("Event: Complete", "sessionID", sessionID, "finishReason", event.Response.FinishReason, "toolCallCount", len(event.Response.ToolCalls), "inputTokens", event.Response.Usage.InputTokens, "outputTokens", event.Response.Usage.OutputTokens)
		streamedToolCalls := assistantMsg.ToolCalls()
		resolvedToolCalls := resolveToolCallsOnComplete(
			streamedToolCalls,
			event.Response.ToolCalls,
			event.Response.FinishReason,
		)
		assistantMsg.SetToolCalls(resolvedToolCalls)
		if event.Response.StopDetails != "" {
			assistantMsg.AddFinishWithDetails(event.Response.FinishReason, event.Response.StopDetails)
		} else {
			assistantMsg.AddFinish(event.Response.FinishReason)
		}
		if err := a.messages.Update(ctx, *assistantMsg); err != nil {
			return fmt.Errorf("failed to update message: %w", err)
		}
		// Providers that do not stream tool use (they report every tool call in
		// the final response) never went through EventToolUseStart/Stop, so no
		// AgentEventTypeToolCall was ever published for those calls. Surfaces
		// that render from the event stream (WebUI SSE, AG-UI) would then see a
		// tool result whose input they never received — which is what kept the
		// WebUI "modified files" panel empty for those providers. Publish the
		// missing calls here, once, before their results arrive.
		streamed := make(map[string]struct{}, len(streamedToolCalls))
		for _, tc := range streamedToolCalls {
			streamed[tc.ID] = struct{}{}
		}
		for i := range resolvedToolCalls {
			if _, ok := streamed[resolvedToolCalls[i].ID]; ok {
				continue
			}
			tcCopy := resolvedToolCalls[i]
			tcCopy.Finished = true
			a.publishEvent(AgentEvent{Type: AgentEventTypeToolCall, SessionID: sessionID, ToolCall: &tcCopy})
			select {
			case eventCh <- AgentEvent{Type: AgentEventTypeToolCall, SessionID: sessionID, ToolCall: &tcCopy}:
			default:
			}
		}
		// Hook 6: hook_agent_response_finish — informational, result ignored
		if a.luaMgr != nil && a.luaMgr.IsEnabled() {
			hookData := map[string]interface{}{
				"session_id":    sessionID,
				"finish_reason": string(event.Response.FinishReason),
				"input_tokens":  event.Response.Usage.InputTokens,
				"output_tokens": event.Response.Usage.OutputTokens,
			}
			a.luaMgr.ExecuteHook(ctx, luaengine.HookAgentResponseFinish, hookData) //nolint:errcheck
		}
		if err := a.TrackUsage(ctx, sessionID, requestProvider.Model(), event.Response.Usage); err != nil {
			return err
		}
		// Emit a confirmed token-usage update so live consumers (WebUI SSE) can
		// reconcile any provisional estimates shown during tool execution.
		if sess, err := a.sessions.Get(ctx, sessionID); err == nil {
			a.publishTokenUsage(sessionID, eventCh, TokenUsageInfo{
				PromptTokens:        sess.PromptTokens,
				CompletionTokens:    sess.CompletionTokens,
				ContextWindow:       effectiveContextWindow(a.agentName, requestProvider.Model()),
				Estimated:           false,
				CacheReadTokens:     sess.CacheReadTokens,
				CacheCreationTokens: sess.CacheCreationTokens,
				ReasoningTokens:     sess.ReasoningTokens,
				Cost:                sess.Cost,
			})
		}
		return nil
	}

	return nil
}

func resolveToolCallsOnComplete(existingToolCalls, responseToolCalls []message.ToolCall, finishReason message.FinishReason) []message.ToolCall {
	if len(responseToolCalls) > 0 {
		return responseToolCalls
	}

	if finishReason == message.FinishReasonToolUse && len(existingToolCalls) > 0 {
		return existingToolCalls
	}

	return responseToolCalls
}

// tokenEstimateBase returns the last confirmed prompt/completion token totals for
// the session plus the effective context window for the model serving the
// request. That model must be the request provider's, not a.provider's: with a
// per-session model override they differ, and mixing both made the WebUI bar
// alternate between the two windows. These are used as the base for live,
// provisional context-window estimates emitted while tools execute. Failures
// are non-fatal: zeroed values simply mean the estimate starts from scratch and
// is reconciled on the next confirmed usage.
func (a *agent) tokenEstimateBase(ctx context.Context, sessionID string, model models.Model) (promptTokens, completionTokens, contextWindow int64) {
	contextWindow = effectiveContextWindow(a.agentName, model)
	sess, err := a.sessions.Get(ctx, sessionID)
	if err != nil {
		return 0, 0, contextWindow
	}
	return sess.PromptTokens, sess.CompletionTokens, contextWindow
}

// estimateToolResultTokens returns a rough token estimate for a tool result that
// will be appended to the conversation, using the heuristic of ~4 bytes per token.
func estimateToolResultTokens(tr message.ToolResult) int64 {
	chars := int64(len(tr.Content) + len(tr.Metadata))
	return (chars + 3) / 4
}

// publishTokenUsage emits a live AgentEventTypeTokenUsage event on both the pubsub
// broker and the per-run event channel (non-blocking) so the TUI/WebUI can update
// the context-window counter in real time during the agent loop.
func (a *agent) publishTokenUsage(sessionID string, eventCh chan<- AgentEvent, info TokenUsageInfo) {
	infoCopy := info
	ev := AgentEvent{Type: AgentEventTypeTokenUsage, SessionID: sessionID, TokenUsage: &infoCopy}
	a.publishEvent(ev)
	if eventCh != nil {
		select {
		case eventCh <- ev:
		default:
		}
	}
}

// sessionTokensFromUsage maps the last request's usage to the session counters.
// PromptTokens is the whole input of that request (fresh + cache writes + cache
// reads: the context the model saw, fixed overhead included) and
// CompletionTokens is only the tokens it generated, so their sum is the context
// after that reply. Providers report cached input separately (Input excludes
// it); cache reads used to be added to CompletionTokens, which made it look like
// a constant overhead estimate.
func sessionTokensFromUsage(usage provider.TokenUsage) (prompt, completion int64) {
	return usage.InputTokens + usage.CacheCreationTokens + usage.CacheReadTokens, usage.OutputTokens
}

func (a *agent) TrackUsage(ctx context.Context, sessionID string, model models.Model, usage provider.TokenUsage) error {
	sess, err := a.sessions.Get(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("failed to get session: %w", err)
	}

	cost := model.CostPer1MInCached/1e6*float64(usage.CacheCreationTokens) +
		model.CostPer1MOutCached/1e6*float64(usage.CacheReadTokens) +
		model.CostPer1MIn/1e6*float64(usage.InputTokens) +
		model.CostPer1MOut/1e6*float64(usage.OutputTokens)

	logging.Debug("TrackUsage", "sessionID", sessionID, "model", model.ID, "cost", cost, "inputTokens", usage.InputTokens, "outputTokens", usage.OutputTokens)

	sess.Cost += cost
	sess.PromptTokens, sess.CompletionTokens = sessionTokensFromUsage(usage)
	sess.CacheReadTokens = usage.CacheReadTokens
	sess.CacheCreationTokens = usage.CacheCreationTokens
	sess.ReasoningTokens = usage.ReasoningTokens

	_, err = a.sessions.Save(ctx, sess)
	if err != nil {
		return fmt.Errorf("failed to save session: %w", err)
	}
	return nil
}

func (a *agent) Update(agentName config.AgentName, modelID models.ModelID) (models.Model, error) {
	logging.Debug("Agent model update", "agentName", string(agentName), "newModel", string(modelID))
	if a.IsBusy() {
		return models.Model{}, fmt.Errorf("cannot change model while processing requests")
	}

	if err := config.UpdateAgentModel(agentName, modelID); err != nil {
		return models.Model{}, fmt.Errorf("failed to update config: %w", err)
	}

	provider, err := createAgentProvider(context.Background(), agentName, a.currentTools(), a.skillManager, nil)
	if err != nil {
		return models.Model{}, fmt.Errorf("failed to create provider for model %s: %w", modelID, err)
	}

	a.provider = provider
	if a.skillManager != nil && (agentName == config.AgentCoder || agentName == config.AgentTask) {
		a.contextManager = skills.NewContextManager(a.skillManager, effectiveMaxTokens(agentName, provider.Model()))
	}

	return a.provider.Model(), nil
}

// ensureProviders rebuilds the agent's providers when the configuration now
// names a model they were not built for (CORE-26).
//
// Providers are built once, when the agent is created. A model that did not
// exist then left the agent without one for the life of the process, even
// after the configuration that makes it valid arrived. The case that matters:
// a managed endpoint starts on its cached configuration with the provider
// accounts withheld until Control confirms them, so the gateway's passthrough
// model is unknown at creation; the confirmed configuration reloads a moment
// later, and every turn still answered "no model configured" while the model
// setting itself was locked. Checking at the start of a turn covers that and
// any other configuration reload, the way Update does for a model picked in a
// surface.
func (a *agent) ensureProviders() {
	cfg := config.Get()
	if cfg == nil {
		return
	}
	agentCfg, ok := cfg.Agents[a.agentName]
	if !ok || agentCfg.Model == "" {
		return
	}
	want, _ := models.ResolveModelID(agentCfg.Model)
	if a.provider != nil && a.provider.Model().ID == want {
		return
	}
	a.providerRebuildMu.Lock()
	defer a.providerRebuildMu.Unlock()
	if a.provider != nil && a.provider.Model().ID == want {
		return
	}
	p, err := createAgentProvider(context.Background(), a.agentName, a.currentTools(), a.skillManager, nil)
	if err != nil {
		logging.Debug("Agent provider still not available", "agent", a.agentName, "model", agentCfg.Model, "error", err)
		return
	}
	logging.Info("Agent provider rebuilt for the configured model", "agent", a.agentName, "model", p.Model().ID)
	a.provider = p
	if a.skillManager != nil && (a.agentName == config.AgentCoder || a.agentName == config.AgentTask) {
		a.contextManager = skills.NewContextManager(a.skillManager, effectiveMaxTokens(a.agentName, p.Model()))
	}
	if a.agentName != config.AgentCoder {
		return
	}
	// The coder also owns the title and summary providers, which were built
	// at the same moment and failed for the same reason.
	if a.titleProvider == nil {
		if tp, err := createAgentProvider(context.Background(), config.AgentTitle, nil, nil, nil); err == nil {
			a.titleProvider = tp
		}
	}
	if a.summarizeProvider == nil {
		if sp, err := createAgentProvider(context.Background(), config.AgentSummarizer, nil, nil, nil); err == nil {
			a.summarizeProvider = sp
		}
	}
}

func (a *agent) Summarize(ctx context.Context, sessionID string) error {
	// Fire-and-forget: kick off the streaming summary and drain the returned
	// channel in the background so callers relying only on pubsub keep working.
	ch, err := a.SummarizeStream(ctx, sessionID)
	if err != nil {
		return err
	}
	go func() {
		for range ch {
		}
	}()
	return nil
}

// SummarizeStream runs the manual summary asynchronously and returns a channel of
// progress events. Every event is also broadcast on the pubsub broker (so the TUI's
// global subscription keeps rendering progress); the channel is closed once the
// summary is persisted or has failed, letting synchronous callers (ACP, Web UI)
// wait for real completion instead of returning immediately.
func (a *agent) SummarizeStream(ctx context.Context, sessionID string) (<-chan AgentEvent, error) {
	logging.Debug("Summarize started", "sessionID", sessionID)
	if err := checkGate(ctx); err != nil {
		return nil, err
	}
	// A cancelled run still unwinding must finish before the summary starts.
	a.waitCancelledRun(ctx, sessionID)
	// Check if session is busy
	if a.IsSessionBusy(sessionID) {
		return nil, ErrSessionBusy
	}

	// Create a new context with cancellation
	summarizeCtx, cancel := context.WithCancel(ctx)

	// Register the cancel func in activeRequests to allow cancellation
	run, err := a.acquireRun(ctx, sessionID+"-summarize", cancel)
	if err != nil {
		cancel()
		return nil, err
	}

	events := make(chan AgentEvent, 16)
	go func() {
		defer run.markDone()
		defer close(events)
		defer a.unregisterRun(sessionID+"-summarize", run)
		defer cancel()

		// emit broadcasts on pubsub and forwards on the dedicated channel. The
		// forward never blocks the summary: if nobody drains and the buffer fills,
		// it is dropped once the context is done.
		emit := func(event AgentEvent) {
			a.Publish(pubsub.CreatedEvent, event)
			select {
			case events <- event:
			case <-summarizeCtx.Done():
			}
		}

		emit(AgentEvent{Type: AgentEventTypeSummarize, Progress: "Starting summarization..."})
		emit(AgentEvent{Type: AgentEventTypeSummarize, Progress: "Analyzing conversation..."})
		emit(AgentEvent{Type: AgentEventTypeSummarize, Progress: "Generating summary..."})

		result, err := a.generateAndPersistSummary(summarizeCtx, sessionID, summaryModeManual)
		if err != nil {
			emit(AgentEvent{Type: AgentEventTypeError, Error: err, Done: true})
			return
		}

		emit(AgentEvent{Type: AgentEventTypeSummarize, Progress: "Persisting summary..."})

		persistedMsg := "Summary persisted. Continue explicitly from the summary if more work is needed."
		if result.usedFallback {
			persistedMsg = "Summary persisted using coder fallback. Continue explicitly from the summary if more work is needed."
		}
		emit(AgentEvent{Type: AgentEventTypeSummarize, SessionID: result.message.SessionID, Progress: persistedMsg})

		completeMsg := "Summary complete"
		if result.usedFallback {
			completeMsg = "Summary complete using coder fallback"
		}
		emit(AgentEvent{Type: AgentEventTypeSummarize, SessionID: result.message.SessionID, Progress: completeMsg, Done: true})
	}()

	return events, nil
}

// compactionTrigger returns the token count at which auto-compaction fires, or
// ok=false when auto-compaction is off for this agent.
func (a *agent) compactionTrigger() (compactAt, contextWindow, reserved int64, threshold float64, ok bool) {
	if a.provider == nil {
		return 0, 0, 0, 0, false
	}
	cfg := config.Get()
	agentCfg, found := cfg.Agents[a.agentName]
	if !found && a.agentName != config.AgentCoder {
		return 0, 0, 0, 0, false
	}
	// The coder always auto-compacts; other agents use their own AutoCompact
	// when it is explicitly set in the config, otherwise the global value.
	if !config.ResolveAutoCompact(a.agentName, cfg.AutoCompact, agentCfg) {
		return 0, 0, 0, 0, false
	}
	threshold = agentCfg.AutoCompactThreshold
	if threshold <= 0 {
		threshold = 0.85
	}
	// Use config override if set, otherwise fall back to model's reported context window.
	contextWindow = agentCfg.ContextWindowOverride
	if contextWindow <= 0 {
		contextWindow = a.provider.Model().ContextWindow
	}
	if contextWindow <= 0 {
		return 0, 0, 0, 0, false
	}
	reserved = summaryOutputReservationTokens + summaryToolOverheadTokens
	availableContext := contextWindow - reserved
	if availableContext <= 0 {
		availableContext = contextWindow
	}
	return int64(float64(availableContext) * threshold), contextWindow, reserved, threshold, true
}

// shouldCompact returns true if the active session is close to exhausting the
// model context after reserving output and tool overhead budget. The used
// tokens are the last request's real input plus its output (see
// sessionTokensFromUsage), not a cumulative total.
func (a *agent) shouldCompact(sess session.Session) bool {
	compactAt, contextWindow, reserved, threshold, ok := a.compactionTrigger()
	if !ok {
		return false
	}
	usedTokens := sess.PromptTokens + sess.CompletionTokens
	should := usedTokens >= compactAt
	if should {
		logging.InfoPersist(fmt.Sprintf(
			"Auto-compact triggered: used=%d tokens (window=%d, reserved=%d), threshold=%.0f%% (%d tokens)",
			usedTokens, contextWindow, reserved, threshold*100, compactAt,
		))
	}
	return should
}

func (a *agent) generateAndPersistSummary(ctx context.Context, sessionID string, mode summaryMode) (*summaryResult, error) {
	msgs, err := a.messages.List(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("failed to list messages for summary: %w", err)
	}
	if len(msgs) == 0 {
		return nil, fmt.Errorf("no messages to summarize")
	}

	// The messages the model currently sees: the region this boundary replaces.
	var active []message.Message
	skip := 0
	if cur, serr := a.sessions.Get(ctx, sessionID); serr == nil {
		var has bool
		if active, has = activeMessages(msgs, cur.SummaryMessageID); has {
			skip = 1
		}
	}
	if len(active) == 0 {
		active = msgs
	}
	historyTool := a.hasSessionHistoryTool()
	strategy := config.ContextStrategyCompact
	if mode == summaryModeCompaction {
		strategy = a.contextStrategy()
	}

	var (
		summary      string
		summaryText  string
		usedProvider provider.Provider
		usedFallback bool
		usage        provider.TokenUsage
		model        models.Model
		completion   int64
	)

	if strategy == config.ContextStrategyRecall && a.provider != nil {
		window := a.contextWindowTokens()
		if cp, ok := buildRecallCheckpoint(active, skip, window, historyTool); ok {
			summaryText, summary = cp.text, cp.text
			model = a.provider.Model()
			completion = cp.tokens
		} else {
			logging.Info("recall context strategy: no safe verbatim tail, falling back to compact", "sessionID", sessionID)
		}
	}

	if summaryText == "" {
		sendCtx := context.WithValue(ctx, tools.SessionIDContextKey, sessionID)
		lean := mode == summaryModeCompaction && strategy == config.ContextStrategyHybrid
		var response *provider.ProviderResponse
		response, usedProvider, usedFallback, err = a.sendSummaryRequest(sendCtx, sessionID, msgs, mode, lean)
		if err != nil {
			return nil, err
		}
		summary = strings.TrimSpace(response.Content)
		if summary == "" {
			if mode == summaryModeCompaction {
				return nil, fmt.Errorf("empty compaction summary returned")
			}
			return nil, fmt.Errorf("empty summary returned")
		}
		usage, model, completion = response.Usage, usedProvider.Model(), response.Usage.OutputTokens

		// Exact identifiers and the user's own words survive any summary.
		extras := strings.TrimSpace(withRecoveryFooter(checkpointSections(active), historyTool))
		if mode == summaryModeCompaction {
			summaryText = a.buildCompactionContinuationSummary(msgs, summary, extras)
		} else if extras != "" {
			summaryText = summary + "\n\n" + extras
		} else {
			summaryText = summary
		}
	}

	// Persist phase: summary message, session boundary and post-compaction
	// update land together or not at all. Check for cancellation first, then
	// detach so a cancel cannot leave a summary without its boundary.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx = context.WithoutCancel(ctx)
	summaryMsg, err := a.messages.Create(ctx, sessionID, message.CreateMessageParams{
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.TextContent{Text: summaryText},
			message.Finish{
				Reason: message.FinishReasonEndTurn,
				Time:   time.Now().Unix(),
			},
		},
		Model: model.ID,
	})
	if err != nil {
		if mode == summaryModeCompaction {
			return nil, fmt.Errorf("failed to create compaction summary message: %w", err)
		}
		return nil, fmt.Errorf("failed to create summary message: %w", err)
	}

	sess, err := a.sessions.Get(ctx, sessionID)
	if err != nil {
		if mode == summaryModeCompaction {
			return nil, fmt.Errorf("failed to get session for compaction: %w", err)
		}
		return nil, fmt.Errorf("failed to get session: %w", err)
	}
	sess.SummaryMessageID = summaryMsg.ID
	// The context right after the boundary is the new summary/checkpoint; the
	// next request replaces this estimate with the provider's real input count.
	sess.PromptTokens = completion
	sess.CompletionTokens = 0
	cost := model.CostPer1MInCached/1e6*float64(usage.CacheCreationTokens) +
		model.CostPer1MOutCached/1e6*float64(usage.CacheReadTokens) +
		model.CostPer1MIn/1e6*float64(usage.InputTokens) +
		model.CostPer1MOut/1e6*float64(usage.OutputTokens)
	sess.Cost += cost
	if _, err = a.sessions.Save(ctx, sess); err != nil {
		if mode == summaryModeCompaction {
			return nil, fmt.Errorf("failed to save session after compaction: %w", err)
		}
		return nil, fmt.Errorf("failed to save session: %w", err)
	}
	// The summary replaces the history the frozen memory block was cached with;
	// rebuild it on the next turn, as Grok Build re-injects memory after compaction.
	invalidateSessionMemoryBlock(sessionID)
	// The frozen system prompt (and the persona/policies captured with it) is
	// rebuilt from the current state too: the notices that carried later
	// switches are now behind the summary boundary.
	invalidateSessionSystemPrompt(sessionID)
	if mode == summaryModeCompaction {
		// Goal, todo list and running subagents right after the boundary,
		// created in the same operation (the history stays append-only).
		a.persistPostCompactionUpdate(ctx, sessionID)
	}

	return &summaryResult{message: summaryMsg, text: summary, model: model, usage: usage, usedFallback: usedFallback}, nil
}

// contextWindowTokens is the context window the agent works with.
func (a *agent) contextWindowTokens() int64 {
	agentCfg, _ := agentConfig(a.agentName)
	if agentCfg.ContextWindowOverride > 0 {
		return agentCfg.ContextWindowOverride
	}
	if a.provider == nil {
		return 0
	}
	return a.provider.Model().ContextWindow
}

func (a *agent) sendSummaryRequest(ctx context.Context, sessionID string, msgs []message.Message, mode summaryMode, lean bool) (*provider.ProviderResponse, provider.Provider, bool, error) {
	providerToUse := a.summarizeProvider
	if providerToUse == nil {
		providerToUse = a.summarizeFallbackProvider
	}
	if providerToUse == nil {
		return nil, nil, false, fmt.Errorf("no summarizer provider available")
	}

	buildMessages := func(p provider.Provider) []message.Message {
		if mode == summaryModeManual {
			return buildManualSummaryMessages(msgs, p)
		}
		return buildCompactionSummaryMessages(sessionID, msgs, p, lean)
	}

	messages := buildMessages(providerToUse)
	response, err := providerToUse.SendMessages(ctx, messages, []tools.BaseTool{})
	if err == nil {
		return response, providerToUse, false, nil
	}

	if a.summarizeProvider != nil && a.summarizeFallbackProvider != nil && providerToUse == a.summarizeProvider {
		fallback := a.summarizeFallbackProvider
		logging.WarnPersist("Configured summary model failed, retrying with coder (fallback) model",
			"error", err, "fallbackModel", fallback.Model().ID)
		a.addRunStatusMessage(sessionID, fmt.Sprintf("Compaction summary model failed; retrying with fallback model %s", fallback.Model().ID))
		response, fallbackErr := fallback.SendMessages(ctx, buildMessages(fallback), []tools.BaseTool{})
		if fallbackErr == nil {
			return response, fallback, true, nil
		}
		return nil, nil, false, fmt.Errorf("configured summary model failed: %w; coder fallback also failed: %w", err, fallbackErr)
	}

	return nil, nil, false, fmt.Errorf("failed to summarize: %w", err)
}

func buildConversationText(msgs []message.Message) string {
	var convText strings.Builder
	for _, msg := range msgs {
		role := "User"
		if msg.Role == message.Assistant {
			role = "Assistant"
		}
		text := msg.Content().Text
		if text != "" {
			convText.WriteString(fmt.Sprintf("\n\n%s: %s", role, text))
		}
	}
	return convText.String()
}

func buildManualSummaryMessages(msgs []message.Message, p provider.Provider) []message.Message {
	promptText := prompt.SummarizerPrompt(p.Model().Provider)
	promptMsg := message.Message{
		Role:  message.User,
		Parts: []message.ContentPart{message.TextContent{Text: promptText}},
	}
	trimmed := trimMessagesToSummaryBudget(msgs, p)
	return append(trimmed, promptMsg)
}

func buildCompactionSummaryMessages(sessionID string, msgs []message.Message, p provider.Provider, lean bool) []message.Message {
	promptText := prompt.SummarizerPrompt(p.Model().Provider)
	if lean {
		promptText = prompt.LeanSummarizerPrompt(p.Model().Provider)
	}
	structured := buildStructuredConversationSummary(sessionID, msgs)
	budgeted := trimTextToSummaryBudget(structured, p)
	return []message.Message{{
		Role:  message.User,
		Parts: []message.ContentPart{message.TextContent{Text: promptText + "\n\nConversation state to summarize:\n" + budgeted}},
	}}
}

func trimMessagesToSummaryBudget(msgs []message.Message, p provider.Provider) []message.Message {
	budget := summaryInputBudget(p)
	if budget <= 0 {
		return msgs
	}

	trimmed := append([]message.Message(nil), msgs...)
	for len(trimmed) > 2 && estimateMessagesTokens(trimmed) > budget {
		trimmed = trimmed[1:]
	}
	return trimmed
}

func trimTextToSummaryBudget(text string, p provider.Provider) string {
	budget := summaryInputBudget(p)
	if budget <= 0 {
		return text
	}
	return trimTextToContextWindow(text, budget, 0)
}

func summaryInputBudget(p provider.Provider) int64 {
	contextWindow := p.Model().ContextWindow
	if contextWindow <= 0 {
		return 0
	}
	budget := contextWindow - summaryOutputReservationTokens - summaryToolOverheadTokens
	if budget < summaryMinInputBudgetTokens {
		if contextWindow <= summaryMinInputBudgetTokens {
			return contextWindow
		}
		return summaryMinInputBudgetTokens
	}
	return budget
}

func estimateMessagesTokens(msgs []message.Message) int64 {
	var total int64
	for _, msg := range msgs {
		total += estimateMessageTokens(msg)
	}
	return total
}

func buildStructuredConversationSummary(sessionID string, msgs []message.Message) string {
	var b strings.Builder
	b.WriteString("Session ID: ")
	b.WriteString(sessionID)
	b.WriteString("\n")
	b.WriteString("Message count: ")
	b.WriteString(strconv.Itoa(len(msgs)))
	b.WriteString("\n\n")

	for i, msg := range msgs {
		b.WriteString("Message ")
		b.WriteString(strconv.Itoa(i + 1))
		b.WriteString(":\n")
		b.WriteString("- Role: ")
		b.WriteString(string(msg.Role))
		b.WriteString("\n")
		if msg.Model != "" {
			b.WriteString("- Model: ")
			b.WriteString(string(msg.Model))
			b.WriteString("\n")
		}
		if text := strings.TrimSpace(msg.Content().Text); text != "" {
			b.WriteString("- Text:\n")
			b.WriteString(indentSummaryBlock(text))
			b.WriteString("\n")
		}
		if thinking := strings.TrimSpace(msg.ReasoningContent().Thinking); thinking != "" {
			b.WriteString("- Reasoning:\n")
			b.WriteString(indentSummaryBlock(thinking))
			b.WriteString("\n")
		}
		if toolCalls := msg.ToolCalls(); len(toolCalls) > 0 {
			b.WriteString("- Tool calls:\n")
			for _, tc := range toolCalls {
				b.WriteString("  - ")
				b.WriteString(tc.Name)
				if tc.ID != "" {
					b.WriteString(" (#")
					b.WriteString(tc.ID)
					b.WriteString(")")
				}
				if input := strings.TrimSpace(tc.Input); input != "" {
					b.WriteString(" input:\n")
					b.WriteString(indentSummaryBlock(input))
				} else {
					b.WriteString("\n")
				}
			}
		}
		if toolResults := msg.ToolResults(); len(toolResults) > 0 {
			b.WriteString("- Tool results:\n")
			for _, tr := range toolResults {
				b.WriteString("  - ")
				b.WriteString(tr.Name)
				if tr.ToolCallID != "" {
					b.WriteString(" (#")
					b.WriteString(tr.ToolCallID)
					b.WriteString(")")
				}
				if shouldOmitToolResultContent(tr.Name) {
					b.WriteString(": <omitted from summary>\n")
					continue
				}
				if content := strings.TrimSpace(tr.Content); content != "" {
					b.WriteString(":\n")
					b.WriteString(indentSummaryBlock(content))
				} else {
					b.WriteString("\n")
				}
			}
		}
		if finish := msg.FinishPart(); finish != nil {
			b.WriteString("- Finish reason: ")
			b.WriteString(string(finish.Reason))
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}

	return strings.TrimSpace(b.String())
}

func shouldOmitToolResultContent(toolName string) bool {
	return strings.EqualFold(toolName, tools.BrowserScreenshotToolName)
}

func indentSummaryBlock(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = "    " + line
	}
	return strings.Join(lines, "\n")
}

func (a *agent) buildCompactionContinuationSummary(msgs []message.Message, summary, extras string) string {
	if strings.TrimSpace(extras) != "" {
		summary += "\n\n" + extras
	}
	summaryText := fmt.Sprintf("The following is a summary of the earlier conversation:\n\n%s\n\n---\nConversation continues below:", summary)
	if summaryNeedsContinuationPrompt(msgs) {
		return fmt.Sprintf(continuationMarkerTemplate, summaryText)
	}
	return summaryText
}

func summaryNeedsContinuationPrompt(msgs []message.Message) bool {
	if len(msgs) == 0 {
		return false
	}
	normalized := sanitizeToolCallHistory(msgs)
	if len(normalized) == 0 {
		return false
	}
	lastMsg := normalized[len(normalized)-1]
	if lastMsg.Role == message.Tool && len(lastMsg.ToolResults()) > 0 {
		return true
	}
	return lastMsg.Role == message.Assistant && len(lastMsg.ToolCalls()) > 0
}

// compactContext summarizes the conversation history to reduce context size.
// It creates a summary message and sets it as the session's SummaryMessageID so
// subsequent calls to processGeneration will start from the summary.

func (a *agent) compactContext(ctx context.Context, sessionID string) error {
	msgs, err := a.messages.List(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("failed to list messages for compaction: %w", err)
	}

	if len(msgs) < 4 {
		return nil // not enough messages to compact
	}

	result, err := a.generateAndPersistSummary(ctx, sessionID, summaryModeCompaction)
	if err != nil {
		return fmt.Errorf("failed to generate compaction summary: %w", err)
	}

	// Earlier reads are no longer in the model's context: forget the view
	// dedup windows so the next view delivers content instead of a stub.
	tools.ResetReadWindows(sessionID)

	logging.InfoPersist(fmt.Sprintf("Context compacted: %d messages summarized, SummaryMessageID: %s", len(msgs), result.message.ID))
	return nil
}

func (a *agent) prepareProvider(ctx context.Context, userPrompt string, personaContent string) (provider.Provider, error) {
	logging.Debug("prepareProvider", "agentName", string(a.agentName), "hasSkillManager", a.skillManager != nil, "hasPersona", personaContent != "")
	if isCleanModeContext(ctx) {
		return createAgentProvider(ctx, a.agentName, nil, nil, nil, "")
	}

	// The system prompt is session-stable (system_prompt_freeze.go): persona and
	// session policies are the ones the session started with; later switches
	// reach the model as <system-update> notices. Auto-activated skills never
	// enter the system prompt (they are delivered by autoSkillNotices), so the
	// user prompt no longer influences the build.
	_ = userPrompt
	personaContent, policies := sessionStartPromptInputs(ctx, personaContent)

	// When there is no skill manager, no persona and no session policy, use the
	// pre-built provider as-is.
	// A per-session model override also has to leave this fast path: a.provider was
	// built for the agent's configured model, so returning it would silently answer
	// on the wrong model.
	// Session MCP tools also leave the fast path: the pre-built provider's
	// system prompt does not name them.
	if a.skillManager == nil && personaContent == "" && len(policies) == 0 &&
		sessionLLMOverridesForContext(ctx).Model == "" && len(SessionTools(sessionIDFromContext(ctx))) == 0 {
		return a.provider, nil
	}

	return createAgentProvider(ctx, a.agentName, a.toolsForSession(sessionIDFromContext(ctx)), a.skillManager, policies, personaContent)
}

// sessionPolicyActive reports whether any per-session prompt policy (Ponytail,
// Superpowers, Caveman) is active for the request context. It gates the
// prepareProvider fast path that would otherwise reuse the pre-built provider.
func sessionPolicyActive(ctx context.Context) bool {
	return ponytailModeForContext(ctx).IsActive() ||
		superpowersEnabledForContext(ctx) ||
		learningEnabledForContext(ctx) ||
		cavemanModeForContext(ctx).IsActive()
}

// sessionPolicyInstructions returns the per-session policy rulesets to inject
// after any automatically activated skill, in a deliberate order: the
// Superpowers development lifecycle first, then Learning (both govern how work is
// approached), then Caveman (it governs how the result is written up), then
// Ponytail (it governs how much gets built). All remain subordinate to direct user
// instructions and AGENTS.md, which the rulesets state explicitly.
func sessionPolicyInstructions(ctx context.Context) []string {
	var injected []string

	// Superpowers mode (per-session, ctx-threaded): the opt-in disciplined
	// development workflow, injected before each turn like any other skill.
	if superpowersEnabledForContext(ctx) {
		if text := prompt.InjectSkillInstructions("superpowers", superpowers.Instructions()); text != "" {
			injected = append(injected, text)
		}
	}

	// Learning mode (per-session, ctx-threaded): the opt-in learner/documentarian
	// policy. Injected after superpowers (both govern how work is approached) and
	// before caveman/ponytail (which govern how the output is written up).
	if learningEnabledForContext(ctx) {
		if text := prompt.InjectSkillInstructions("learning", learning.Instructions()); text != "" {
			injected = append(injected, text)
		}
	}

	// Caveman mode (per-session, ctx-threaded, or from Caveman.DefaultMode): the
	// output-brevity policy. It constrains prose only, never the work itself.
	if mode := cavemanModeForContext(ctx); mode.IsActive() {
		if text := prompt.InjectSkillInstructions("caveman ("+mode.String()+")", caveman.Instructions(mode)); text != "" {
			injected = append(injected, text)
		}
	}

	// Ponytail mode (per-session, ctx-threaded): when active, inject the
	// "lazy senior developer" ruleset before each turn just like any other skill.
	if mode := ponytailModeForContext(ctx); mode.IsActive() {
		if text := prompt.InjectSkillInstructions("ponytail ("+mode.String()+")", ponytail.Instructions(mode)); text != "" {
			injected = append(injected, text)
		}
	}

	return injected
}

func createAgentProvider(ctx context.Context, agentName config.AgentName, agentTools []tools.BaseTool, skillManager *skills.SkillManager, activeSkillInstructions []string, personaContent ...string) (provider.Provider, error) {
	logging.Debug("createAgentProvider", "agentName", string(agentName))
	// PANDO-T-0002: a deterministic, test-only fixture agent that answers
	// without any LLM call. maybeFixtureProvider is a no-op (nil, false) in
	// every binary not built with `-tags agui_fixture_agent` — see
	// fixture_hitl_agent_stub.go/fixture_hitl_agent.go.
	if fixtureProvider, ok := maybeFixtureProvider(agentName); ok {
		return fixtureProvider, nil
	}
	cfg := config.Get()
	agentConfig, ok := cfg.Agents[agentName]
	if !ok {
		return nil, fmt.Errorf("agent %s not found", agentName)
	}
	// Per-session model override (request-scoped): when this session selected a
	// specific model, use it instead of the agent's globally configured model.
	// agentConfig is a copy of the map value, so this never mutates global config
	// and is safe for concurrent sessions running different models in parallel.
	sessionOverrides := sessionLLMOverridesForContext(ctx)
	if sessionOverrides.Model != "" {
		if _, supported := models.SupportedModels()[sessionOverrides.Model]; supported {
			agentConfig.Model = sessionOverrides.Model
		} else {
			logging.Debug("createAgentProvider: ignoring unsupported session model override", "model", sessionOverrides.Model)
		}
	}
	model, ok := models.SupportedModels()[agentConfig.Model]
	if !ok {
		return nil, fmt.Errorf("model %s not supported", agentConfig.Model)
	}
	logging.Debug("createAgentProvider", "agentName", string(agentName), "model", agentConfig.Model, "provider", model.Provider)

	// Resolve the provider account: by AccountID if set, otherwise by provider type.
	var acc *config.ProviderAccount
	var err error
	if model.AccountID != "" {
		acc, err = config.ResolveProviderAccountByID(model.AccountID)
	} else {
		acc, err = config.ResolveProviderAccountForType(model.Provider)
	}
	if err != nil {
		return nil, fmt.Errorf("could not resolve provider account: %w", err)
	}
	if acc.Disabled {
		return nil, fmt.Errorf("provider account %q is disabled", acc.ID)
	}

	// Auto mode: a candidate that still has fallbacks left gets a reduced retry
	// budget so a failing provider hands over quickly.
	retryBudget := autoRetryBudget(sessionIDFromContext(ctx))
	if providerBuilderHook != nil {
		if p, ok := providerBuilderHook(model, retryBudget); ok {
			return p, nil
		}
	}

	maxTokens := config.ResolveAgentMaxTokens(agentName, agentConfig, model)

	pc := ""
	if len(personaContent) > 0 {
		pc = personaContent[0]
	}
	systemMessage := buildSystemMessage(ctx, agentName, model.Provider, model.APIModel, agentTools, skillManager, activeSkillInstructions, pc)

	// For models with special provider options (reasoning effort, thinking mode),
	// build opts explicitly using resolved account credentials. sessionOverrides
	// was resolved above (also carries the per-session model override).
	needsExtraOpts := (model.Provider == models.ProviderOpenAI && model.CanReason) ||
		(model.Provider == models.ProviderCopilot && model.CanReason) ||
		(model.Provider == models.ProviderLocal && model.CanReason) ||
		(model.Provider == models.ProviderAnthropic && model.CanReason)

	if needsExtraOpts {
		opts := []provider.ProviderClientOption{
			provider.WithAgentName(string(agentName)),
			provider.WithAPIKey(acc.APIKey),
			provider.WithModel(model),
			provider.WithSystemMessage(systemMessage),
			provider.WithMaxTokens(maxTokens),
		}
		if retryBudget > 0 {
			opts = append(opts, provider.WithMaxRetries(retryBudget))
		}
		if (model.Provider == models.ProviderOpenAI || model.Provider == models.ProviderLocal) && model.CanReason {
			oaiOpts := []provider.OpenAIOption{
				provider.WithReasoningEffort(effectiveReasoningEffort(model, agentConfig, sessionOverrides)),
			}
			oaiOpts = append(oaiOpts, openAIAccountOptions(acc)...)
			opts = append(opts, provider.WithOpenAIOptions(oaiOpts...))
		}
		if model.Provider == models.ProviderCopilot && model.CanReason {
			opts = append(opts, provider.WithCopilotOptions(
				provider.WithCopilotReasoningEffort(effectiveReasoningEffort(model, agentConfig, sessionOverrides)),
			))
		}
		if model.Provider == models.ProviderCopilot {
			opts = append(opts, provider.WithCopilotOptions(copilotAgentOptions(agentName)...))
		}
		if model.Provider == models.ProviderAnthropic && model.CanReason {
			opts = append(opts, provider.WithAnthropicOptions(
				provider.WithAnthropicThinkingMode(effectiveAnthropicThinkingMode(model, agentConfig, sessionOverrides)),
				provider.WithAnthropicReasoningEffort(effectiveAnthropicEffort(agentName, model, agentConfig, sessionOverrides)),
			))
		}
		if model.Provider == models.ProviderAnthropic {
			if anthOpts := anthropicAccountOptions(acc); len(anthOpts) > 0 {
				opts = append(opts, provider.WithAnthropicOptions(anthOpts...))
			}
		}
		if acc.BaseURL != "" && model.Provider == models.ProviderOllama {
			opts = append(opts, provider.WithOpenAIOptions(
				provider.WithOpenAIBaseURL(models.ResolveOllamaBaseURL(acc.BaseURL)),
			))
		}
		// Apply cache-disable options from global config
		anthCacheOpts, oaiCacheOpts, gemCacheOpts := provider.CacheDisabledOptions()
		if len(anthCacheOpts) > 0 {
			opts = append(opts, provider.WithAnthropicOptions(anthCacheOpts...))
		}
		if len(oaiCacheOpts) > 0 {
			opts = append(opts, provider.WithOpenAIOptions(oaiCacheOpts...))
		}
		if len(gemCacheOpts) > 0 {
			opts = append(opts, provider.WithGeminiOptions(gemCacheOpts...))
		}
		agentProvider, err := provider.NewProvider(model.Provider, opts...)
		if err != nil {
			return nil, fmt.Errorf("could not create provider: %v", err)
		}
		return agentProvider, nil
	}

	extraOpts := []provider.ProviderClientOption{provider.WithAgentName(string(agentName))}
	if retryBudget > 0 {
		extraOpts = append(extraOpts, provider.WithMaxRetries(retryBudget))
	}
	if model.Provider == models.ProviderCopilot {
		extraOpts = append(extraOpts, provider.WithCopilotOptions(copilotAgentOptions(agentName)...))
	}
	if oaiOpts := openAIAccountOptions(acc); len(oaiOpts) > 0 && model.Provider == models.ProviderOpenAI {
		extraOpts = append(extraOpts, provider.WithOpenAIOptions(oaiOpts...))
	}
	if anthOpts := anthropicAccountOptions(acc); len(anthOpts) > 0 && model.Provider == models.ProviderAnthropic {
		extraOpts = append(extraOpts, provider.WithAnthropicOptions(anthOpts...))
	}
	// Route the configured effort to OpenRouter, xAI, Groq, openai-compatible
	// and Gemini / Vertex AI, which otherwise always ran at the provider default.
	extraOpts = append(extraOpts, provider.ReasoningEffortOptions(model, effectiveReasoningEffort(model, agentConfig, sessionOverrides))...)
	agentProvider, err := provider.NewProviderFromAccount(*acc, model, maxTokens, systemMessage, extraOpts...)
	if err != nil {
		return nil, fmt.Errorf("could not create provider: %w", err)
	}
	return agentProvider, nil
}

// openAIAccountOptions maps the optional per-account OpenAI settings
// (Responses API switch, verbosity) to provider options. Unset = provider defaults.
func openAIAccountOptions(acc *config.ProviderAccount) []provider.OpenAIOption {
	if acc == nil {
		return nil
	}
	var opts []provider.OpenAIOption
	if acc.OpenAIResponsesAPI != nil {
		opts = append(opts, provider.WithOpenAIResponsesAPI(*acc.OpenAIResponsesAPI))
	}
	if v := strings.TrimSpace(acc.OpenAIVerbosity); v != "" {
		opts = append(opts, provider.WithOpenAIVerbosity(v))
	}
	return opts
}

// anthropicAccountOptions maps the optional per-account Anthropic settings
// (context management, 1h cache TTL) to provider options. Both are off by
// default. Bedrock never gets context management (the provider also ignores it).
func anthropicAccountOptions(acc *config.ProviderAccount) []provider.AnthropicOption {
	if acc == nil || acc.Type != models.ProviderAnthropic {
		return nil
	}
	var opts []provider.AnthropicOption
	if cm := acc.AnthropicContextManagement; cm != nil && cm.Enabled {
		opts = append(opts, provider.WithAnthropicContextManagement(provider.AnthropicContextManagement{
			Enabled:            true,
			TriggerFraction:    cm.TriggerFraction,
			KeepToolUses:       cm.KeepToolUses,
			ClearAtLeastTokens: int64(cm.ClearAtLeastTokens),
			ExcludeTools:       cm.ExcludeTools,
		}))
	}
	if acc.AnthropicCacheTTL1h {
		opts = append(opts, provider.WithAnthropicCacheTTL1h(true))
	}
	return opts
}

// copilotAgentOptions tells Copilot what kind of request an agent makes. The
// coder is the agent loop the user drives; every other agent runs on its behalf.
// Titles additionally go to Copilot's free utility model first.
func copilotAgentOptions(agentName config.AgentName) []provider.CopilotOption {
	switch agentName {
	case config.AgentTitle:
		return []provider.CopilotOption{
			provider.WithCopilotInteractionType(provider.CopilotInteractionBackground),
			provider.WithCopilotUtilityModel(provider.CopilotUtilityTitleModel),
		}
	case config.AgentSummarizer:
		return []provider.CopilotOption{provider.WithCopilotInteractionType(provider.CopilotInteractionCompaction)}
	case config.AgentTask:
		return []provider.CopilotOption{provider.WithCopilotInteractionType(provider.CopilotInteractionSubagent)}
	case config.AgentPersonaSelector, config.AgentContextEnricher:
		return []provider.CopilotOption{provider.WithCopilotInteractionType(provider.CopilotInteractionBackground)}
	default:
		return []provider.CopilotOption{provider.WithCopilotInteractionType(provider.CopilotInteractionAgent)}
	}
}

func defaultAnthropicThinkingMode(model models.Model, configuredMode config.ThinkingMode) config.ThinkingMode {
	if model.Provider == models.ProviderAnthropic && model.CanReason && configuredMode == "" {
		return config.ThinkingMedium
	}
	return configuredMode
}

func buildSystemMessage(
	ctx context.Context,
	agentName config.AgentName,
	modelProvider models.ModelProvider,
	modelAPIID string,
	agentTools []tools.BaseTool,
	skillManager *skills.SkillManager,
	activeSkillInstructions []string,
	personaContent string,
) string {
	if isCleanModeContext(ctx) {
		return ""
	}
	cfg := config.Get()
	if cfg == nil {
		return prompt.GetAgentPrompt(agentName, modelProvider, globalLuaManager)
	}
	// Built once per session and key, then reused verbatim: see
	// system_prompt_freeze.go for why the bytes must not move between turns.
	key := systemPromptKey(ctx, agentName, modelProvider, modelAPIID, agentTools, activeSkillInstructions, personaContent)
	return frozenSystemPrompt(ctx, key, func() string {
		return buildSystemMessageUncached(ctx, cfg, agentName, modelProvider, modelAPIID, agentTools, skillManager, activeSkillInstructions, personaContent)
	})
}

func buildSystemMessageUncached(
	ctx context.Context,
	cfg *config.Config,
	agentName config.AgentName,
	modelProvider models.ModelProvider,
	modelAPIID string,
	agentTools []tools.BaseTool,
	skillManager *skills.SkillManager,
	activeSkillInstructions []string,
	personaContent string,
) string {
	skillsMetadata := ""
	if skillManager != nil && (agentName == config.AgentCoder || agentName == config.AgentTask) {
		skillsMetadata = prompt.InjectSkillsMetadata(skillManager.GetAllMetadata())
	}

	buildCtx := ctx
	if buildCtx == nil {
		buildCtx = context.Background()
	}

	var systemMessage string
	var err error
	if override := strings.TrimSpace(sessionLLMOverridesForContext(ctx).SystemPrompt); override != "" {
		// A session-level SystemPrompt (AG-UI profile) replaces the built-in
		// base prompt and the project context files; skills still apply.
		systemMessage = composeOverrideSystemPrompt(override, skillsMetadata, activeSkillInstructions)
	} else {
		systemMessage, err = prompt.BuildPrompt(buildCtx, agentName, modelProvider, globalLuaManager,
			// Date only: the prompt is frozen per session, but a rebuild (model
			// switch, compaction, restart) must not differ by a clock value.
			prompt.WithEnvironment(cfg.WorkingDir, isGitRepo(cfg.WorkingDir), goruntime.GOOS, time.Now().Format("2006-01-02")),
			prompt.WithGitInfo(getGitBranch(cfg.WorkingDir), "", ""),
			prompt.WithMCPServers(promptMCPServerNames(cfg)),
			prompt.WithTools(promptToolNames(agentTools)),
			// The model API id drives the model-family templates; without it
			// every model would get the provider-level fallback.
			prompt.WithModel(modelAPIID),
			prompt.WithContextFiles(prompt.LoadContextFilesFromConfig()),
			prompt.WithSkills(skillsMetadata, activeSkillInstructions),
		)
	}
	if err != nil {
		logging.Warn("Template prompt build failed; falling back to legacy system prompt", "agent", string(agentName), "error", err)
		systemMessage = prompt.GetAgentPrompt(agentName, modelProvider, globalLuaManager)
	} else {
		logging.Debug("Self-improvement prompt build completed",
			"agent", string(agentName),
			"provider", string(modelProvider),
			"prompt_length", len(systemMessage),
		)
	}

	sections := make([]string, 0, 3)

	// Non-interactive mode: instruct agents to act autonomously without user feedback.
	if globalNonInteractive {
		sections = append(sections, nonInteractiveInstructions)
	}

	// Persona instructions are appended to the system prompt so they take effect
	// without polluting the user message. They come after the base
	// identity/workflow instructions so they can override or extend them.
	if personaContent != "" {
		sections = append(sections, personaContent)
	}

	// The memories block goes last: it is session-specific, so placing it after
	// the static content keeps the static prefix shareable across sessions. It
	// is frozen per session (see sessionMemoryBlock) like the rest of the prompt.
	if memBlock := sessionMemoryBlock(ctx); memBlock != "" {
		sections = append(sections, memBlock)
	}

	finalPrompt := systemMessage
	if len(sections) > 0 {
		finalPrompt += "\n\n" + strings.Join(sections, "\n\n")
	}
	logging.Debug("System prompt built",
		"agent", string(agentName),
		"length", len(finalPrompt),
		"sections", len(sections),
		"system_prompt", finalPrompt,
	)
	return finalPrompt
}

// composeOverrideSystemPrompt builds the system prompt of a session that
// carries a SystemPrompt override: the override text first, then the skills
// sections the template builder would otherwise have rendered.
func composeOverrideSystemPrompt(override, skillsMetadata string, activeSkills []string) string {
	parts := []string{override}
	if skillsMetadata != "" {
		parts = append(parts, "# Available Skills\n"+skillsMetadata+"\n\nWhen the user invokes a skill by name, read the skill's full instructions and follow them precisely.")
	}
	for _, s := range activeSkills {
		if strings.TrimSpace(s) != "" {
			parts = append(parts, "## Active Skill Instructions\n"+s)
		}
	}
	return strings.Join(parts, "\n\n")
}

// promptMcpCatalogListing renders the MCP catalog for the system prompt. It
// only ever reads names off the already-discovered catalog: it must not open
// MCP connections, and it must never populate the shared cache with tools bound
// to a throwaway permission service (PANDO-US-0031, defect 2 -- that used to
// deadlock the next MCP tool call on every surface, the TUI included).
func promptMcpCatalogListing(ctx context.Context) string {
	names := append(CachedMcpToolNames(), sessionMCPToolNames(sessionIDFromContext(ctx))...)
	sort.Strings(names)
	return prompt.FormatMCPToolsForPrompt(names)
}

func promptMCPServerNames(cfg *config.Config) []string {
	if cfg == nil || len(cfg.MCPServers) == 0 {
		return nil
	}

	names := make([]string, 0, len(cfg.MCPServers))
	for name := range cfg.MCPServers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func promptToolNames(agentTools []tools.BaseTool) []string {
	if len(agentTools) == 0 {
		return nil
	}

	names := make([]string, 0, len(agentTools))
	for _, tool := range agentTools {
		if tool == nil {
			continue
		}
		name := strings.TrimSpace(tool.Info().Name)
		if name == "" {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func getGitBranch(dir string) string {
	branchFile := filepath.Join(dir, ".git", "HEAD")
	data, err := os.ReadFile(branchFile)
	if err != nil {
		return ""
	}

	line := strings.TrimSpace(string(data))
	const prefix = "ref: refs/heads/"
	if strings.HasPrefix(line, prefix) {
		return strings.TrimPrefix(line, prefix)
	}
	if len(line) >= 8 {
		return line[:8]
	}
	return line
}

func isGitRepo(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

func effectiveMaxTokens(agentName config.AgentName, model models.Model) int {
	agentCfg := config.Agent{}
	if cfg := config.Get(); cfg != nil {
		if ac, ok := cfg.Agents[agentName]; ok {
			agentCfg = ac
		}
	}
	return int(config.ResolveAgentMaxTokens(agentName, agentCfg, model))
}

// estimateMessageTokens returns a rough token estimate for a single message.
// Uses the heuristic of 1 token ≈ 4 UTF-8 bytes.
func estimateMessageTokens(msg message.Message) int64 {
	chars := int64(len(msg.Content().Text))
	for _, tc := range msg.ToolCalls() {
		chars += int64(len(tc.Input))
	}
	return chars / 4
}

// trimTextToContextWindow trims text from the beginning so that its estimated
// token count fits within contextWindow - reservation tokens.
// Returns the original text if contextWindow <= 0.
func trimTextToContextWindow(text string, contextWindow int64, reservation int64) string {
	if contextWindow <= 0 {
		return text
	}
	available := contextWindow - reservation
	if available <= 0 {
		available = contextWindow / 2
	}
	maxChars := available * 4
	if int64(len(text)) <= maxChars {
		return text
	}
	// Keep the most recent portion (tail) of the text.
	trimmed := text[int64(len(text))-maxChars:]
	// Advance to the next newline to avoid cutting in mid-sentence.
	if idx := strings.IndexByte(trimmed, '\n'); idx > 0 && idx < 200 {
		trimmed = trimmed[idx+1:]
	}
	logging.InfoPersist(fmt.Sprintf(
		"Conversation text trimmed for compaction: %d→%d chars (context window=%d tokens)",
		len(text), len(trimmed), contextWindow,
	))
	return trimmed
}

// CreateAgentProvider creates a provider for the given agent name.
// It is exported for use in app-layer code that needs a provider outside of the agent itself
// (e.g. the context-enricher LLM planner adapter).
func CreateAgentProvider(ctx context.Context, agentName config.AgentName) (provider.Provider, error) {
	return createAgentProvider(ctx, agentName, nil, nil, nil)
}

// findToolForCall returns the tool a model call names. An exact name match
// across the whole list wins; only when nothing matches is the cross-model
// alias (e.g. "read" -> "view") tried, so a tool literally named like an alias
// (an MCP tool called "cat") is never shadowed by a built-in.
func findToolForCall(list []tools.BaseTool, name string) tools.BaseTool {
	for _, t := range list {
		if t.Info().Name == name {
			return t
		}
	}
	if resolved := tools.ResolveToolAlias(name); resolved != name {
		for _, t := range list {
			if t.Info().Name == resolved {
				return t
			}
		}
	}
	return nil
}
