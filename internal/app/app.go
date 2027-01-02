package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/digiogithub/pando/internal/fswatch"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/digiogithub/pando/internal/agentvcs"
	"github.com/digiogithub/pando/internal/auth"
	"github.com/digiogithub/pando/internal/caveman"
	"github.com/digiogithub/pando/internal/commands"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/cronjob"
	"github.com/digiogithub/pando/internal/db"
	"github.com/digiogithub/pando/internal/design"
	"github.com/digiogithub/pando/internal/evaluator"
	"github.com/digiogithub/pando/internal/extensions"
	"github.com/digiogithub/pando/internal/format"
	"github.com/digiogithub/pando/internal/history"
	"github.com/digiogithub/pando/internal/ipc"
	"github.com/digiogithub/pando/internal/ipc/failover"
	"github.com/digiogithub/pando/internal/ipc/protocol"
	"github.com/digiogithub/pando/internal/llm/agent"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/prompt"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/lsp"
	"github.com/digiogithub/pando/internal/luaengine"
	"github.com/digiogithub/pando/internal/mcpgateway"
	mesnadaACP "github.com/digiogithub/pando/internal/mesnada/acp"
	mesnadaAgent "github.com/digiogithub/pando/internal/mesnada/agent"
	"github.com/digiogithub/pando/internal/mesnada/conclusion"
	mesnadaConfig "github.com/digiogithub/pando/internal/mesnada/config"
	mesnadaOrch "github.com/digiogithub/pando/internal/mesnada/orchestrator"
	"github.com/digiogithub/pando/internal/mesnada/persona"
	"github.com/digiogithub/pando/internal/mesnada/persona/builtin"
	mesnadaServer "github.com/digiogithub/pando/internal/mesnada/server"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/observability"
	"github.com/digiogithub/pando/internal/permission"
	"github.com/digiogithub/pando/internal/ponytail"
	"github.com/digiogithub/pando/internal/project"
	"github.com/digiogithub/pando/internal/pubsub"
	rag "github.com/digiogithub/pando/internal/rag"
	"github.com/digiogithub/pando/internal/rag/kb"
	"github.com/digiogithub/pando/internal/savings"
	"github.com/digiogithub/pando/internal/session"
	sessionhistory "github.com/digiogithub/pando/internal/session/history"
	"github.com/digiogithub/pando/internal/sessioncron"
	"github.com/digiogithub/pando/internal/skills"
	skillcatalog "github.com/digiogithub/pando/internal/skills/catalog"
	"github.com/digiogithub/pando/internal/tui/styles"
	"github.com/digiogithub/pando/internal/tui/theme"
	"github.com/digiogithub/pando/internal/userinput"
	"github.com/digiogithub/pando/internal/version"
	"github.com/digiogithub/pando/pkg/extension"
)

type App struct {
	Sessions    session.Service
	Messages    message.Service
	History     history.Service
	Permissions permission.Service
	UserInput   userinput.Service
	DBQuerier   db.Querier

	// rwConn is the SQLite connection pool New was given; every instance opens
	// pando.db read-write through the multi-writer engine.
	rwConn *sql.DB

	CoderAgent agent.Service

	// coderToolsBuilder rebuilds the coder agent's tool set with the current
	// configuration. RefreshAgentTools uses it to pick up MCP servers added or
	// edited at runtime without restarting the process.
	coderToolsBuilder func() []tools.BaseTool

	Projects            project.Service
	ProjectManager      *project.Manager
	AgentVCS            agentvcs.Service
	LSPClients          map[string]*lsp.Client
	SkillManager        *skills.SkillManager
	MesnadaOrchestrator *mesnadaOrch.Orchestrator
	CronService         *cronjob.Service
	MesnadaServer       *mesnadaServer.Server
	Remembrances        *rag.RemembrancesService
	ContextEnricher     *rag.ContextEnricher
	LuaManager          *luaengine.FilterManager
	MCPGateway          *mcpgateway.Gateway
	Evaluator           *evaluator.EvaluatorService

	// Extensions owns the compiled-in extensions (pkg/extension). It is always
	// non-nil; a build with no extensions simply holds an empty manager.
	Extensions *extension.Manager

	// MemorySink is the fan-out from remembrance writes to the extensions that
	// observe them. Nil unless [Extensions.Memory] opens the gate and a loaded
	// extension implements extension.MemorySink.
	MemorySink *extensions.MemoryPublisher

	// Identity reports who the host is running for, when a loaded extension
	// implements extension.IdentityProvider. It is always non-nil and is asked
	// per use, never cached, so a sign-in or a sign-out during a run takes
	// effect without a restart. With no provider it always reports false and
	// every consumer behaves exactly as an unextended Pando.
	Identity func(ctx context.Context) (extensions.Identity, bool)

	// UIPolicy reports what the settings surfaces should hide and what they
	// should render read-only, when a loaded extension implements
	// extension.UIPolicyProvider. It is always non-nil and is asked at render
	// time, so a policy that appears or disappears during a run takes effect on
	// the next rebuild. With no provider it returns the zero policy and every
	// surface behaves exactly as an unextended Pando.
	UIPolicy func(ctx context.Context) extensions.UIPolicy

	// delegationSupervisor implements Case A of the delegated-conclusion protocol
	// (inject a completed subagent's conclusion into a still-running parent loop).
	// It is nil when delegation is disabled (default-off).
	delegationSupervisor *delegationSupervisor

	// ResumeHandlers lets a surface that streams runs (the WebUI API, ACP) own
	// the runs the delegation supervisor resumes for an idle session, instead of
	// the agent draining them. Always non-nil; with nothing registered (TUI, CLI)
	// resumed runs are drained by the agent exactly as before.
	ResumeHandlers *agent.ResumeRegistry

	// SessionCron is the in-process, session-scoped scheduler behind the
	// cron_create tools and /loop. Nil when the feature is disabled.
	SessionCron *sessioncron.Service

	// agentdPeer makes this instance an agentd peer that takes its own mail
	// (agentd_peer.go). Nil when it is not one.
	agentdPeer *agentdPeerService

	// acpResumeUnregister removes the in-app ACP server's resume handler.
	acpResumeUnregister func()

	// IPCBus is set on the leader instance after calling SetupIPC.
	// Followers leave this nil.
	IPCBus *ipc.Bus
	// IPCIsPrimary is true when this instance holds the IPC lock (the leader).
	IPCIsPrimary bool

	// ipcWatcher is the failover watcher. Non-nil when IPC is active.
	ipcWatcher *failover.Watcher

	// ---- Follower-only IPC context (set via SetIPCSecondaryContext) ----

	// ipcSecondary is true when this instance started as an IPC follower.
	ipcSecondary bool
	// ipcClient is the ZMQ client used by follower instances.
	ipcClient *ipc.Client
	// ipcWorkdir is the working directory used to derive IPC ports and lock path.
	ipcWorkdir string
	// ipcInstanceID is the instance ID used in lock acquisition and IPC messaging.
	ipcInstanceID string
	// ipcPubPort and ipcRPCPort are the leader's ports, rebound on promotion.
	ipcPubPort int
	ipcRPCPort int
	// ipcBusSetupFunc is provided by the entrypoint and registers the bridge
	// handlers on the bus created at promotion.
	ipcBusSetupFunc func(ctx context.Context, bus *ipc.Bus) error

	// externalRuns tracks the sessions IPC followers report running (leader
	// side, see follower_sync.go). followerSyncStop stops this follower's
	// reporting loop after its final sync.
	externalRuns      *externalRuns
	followerSyncStop  func()
	externalSweepOnce sync.Once

	openlitShutdown func(context.Context) error

	// telemetryShutdown stops the opt-in remote logging runtime (see
	// telemetry.go), if one was started for this App instance.
	telemetryShutdown func(context.Context) error

	clientsMutex sync.RWMutex
	// lspSpawning tracks LSP servers whose lazy startup is in flight,
	// lspInstalling those whose binary is being downloaded, and lspUnavailable
	// those that cannot run, with the reason why. All three are guarded by
	// clientsMutex and prevent re-attempting the same server on every file
	// edit. See EnsureLSPForFileTrigger.
	lspSpawning    map[string]struct{}
	lspInstalling  map[string]struct{}
	lspUnavailable map[string]lspUnavailableEntry

	watcherCancelFuncs []context.CancelFunc
	// lspWatchers maps an LSP client name to its current watcher, so a restart
	// can stop the old one. Guarded by cancelFuncsMutex.
	lspWatchers map[string]lspWatcherEntry
	lspRestarts *restartLimiter
	// wsHub is the single shared recursive workspace watcher consumed by every
	// LSP client and the bootstrap watcher. Created lazily; guarded by
	// cancelFuncsMutex and closed in Shutdown.
	wsHub            *fswatch.Hub
	cancelFuncsMutex sync.Mutex
	watcherWG        sync.WaitGroup

	// deferredCodeIndex holds the startup code indexing/watching skipped while
	// this instance was an IPC follower; PromoteToPrimary runs it once.
	deferredCodeIndex   func()
	deferredCodeIndexMu sync.Mutex
}

// AppOptions configures optional behaviour for New().
type AppOptions struct {
	// SkipLSP disables LSP client initialisation. Set this to true in headless
	// modes (e.g. ACP stdio) where the editor manages its own language servers.
	SkipLSP bool
	// SkipMesnadaServer avoids starting the embedded Mesnada HTTP server while
	// still allowing the orchestrator and related tools to be initialized.
	SkipMesnadaServer bool
	// StartupMode identifies the mode in which Pando is starting so background
	// remembrances behaviors can be aligned consistently across entrypoints.
	StartupMode string
	// SkipStartupIndexing disables the startup KB import, the KB watcher and
	// the code-index startup scan/watcher. Set it for one-shot runs (`-p`,
	// `--goal`, mesnada pando-cli subagents): those processes are short-lived,
	// often started several at a time, and re-running a full embedding sync in
	// each one saturates the embedding backend (e.g. Ollama at 100% CPU).
	SkipStartupIndexing bool
	// ChildParentInstanceID is set when this process was spawned as a project
	// child by another Pando instance. Child instances must not spawn nested
	// project children, but they still import peer projects for IPC delegation.
	ChildParentInstanceID string
	// DBQuerier overrides the db.Querier used for sessions, messages, and projects.
	// When non-nil this querier is used instead of db.New(conn).
	DBQuerier db.Querier
	// IPCFollower is true when another process holds the IPC lock for this
	// workdir: the singleton jobs (code index + watcher, evaluator sweeps) are
	// left to the leader until failover promotes this instance.
	IPCFollower bool
	// NonInteractive is true for one-shot runs (`-p`, `--goal`): such a
	// process never becomes an agentd peer.
	NonInteractive bool
	// InstanceID identifies the current Pando process for project child ownership.
	InstanceID string
	// WebChildTLSCertFile/WebChildTLSKeyFile configure the certificate the
	// project manager passes to spawned background WebUI children.
	WebChildTLSCertFile string
	WebChildTLSKeyFile  string
	WebChildTLSDataDir  string
}

// findFreePort returns the first available TCP port starting at preferred, trying
// up to 10 sequential candidates, then falling back to an OS-assigned port.
func findFreePort(host string, preferred int) int {
	if host == "" {
		host = "127.0.0.1"
	}
	for offset := 0; offset <= 10; offset++ {
		port := preferred + offset
		ln, err := net.Listen("tcp", net.JoinHostPort(host, fmt.Sprintf("%d", port)))
		if err == nil {
			_ = ln.Close()
			return port
		}
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		return preferred // give up, let the server fail with a clear error
	}
	defer ln.Close()
	if addr, ok := ln.Addr().(*net.TCPAddr); ok {
		return addr.Port
	}
	return preferred
}

func New(ctx context.Context, conn *sql.DB, opts ...AppOptions) (*App, error) {
	// warmEnricher builds the context-enrichment agent once extensions started.
	var warmEnricher func()

	opt := AppOptions{}
	if len(opts) > 0 {
		opt = opts[0]
	}

	// Use the provided querier override, or the direct querier on conn.
	var q db.Querier
	rawQ := db.New(conn) // always needed for history (uses WithTx)
	if opt.DBQuerier != nil {
		q = opt.DBQuerier
	} else {
		q = rawQ
	}
	sessions := session.NewService(q)
	messages := message.NewService(q)
	files := history.NewService(rawQ, conn)
	// project.NewService uses *db.Queries directly (UpdateProjectName is not in db.Querier).
	projects := project.NewService(rawQ)

	// Full-session history search for the session_history tool.
	sessionhistory.SetDefault(sessionhistory.NewSQLiteSearcher(conn))
	// Durable copy of auto-cached tool outputs, so cache_read survives restarts
	// and LRU evictions.
	tools.SetToolOutputStore(tools.NewSQLToolOutputStore(conn))

	app := &App{
		ResumeHandlers: agent.NewResumeRegistry(),
		Sessions:       sessions,
		Messages:       messages,
		History:        files,
		Permissions:    permission.NewPermissionService(),
		UserInput:      userinput.NewService(),
		DBQuerier:      q,
		rwConn:         conn,
		ipcSecondary:   opt.IPCFollower,
		externalRuns:   newExternalRuns(externalRunTTL),
		Projects:       projects,
		LSPClients:     make(map[string]*lsp.Client),
		lspSpawning:    make(map[string]struct{}),
		lspInstalling:  make(map[string]struct{}),
		lspUnavailable: make(map[string]lspUnavailableEntry),
	}

	// Wire the project registry into pando_setup's "projects" command so the
	// agent can discover which projects it may target with mesnada_spawn_agent's
	// "project" argument.
	agent.SetProjectServiceForTools(projects)

	// CORE-20: extensions that supply configuration load first and their
	// overlays apply before anything below reads configuration that it only
	// reads once (the project manager, skills, Remembrances, which extensions
	// load, the memory hooks). The prompt runner is a function pointer, so it
	// is published now and every extension, early or not, sees it at Provision.
	app.registerPromptRunner()
	configPhase := extensions.LoadConfigPhase(ctx, extensions.Options{Config: config.Get()})

	// Persist which SKILL.md skills run in which session (auto and tool loads).
	agent.SetSkillUsageRecorder(skills.NewDBRecorder(q))
	// Persist each session's frozen system prompt so restarts keep the
	// provider prompt cache warm (internal/llm/agent/system_prompt_store.go).
	agent.SetFrozenPromptStore(rawQ)

	// Initialize project manager (Phase 2).
	mgr, mgrErr := project.NewManager(ctx, projects, project.ManagerOptions{
		ParentInstanceID:  opt.InstanceID,
		SpawnDisabled:     opt.ChildParentInstanceID != "",
		WebTLSCertFile:    opt.WebChildTLSCertFile,
		WebTLSKeyFile:     opt.WebChildTLSKeyFile,
		WebTLSDataDir:     opt.WebChildTLSDataDir,
		MaxWebInstances:   config.Get().Projects.MaxWebInstances,
		WebStartupTimeout: config.Get().ProjectsWebStartupWait(),
	})
	if mgrErr != nil {
		return nil, fmt.Errorf("failed to initialize project manager: %w", mgrErr)
	}
	app.ProjectManager = mgr

	// Auto-register the current working directory as a known global project so
	// other Pando instances can discover it.  Only register when there is a
	// config file present (i.e. the directory is a real Pando project).
	go func() {
		cwd := config.WorkingDirectory()
		if opt.ChildParentInstanceID == "" && cwd != "" && config.HasConfigFileAt(cwd) {
			name := filepath.Base(cwd)
			if err := config.RegisterSelfAsGlobalProject(cwd, name); err != nil {
				logging.Warn("failed to register self as global project", "error", err)
			}
		}
		// Seed local DB with peer projects from the global registry. Project-child
		// instances still need this for external warm delegation, but their own
		// working directory is skipped by Manager.SeedFromGlobal to avoid a
		// duplicate self row in the child workspace DB.
		mgr.SeedFromGlobal(ctx)
	}()

	// Initialize theme based on configuration
	app.initTheme()

	// Select the TUI icon set (Nerd Font glyphs vs. plain fallback) based on
	// configuration and the PANDO_NERD_FONTS environment override.
	app.initIcons()

	if cfg := config.Get(); cfg != nil && cfg.Skills.Enabled {
		skillManager, err := newSkillManager(cfg)
		if err != nil {
			return nil, err
		}
		app.SkillManager = skillManager
	}

	// Initialize LSP clients in the background (skipped in headless/ACP mode).
	if !opt.SkipLSP {
		go app.initLSPClients(ctx)
		logging.Debug("LSP clients initialization started")
	}

	// Refresh dynamic models from configured providers in the background
	go app.refreshDynamicModels(ctx)
	agent.ResetMcpToolsCache()

	// Initialize Remembrances service if enabled
	cfg := config.Get()
	if cfg != nil {
		// --- OpenLit Observability Init ---
		{
			shutdownFn, err := observability.Init(cfg.OpenLit, version.Version)
			if err != nil {
				logging.Warn("OpenLit observability init failed", "error", err)
				shutdownFn = func(ctx context.Context) error { return nil }
			}
			app.openlitShutdown = shutdownFn
		}

		// --- Opt-in remote telemetry (Better Stack) lifecycle ---
		// Starts the shipper live when cfg.Telemetry.Enabled and this build
		// carries a token (internal/telemetry.Available()), and subscribes
		// to config.Bus so a later toggle from the TUI/WebUI settings (or a
		// config file edit) starts/stops it without a restart. See
		// internal/app/telemetry.go.
		app.telemetryShutdown = initTelemetry(cfg, opt.StartupMode)

		remembrances, err := rag.NewRemembrancesService(conn, &cfg.Remembrances)
		if err != nil {
			logging.Error("Failed to create remembrances service", "error", err)
		} else {
			app.Remembrances = remembrances
			if remembrances != nil {
				logging.Info("Remembrances service initialized", "startup_mode", opt.StartupMode)
				app.initRemembrancesProjectIndexing(ctx, remembrances, &cfg.Remembrances, opt.StartupMode, opt.SkipStartupIndexing)
				app.initRemembrancesKBSync(ctx, remembrances, &cfg.Remembrances, opt.SkipStartupIndexing)
				app.initKBLinkBackfill(ctx, remembrances)
				app.initKBMemoryReindex(ctx, remembrances, opt.SkipStartupIndexing)
				app.initKBEmbeddingStalenessCheck(ctx, remembrances, &cfg.Remembrances)
				app.initRemembrancesSessionIndexing(ctx, remembrances, &cfg.Remembrances, opt.SkipStartupIndexing)
				app.initSessionHistorySemantic(ctx, remembrances, &cfg.Remembrances, opt.SkipStartupIndexing)

				// Decision-model relevance filter targets, wired after both injection
				// points are built (see startRelevanceFilterWiring).
				var relevance relevanceTargets

				// Initialize context enricher if enabled: searches KB and code index
				// before every user prompt and prepends relevant context.
				if cfg.Remembrances.ContextEnrichmentEnabled {
					enricher := rag.NewContextEnricher(
						remembrances,
						rag.EnricherConfig{
							KBResults:      cfg.Remembrances.ContextEnrichmentKBResults,
							CodeResults:    cfg.Remembrances.ContextEnrichmentCodeResults,
							CodeProject:    cfg.Remembrances.ContextEnrichmentCodeProject,
							EventsResults:  cfg.Remembrances.ContextEnrichmentEventsResults,
							EventsSubject:  cfg.Remembrances.ContextEnrichmentEventsSubject,
							EventsLastDays: cfg.Remembrances.ContextEnrichmentEventsLastDays,
							MinScore:       cfg.Remembrances.ContextEnrichmentMinScore,
							KBMaxChars:     cfg.Remembrances.ContextEnrichmentKBMaxChars,
							CodeMaxChars:   cfg.Remembrances.ContextEnrichmentCodeMaxChars,
							EventsMaxChars: cfg.Remembrances.ContextEnrichmentEventsMaxChars,
							TotalMaxChars:  cfg.Remembrances.ContextEnrichmentTotalMaxChars,
						},
					)

					// Phase 2: optionally replace the heuristic planner with an LLM-based one.
					plannerMode := "heuristic"
					if cfg.Remembrances.ContextEnrichmentUseAgentPlanner {
						primaryProv, primaryErr := agent.CreateAgentProvider(ctx, config.AgentContextEnricher)
						if primaryErr == nil {
							var secondary rag.PlannerProvider
							if cfg.Remembrances.ContextEnrichmentPlannerFallbackToCoder {
								coderProv, coderErr := agent.CreateAgentProvider(ctx, config.AgentCoder)
								if coderErr == nil {
									secondary = &plannerProviderAdapter{p: coderProv}
								} else {
									logging.Debug("context enricher: coder fallback provider unavailable", "error", coderErr)
								}
							}
							promptFn := func(providerName string) string {
								return prompt.ContextEnricherPrompt(models.ModelProvider(providerName))
							}
							llmPlanner := rag.NewLLMPlanner(
								&plannerProviderAdapter{p: primaryProv},
								secondary,
								promptFn,
							)
							enricher.SetPlanner(llmPlanner)
							plannerMode = "llm"
						} else {
							logging.Warn("context enricher: agent planner requested but provider unavailable; falling back to heuristic",
								"error", primaryErr)
						}
					}

					app.ContextEnricher = enricher
					relevance.enricher = enricher

					// Agent-loop enrichment: a separate agent running on the context-enricher
					// model gathers memory, KB and code-index context iteratively. The main
					// agent only receives the resulting context block.
					enrichmentMode := "search"
					if cfg.Remembrances.ContextEnrichmentAgentLoopEnabled {
						loopEnricher := newAgentLoopEnricher(
							app.Sessions,
							app.Messages,
							remembrances,
							app,
							enricher,
							cfg.Remembrances,
						)
						agent.SetContextEnricher(loopEnricher)
						warmEnricher = func() {
							loopEnricher.reset() // a run during start-up may have built it already
							loopEnricher.Warmup()
						}
						enrichmentMode = "agent-loop"
					} else {
						agent.SetContextEnricher(enricher)
					}
					logging.Info("remembrances: context enricher enabled",
						"mode", enrichmentMode,
						"planner", plannerMode,
						"kb_results", cfg.Remembrances.ContextEnrichmentKBResults,
						"code_results", cfg.Remembrances.ContextEnrichmentCodeResults,
						"code_project", cfg.Remembrances.ContextEnrichmentCodeProject,
						"events_results", cfg.Remembrances.ContextEnrichmentEventsResults,
						"events_subject", cfg.Remembrances.ContextEnrichmentEventsSubject,
						"events_last_days", cfg.Remembrances.ContextEnrichmentEventsLastDays,
						"min_score", cfg.Remembrances.ContextEnrichmentMinScore,
					)
				}

				// Memory system — inject stored memories into the system prompt when enabled.
				if cfg.Remembrances.MemoryEnabled && cfg.Remembrances.MemoryContextEnrichmentEnabled && remembrances.KB != nil {
					injector := &memoryInjectorAdapter{
						store: remembrances.KB,
						cfg:   cfg.Remembrances,
					}
					agent.SetMemoryInjector(injector)
					relevance.injector = injector
					logging.Info("remembrances: memory context injection enabled",
						"max_items", cfg.Remembrances.MemoryContextMaxItems,
						"max_chars", cfg.Remembrances.MemoryContextMaxChars,
					)
				}

				if relevance.enricher != nil || relevance.injector != nil {
					startRelevanceFilterWiring(ctx, relevance)
				}

				// Memory GC service — periodically marks expired memories as outdated.
				if cfg.Remembrances.MemoryEnabled && remembrances.KB != nil {
					gcInterval := time.Hour
					if cfg.Remembrances.MemoryGCInterval != "" {
						if d, err := time.ParseDuration(cfg.Remembrances.MemoryGCInterval); err == nil && d > 0 {
							gcInterval = d
						}
					}
					gcSvc := kb.NewMemoryGCService(remembrances.KB, gcInterval)
					gcCtx, gcCancel := context.WithCancel(ctx)
					app.cancelFuncsMutex.Lock()
					app.watcherCancelFuncs = append(app.watcherCancelFuncs, gcCancel)
					app.cancelFuncsMutex.Unlock()
					app.watcherWG.Add(1)
					go func() {
						defer app.watcherWG.Done()
						gcSvc.Start(gcCtx)
					}()
					logging.Info("remembrances: memory GC service started", "interval", gcInterval)
				}
			}
		}
	}

	// Initialize Lua filter manager if enabled
	cfg = config.Get()
	if cfg != nil && cfg.Lua.Enabled && cfg.Lua.ScriptPath != "" {
		luaTimeout := 5 * time.Second
		if cfg.Lua.Timeout != "" {
			if d, err := time.ParseDuration(cfg.Lua.Timeout); err == nil {
				luaTimeout = d
			}
		}
		luaMgr, err := luaengine.NewFilterManager(cfg.Lua.ScriptPath, luaTimeout, cfg.Lua.StrictMode)
		if err != nil {
			logging.Error("Failed to create Lua filter manager", "error", err)
		} else {
			app.LuaManager = luaMgr
			agent.SetLuaManager(luaMgr)
			session.SetLuaManager(luaMgr)
			logging.Info("Lua filter manager initialized", "script", cfg.Lua.ScriptPath)
		}
	}

	// Initialize agent-vcs (replaces legacy snapshot service).
	// When snapshots are enabled, agent-vcs provides a jj-inspired commit chain
	// per session instead of isolated snapshot captures.
	cfg = config.Get()
	if cfg != nil && cfg.Snapshots.Enabled {
		vcsSvc, err := agentvcs.NewService()
		if err != nil {
			logging.Error("Failed to create agent-vcs service", "error", err)
		} else {
			app.AgentVCS = vcsSvc
			session.SetSnapshotCreator(agentvcs.NewAdapter(vcsSvc))
			logging.Info("Agent-VCS service initialized (replaces snapshots)")
		}
	}

	// Initialize Evaluator service (self-improvement loop, disabled by default).
	cfg = config.Get()
	if cfg != nil && cfg.Evaluator.Enabled {
		evalSvc, err := evaluator.New(cfg.Evaluator, q, messages)
		if err != nil {
			logging.Warn("evaluator: failed to initialize, continuing without it", "err", err)
		} else if evalSvc != nil {
			app.Evaluator = evalSvc
			// Wire evaluator into session (triggers EvaluateSession on EndSession).
			session.SetEvaluator(evalSvc)
			// Wire evaluator into prompt builder via adapter (UCB template selection + skill injection).
			prompt.SetGlobalEvaluator(&evaluatorPromptAdapter{svc: evalSvc})
			// Wire ContextTrimmer into agent for pre-session tool filtering (Phase 3).
			// Opt-in only (evaluator.contextTrimmer.enabled, default off): the
			// trimmer adds an LLM call to every new session.
			if !cfg.Evaluator.ContextTrimmer.Enabled {
				logging.Debug("evaluator: context trimmer disabled")
			} else if ct := evalSvc.NewContextTrimmer(); ct != nil {
				agent.SetContextTrimmer(&agentContextTrimmerAdapter{trimmer: ct})
				logging.Info("evaluator: context trimmer initialized")
			}
			logging.Info("evaluator: self-improvement system initialized", "model", cfg.Evaluator.Model)
			// Idle sweeper + startup backfill; they only act while this instance
			// is the IPC leader (or standalone), including after failover.
			// Startup diagnostic: log the doctor summary once, after the first
			// background pass on the primary, so backfill results are included.
			evalSvc.SetFirstPassHook(func(hctx context.Context) {
				rep, err := evalSvc.Diagnose(hctx)
				if err != nil || rep == nil {
					return
				}
				logging.Info("evaluator doctor: " + rep.Summary())
				for _, w := range rep.Warnings {
					logging.Warn("evaluator doctor: " + w)
				}
			})
			bgCtx, bgCancel := context.WithCancel(ctx)
			app.cancelFuncsMutex.Lock()
			app.watcherCancelFuncs = append(app.watcherCancelFuncs, bgCancel)
			app.cancelFuncsMutex.Unlock()
			app.watcherWG.Add(1)
			go func() {
				defer app.watcherWG.Done()
				evalSvc.RunBackground(bgCtx, app.isLeader)
			}()
		}
	}

	// Initialize browser registry if enabled
	cfg = config.Get()
	if cfg != nil && cfg.InternalTools.BrowserEnabled {
		tools.InitBrowserRegistry(&cfg.InternalTools)
		logging.Info("Browser registry initialized")
	}

	// Initialize MCP Gateway. Single activation point: the unified tool
	// discovery subsystem (ToolDiscovery.Enabled) activates the gateway
	// automatically when MCP servers are configured; MCPGateway.Enabled is
	// kept as an explicit override for backward compatibility.
	cfg = config.Get()
	gatewayActive := cfg != nil &&
		(cfg.MCPGateway.Enabled || (cfg.ToolDiscovery.Enabled && len(cfg.MCPServers) > 0))
	if gatewayActive {
		agent.ResetMcpToolsCache()
		favCfg := mcpgateway.FavoriteConfig{
			Threshold:    cfg.MCPGateway.FavoriteThreshold,
			MaxFavorites: cfg.MCPGateway.MaxFavorites,
			WindowDays:   cfg.MCPGateway.FavoriteWindowDays,
			DecayDays:    cfg.MCPGateway.DecayDays,
		}
		gw := mcpgateway.NewGateway(conn, favCfg)
		go func() {
			if err := gw.Initialize(ctx, cfg.MCPServers); err != nil {
				logging.Error("MCP Gateway initialization failed", "error", err)
			}
		}()
		app.MCPGateway = gw
		logging.Info("MCP Gateway initialized")
	}

	// startMesnadaServer starts the embedded HTTP server once extensions loaded.
	var startMesnadaServer func()

	// Initialize Mesnada orchestrator if enabled
	cfg = config.Get()
	if cfg != nil && cfg.Mesnada.Enabled {
		mesnadaCfg := convertMesnadaConfig(cfg)
		// One-shot runs (mesnada pando-cli subagents among them) share the
		// parent's task store: the running tasks there are their siblings'.
		mesnadaCfg.SkipStaleRecovery = opt.SkipStartupIndexing
		// Wire the delegation conclusion enricher's project resolver to the live
		// project registry so a delegated task's project id/name are resolved from
		// its canonical path. Degrades gracefully to filepath.Base when the path is
		// not a registered project. Only consulted when delegation is enabled.
		mesnadaCfg.ProjectResolver = makeProjectResolver(ctx, app.Projects)
		// Wire the anti-hallucination conclusion gate's memory-ref validator to the
		// live KB, so a subagent claiming success while citing a memory key or KB
		// document that was never written is downgraded to "partial". nil when no
		// KB is available → the gate then verifies filesystem artifacts only.
		if app.Remembrances != nil {
			mesnadaCfg.MemoryRefValidator = makeMemoryRefValidator(ctx, app.Remembrances.KB)
			// D2 follow-up: let the parent-facing conclusion rendering show whether
			// each memory_ref exists plus a short title. nil-safe when KB is nil.
			mesnadaCfg.MemoryLookup = makeMemoryLookup(ctx, app.Remembrances.KB)
		}
		// Wire warm-target routing (Phase 7.3): a delegated task whose project is
		// known is run inside an already-running per-project ACP instance instead of
		// cold-spawning a CLI. nil when ReuseWarmInstances is off → cold path always.
		mesnadaCfg.WarmTargetResolver = makeWarmTargetResolver(app.ProjectManager, cfg)
		// Wire IPC delegation re-attach recovery (item A2): after a parent restart,
		// recover the result of an interrupted delegation that was running in a
		// surviving IPC peer (external editor instance or manager-owned web child)
		// instead of failing it.
		if app.ProjectManager != nil && cfg.Mesnada.Delegation.ReuseWarmInstances {
			mesnadaCfg.ExternalDelegationRecoverer = makeExternalDelegationRecoverer(app.ProjectManager)
		}
		// Wire project-reference resolution (item B1): lets the spawn tool target a
		// registered project by id/name/path so its delegated task is routed to that
		// project's warm instance. nil when no project service is available.
		mesnadaCfg.ProjectRefResolver = makeProjectRefResolver(app.Projects)
		// Idle auto-GC (item C1): stop router-auto-started warm instances that go
		// idle, so they don't leak. Gated on warm reuse being enabled and a
		// positive WarmInstanceIdleTimeout; "0"/empty leaves warm instances to
		// persist until stopped from the Projects panel.
		if app.ProjectManager != nil && cfg.Mesnada.Delegation.ReuseWarmInstances {
			if idle, derr := time.ParseDuration(cfg.Mesnada.Delegation.WarmInstanceIdleTimeout); derr == nil && idle > 0 {
				app.ProjectManager.StartIdleGC(idle)
				logging.Info("delegation warm-instance idle auto-GC enabled", "idle_timeout", idle.String())
			}
		}
		orch, err := mesnadaOrch.New(mesnadaCfg)
		if err != nil {
			logging.Error("Failed to create mesnada orchestrator", "error", err)
		} else {
			app.MesnadaOrchestrator = orch
			agent.RegisterSubagentLister(agent.SubagentListerFromOrchestrator(orch))
			app.CronService = cronjob.NewService(orch, cfg.WorkingDir, nil)
			if err := app.CronService.Start(ctx, cfg.CronJobs); err != nil {
				logging.Error("Failed to start cronjob service", "error", err)
			}

			// Initialize ACP handler if ACP server is enabled
			var acpHandler *mesnadaServer.ACPHandler
			if mesnadaCfg.AppConfig != nil && mesnadaCfg.AppConfig.ACP.Server.Enabled {
				// Build ACP agent adapters so PandoACPAgent can use the live app services
				// without causing import cycles (the ACP package defines narrow interfaces).
				agentAdapter := &appACPAgentAdapter{
					svc:         app.CoderAgent,
					goalRunner:  agent.NewGoalRunner(app.CoderAgent, app.DBQuerier),
					permissions: app.Permissions,
				}
				sessionAdapter := &appACPSessionAdapter{svc: app.Sessions, msgSvc: app.Messages, q: app.DBQuerier}
				permAdapter := &appACPPermissionAdapter{svc: app.Permissions}

				cwd, _ := os.Getwd()
				acpAgent := mesnadaACP.NewPandoACPAgent(
					version.Version,
					cwd,
					nil,
					agentAdapter,
					sessionAdapter,
					permAdapter,
				)
				acpAgent.SetDBCompactor(app.ACPDBCompactor())
				// Stream runs resumed after delegated tasks to this server's clients.
				app.acpResumeUnregister = RegisterACPResumeHandler(app.ResumeHandlers, acpAgent)

				// Parse session timeout
				sessionTimeout := 30 * time.Minute
				if mesnadaCfg.AppConfig.ACP.Server.SessionTimeout != "" {
					if timeout, err := time.ParseDuration(mesnadaCfg.AppConfig.ACP.Server.SessionTimeout); err == nil {
						sessionTimeout = timeout
					}
				}

				// Create HTTP transport with configuration
				transportCfg := mesnadaACP.HTTPTransportConfig{
					MaxSessions:  mesnadaCfg.AppConfig.ACP.Server.MaxSessions,
					IdleTimeout:  sessionTimeout,
					EventBufSize: 100,
				}
				transport := mesnadaACP.NewHTTPTransport(acpAgent, nil, transportCfg)

				// Create ACP handler
				acpHandler = mesnadaServer.NewACPHandler(mesnadaServer.ACPHandlerConfig{
					Agent:     acpAgent,
					Logger:    nil,
					Transport: transport,
				})

				logging.Info("ACP server enabled", "host", mesnadaCfg.AppConfig.ACP.Server.Host, "port", mesnadaCfg.AppConfig.ACP.Server.Port)
			}

			if !opt.SkipMesnadaServer {
				// Find a free port for the mesnada server; fall back if preferred is busy.
				// An empty host, which saved configuration files carry, would listen on
				// every network interface, and this listener has no token.
				mesnadaHost := strings.TrimSpace(cfg.Mesnada.Server.Host)
				if mesnadaHost == "" {
					mesnadaHost = "127.0.0.1"
				}
				mesnadaPort := findFreePort(mesnadaHost, cfg.Mesnada.Server.Port)
				if mesnadaPort != cfg.Mesnada.Server.Port {
					logging.Warn("Mesnada preferred port unavailable, using alternative",
						"preferred", cfg.Mesnada.Server.Port, "actual", mesnadaPort)
					cfg.Mesnada.Server.Port = mesnadaPort
					if mesnadaCfg.AppConfig != nil {
						mesnadaCfg.AppConfig.Server.Port = mesnadaPort
					}
				}
				addr := fmt.Sprintf("%s:%d", mesnadaHost, mesnadaPort)
				srv := mesnadaServer.New(mesnadaServer.Config{
					Addr:         addr,
					Orchestrator: orch,
					Version:      version.Version,
					UseStdio:     false,
					AppConfig:    mesnadaCfg.AppConfig,
					ACPHandler:   acpHandler,
					Remembrances: app.Remembrances,
					ToolPolicy:   agent.ApplyExtensionPolicy,
				})
				app.MesnadaServer = srv

				// It serves tools, so it waits for the extensions whose policy
				// decides about them.
				startMesnadaServer = func() {
					go func() {
						if err := srv.Start(); err != nil && !errors.Is(err, http.ErrServerClosed) {
							logging.Error("Mesnada server error", "error", err)
						}
					}()
					logging.Info("Mesnada orchestrator started", "addr", addr)
				}
				logging.Debug("Mesnada orchestrator created", "addr", addr)
			} else {
				logging.Info("Mesnada orchestrator initialized without embedded HTTP server")
			}
		}
	}

	// Design Studio: the process-wide provider owns the shared headless browser
	// and hands the design_* tools a session-bound service. Wired before the
	// agent is built so the first tool call already resolves it.
	if designProvider, derr := design.NewProvider(conn); derr != nil {
		logging.Warn("Design Studio unavailable", "error", derr)
	} else {
		// The knowledge base mirrors extracted design systems so brand
		// knowledge is searchable from other projects. Optional: a process
		// without remembrances still designs, it just does not publish.
		if app.Remembrances != nil && app.Remembrances.KB != nil {
			designProvider.SetMirror(app.Remembrances.KB)
		}
		design.SetDefaultProvider(designProvider)
		logging.Debug("Design Studio provider wired")
	}

	// Load the remaining compiled-in extensions before the agent exists: its
	// tool set is built once, and a run started by anything below (the session
	// scheduler, a delegation that finished) must already be under their policy.
	// A broken extension is reported but never prevents startup. The manager
	// continues the configuration phase's, reconfigured from the overlaid
	// configuration, so a pushed Extensions.Entries or Disabled decides what
	// loads here (CORE-20).
	app.Extensions = extensions.Load(ctx, extensions.Options{Config: config.Get(), Manager: configPhase})
	agent.SetExtensionManager(app.Extensions)
	// Outgoing provider requests may be decorated per call. Setting nil is the
	// same as never setting one, so this is unconditional.
	provider.SetRequestDecorator(extensions.ProviderRequestDecorator(app.Extensions))
	// A start-up gate closes runs and model calls until its extension reports
	// ready. Without a gate the check is a single atomic load.
	agent.SetGate(extensions.GateCheck)
	provider.SetGate(extensions.GateCheck)
	if startMesnadaServer != nil {
		startMesnadaServer()
	}

	var err error
	app.CoderAgent, err = agent.NewAgent(
		config.AgentCoder,
		app.Sessions,
		app.Messages,
		agent.CoderAgentToolsWithMesnada(
			app.MesnadaOrchestrator,
			app.Remembrances,
			app.MCPGateway,
			app.Permissions,
			app.History,
			app,
			app.UserInput,
			app.Sessions,
		),
		app.SkillManager,
	)
	if err != nil {
		logging.Error("Failed to create coder agent", err)
		// What was started above must stop before the policy it runs under goes.
		if app.MesnadaServer != nil {
			stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = app.MesnadaServer.Shutdown(stopCtx)
			cancel()
		}
		if app.MesnadaOrchestrator != nil {
			_ = app.MesnadaOrchestrator.Shutdown()
		}
		agent.SetExtensionManager(nil)
		app.Extensions.Cleanup()
		return nil, err
	}
	// Wire Lua manager into agent for lifecycle hooks
	if app.LuaManager != nil {
		app.CoderAgent.SetLuaManager(app.LuaManager)
	}
	logging.Debug("Coder agent created", "model", app.CoderAgent.Model().ID)
	app.coderToolsBuilder = func() []tools.BaseTool {
		return agent.CoderAgentToolsWithMesnada(
			app.MesnadaOrchestrator,
			app.Remembrances,
			app.MCPGateway,
			app.Permissions,
			app.History,
			app,
			app.UserInput,
			app.Sessions,
		)
	}

	// Delegation supervisor: re-enters the parent loop when a delegated subagent
	// completes — Case A (inject into a still-running loop) and/or Case B (resurrect
	// an idle loop). Default-off — only started when Enabled and at least one
	// re-entry mode is set, otherwise it never subscribes (no overhead).
	if app.MesnadaOrchestrator != nil && app.CoderAgent != nil {
		delCfg := config.Get().Mesnada.Delegation
		if delCfg.Enabled && (delCfg.InjectIntoLiveLoop || delCfg.ResurrectIdleLoop) {
			resurrectionTimeout := 10 * time.Minute
			if delCfg.ResurrectionTimeout != "" {
				if d, perr := time.ParseDuration(delCfg.ResurrectionTimeout); perr == nil && d > 0 {
					resurrectionTimeout = d
				} else if perr != nil {
					logging.Warn("Delegation: invalid resurrectionTimeout, using default 10m",
						"value", delCfg.ResurrectionTimeout, "error", perr)
				}
			}
			app.delegationSupervisor = newDelegationSupervisor(
				app.MesnadaOrchestrator,
				app.CoderAgent,
				delegationSupervisorOptions{
					Enabled:             delCfg.Enabled,
					InjectIntoLiveLoop:  delCfg.InjectIntoLiveLoop,
					ResurrectIdleLoop:   delCfg.ResurrectIdleLoop,
					MaxResurrections:    delCfg.MaxResurrections,
					MaxDepth:            delCfg.EffectiveMaxDepth(),
					ResurrectionTimeout: resurrectionTimeout,
				},
			)
			app.delegationSupervisor.resumers = app.ResumeHandlers
			app.delegationSupervisor.Start(ctx)
		}
	}

	// Session-scoped scheduler (cron_create, schedule_wakeup, /loop).
	app.startSessionCron(ctx)

	// Initialize the global persona manager with built-in personas, then overlay
	// any user-defined personas from the configured path. This is always done so
	// that built-in personas are available even without auto-selection configured.
	// The same function reloads the manager when the persona path changes (it is
	// called on config changes and before every auto-selection), so a new path
	// needs no restart.
	reloadPersonas, reloadPersonasNow := newPersonaManagerLoader()
	reloadPersonasNow()
	agent.SetPersonaManagerRefresher(reloadPersonas)

	// Automatic persona selection is read live from the configuration on every
	// prompt (personaAutoSelect.enabled, the persona-selector agent's
	// useDecisionModel and model, modelAutoMode.router), so the selector is
	// always installed; it builds its LLM provider lazily and rebuilds it when
	// the agent's model or the provider accounts change.
	agent.SetPersonaSelector(agent.NewLazyPersonaSelector())
	go func() {
		ch := make(chan config.ConfigChangeEvent, 16)
		config.Bus.Subscribe(ch)
		defer config.Bus.Unsubscribe(ch)
		for {
			select {
			case <-ctx.Done():
				return
			case <-ch:
				reloadPersonasNow()
			}
		}
	}()

	// Restore the persisted persona (project config > global config), falling
	// back to "assistant" when nothing was saved or the saved persona no longer
	// exists. An explicit saved "Auto" choice stays empty.
	if agent.GetActivePersona() == "" {
		want := config.EffectiveActivePersona()
		if want != "" {
			if err := agent.SetActivePersona(want); err != nil {
				logging.Warn("Saved active persona unavailable, using default", "persona", want, "error", err)
				want = config.DefaultPersona
				_ = agent.SetActivePersona(want)
			}
		}
	}

	// Started last, so that an extension's background work finds a fully built
	// app.
	if err := app.Extensions.Start(ctx); err != nil {
		logging.Warn("Some extensions failed to start", "error", err)
	}
	// Starting may change what an extension contributes or filters.
	if extensions.HasToolCapability(app.Extensions) {
		app.RefreshAgentTools()
	}
	// Warm start: build the enrichment agent and its provider in the background so
	// the first prompt of a session does not pay for it. Its tools are built once,
	// so it waits for the extensions that decide them.
	if warmEnricher != nil {
		go warmEnricher()
	}
	// Slash commands are resolved through internal/commands by every surface
	// (ACP, WebUI, TUI, completions), so the manager is wired there too.
	commands.SetExtensionManager(app.Extensions)
	// Identity is resolved through the manager on every use, so it is wired
	// before the consumers that read it.
	app.Identity = extensions.IdentityResolver(app.Extensions)
	// The settings surfaces read the UI policy through the app, the same way
	// they read the identity. Load already installed it process-wide, so this
	// is the same value the HTTP surface and the write path see.
	app.UIPolicy = extensions.CurrentUIPolicy
	// Skill catalogue requests and installations (CORE-9). Nil is "no hook".
	skillcatalog.SetRequestDecorator(extensions.SkillCatalogDecorator(app.Extensions))
	skillcatalog.SetInstallPolicy(extensions.SkillInstallPolicy(app.Extensions))
	// Mode providers feed the chat surfaces' mode picker and the Mode field of
	// the decorated requests.
	extensions.RegisterModes(app.Extensions)
	app.startExtensionEventFanout(ctx)
	app.startExtensionMemoryHooks(config.Get())
	// CORE-21: every subsystem that reads start-up settings is built. From here
	// on, an overlay that changes one is announced as needing a restart.
	config.MarkStartupComplete()
	app.startSessionPersonaCleanup(ctx)
	// Last: the peer may refresh the agent's tools once registered.
	app.startAgentdPeer(ctx, opt)

	logging.Debug("App created", "workingDir", config.WorkingDirectory())
	return app, nil
}

func convertMesnadaConfig(cfg *config.Config) mesnadaOrch.Config {
	appCfg := convertToMesnadaAppConfig(cfg)

	orchCfg := mesnadaOrch.Config{
		StorePath:        appCfg.Orchestrator.StorePath,
		StoreKey:         config.UserKey(),
		LogDir:           appCfg.Orchestrator.LogDir,
		MaxParallel:      appCfg.Orchestrator.MaxParallel,
		DefaultMCPConfig: appCfg.Orchestrator.DefaultMCPConfig,
		DefaultEngine:    appCfg.Orchestrator.DefaultEngine,
		PersonaPath:      appCfg.Orchestrator.PersonaPath,
		AppConfig:        appCfg,
		ModelResolver:    makePandoModelResolver(config.Get),
	}

	// Populate MCP servers from the pando application config so the orchestrator
	// can forward them dynamically to subagents at spawn time.
	if cfg != nil {
		orchCfg.MCPServers = convertPandoMCPServers(cfg.MCPServers)
		// Gateway re-export stays opt-in via GatewayExpose; it now works no
		// matter which trigger activated the gateway (MCPGateway.Enabled or
		// the unified tool discovery subsystem).
		gatewayActive := cfg.MCPGateway.Enabled || (cfg.ToolDiscovery.Enabled && len(cfg.MCPServers) > 0)
		orchCfg.GatewayExposeEnabled = gatewayActive && cfg.MCPServer.GatewayExpose.Enabled
		// Delegation conclusion protocol options (default-off).
		orchCfg.Delegation = mesnadaOrch.DelegationConfig{
			Enabled:            cfg.Mesnada.Delegation.Enabled,
			SynthesizeFallback: cfg.Mesnada.Delegation.SynthesizeFallback,
			ReuseWarmInstances: cfg.Mesnada.Delegation.ReuseWarmInstances,
			// Integrity gate + anti-thrash breaker (both ON unless disabled).
			ConclusionGateDisabled: cfg.Mesnada.Delegation.ConclusionGateDisabled,
			BreakerDisabled:        cfg.Mesnada.Delegation.BreakerDisabled,
			MaxTaskRetries:         cfg.Mesnada.Delegation.MaxTaskRetries,
			RateLimitCooldown:      parseDelegationDuration(cfg.Mesnada.Delegation.RateLimitCooldown, "rateLimitCooldown"),
			RecentSuccessWindow:    parseDelegationDuration(cfg.Mesnada.Delegation.RecentSuccessWindow, "recentSuccessWindow"),
			// Durable event log (ON unless disabled).
			EventLogDisabled:   cfg.Mesnada.Delegation.EventLogDisabled,
			EventLogMaxEntries: cfg.Mesnada.Delegation.EventLogMaxEntries,
			// Blackboard GC bounds (ON with documented defaults).
			BlackboardMaxEntriesPerSwarm: cfg.Mesnada.Delegation.BlackboardMaxEntriesPerSwarm,
			BlackboardTTL:                parseDelegationDuration(cfg.Mesnada.Delegation.BlackboardTTL, "blackboardTtl"),
		}
		// Claim-lease dispatcher: concurrency caps plus the reclaim/drain tick.
		orchCfg.MaxPerEngine = cfg.Mesnada.Orchestrator.MaxPerEngine
		orchCfg.ClaimTTL = parseDelegationDuration(cfg.Mesnada.Orchestrator.ClaimTTL, "claimTtl")
		orchCfg.DispatchInterval = parseDelegationDuration(cfg.Mesnada.Orchestrator.DispatchInterval, "dispatchInterval")
	}

	return orchCfg
}

// makeMemoryRefValidator returns a validator that resolves a conclusion's
// memory_ref against the knowledge base, trying it first as a memory key and
// then as a KB document path. It is deliberately fail-OPEN: any store error (or
// a nil store) reports the ref as present, so the conclusion gate only ever
// downgrades on evidence it positively disproved.
func makeMemoryRefValidator(ctx context.Context, store *kb.KBStore) conclusion.MemoryRefValidator {
	if store == nil {
		return nil
	}
	return func(ref string) bool {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			return true
		}
		doc, err := store.GetMemoryByKey(ctx, ref)
		if err != nil {
			return true
		}
		if doc != nil {
			return true
		}
		doc, err = store.GetDocument(ctx, ref)
		if err != nil {
			return true
		}
		return doc != nil
	}
}

// memoryLookupTimeout bounds a single memory_ref lookup so rendering a
// conclusion never stalls on a slow or locked KB.
const memoryLookupTimeout = 2 * time.Second

// makeMemoryLookup returns a conclusion.MemoryLookup backed by the knowledge
// base: the ref is tried first as a memory key, then as a KB document path.
// Store errors are reported as errors (rendered "unresolved" by the
// resolver); a nil store yields a nil lookup (plain memory_refs rendering).
func makeMemoryLookup(ctx context.Context, store *kb.KBStore) conclusion.MemoryLookup {
	if store == nil {
		return nil
	}
	return func(ref string) (string, bool, error) {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			return "", false, nil
		}
		lookupCtx, cancel := context.WithTimeout(ctx, memoryLookupTimeout)
		defer cancel()
		doc, err := store.GetMemoryByKey(lookupCtx, ref)
		if err != nil {
			return "", false, err
		}
		if doc == nil {
			doc, err = store.GetDocument(lookupCtx, ref)
			if err != nil {
				return "", false, err
			}
		}
		if doc == nil {
			return "", false, nil
		}
		return doc.Content, true, nil
	}
}

// parseDelegationDuration parses a delegation duration string, returning 0 (the
// orchestrator's "use the package default" value) for a blank or malformed
// value. A bad duration is logged once rather than failing startup: the breaker
// falls back to its documented default instead of taking the app down.
func parseDelegationDuration(value, field string) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	dur, err := time.ParseDuration(value)
	if err != nil {
		logging.Warn("invalid mesnada delegation duration, using default", "field", field, "value", value, "error", err)
		return 0
	}
	return dur
}

// convertPandoMCPServers converts the pando MCPServers map into a slice of
// PandoMCPServerEntry values understood by the mesnada agent package.
func convertPandoMCPServers(servers map[string]config.MCPServer) []mesnadaAgent.PandoMCPServerEntry {
	if len(servers) == 0 {
		return nil
	}
	entries := make([]mesnadaAgent.PandoMCPServerEntry, 0, len(servers))
	for name, srv := range servers {
		resolved, err := config.ResolveMCPServerSecrets(srv)
		if err != nil {
			logging.Warn("failed to resolve MCP server secrets for subagent forwarding", "server", name, "error", err)
			resolved = srv
		}
		entries = append(entries, mesnadaAgent.PandoMCPServerEntry{
			Name:    name,
			Command: resolved.Command,
			Args:    resolved.Args,
			Env:     resolved.Env,
			Type:    string(resolved.Type),
			URL:     resolved.URL,
			Headers: resolved.Headers,
		})
	}
	return entries
}

// makeProjectResolver returns a conclusion.ProjectResolver backed by the project
// registry. Given a canonical project path it looks up the registered project and
// returns its id + display name. On any miss/error it returns empty strings so the
// enricher degrades gracefully to filepath.Base. Returns nil when no project
// service is available.
func makeProjectResolver(ctx context.Context, svc project.Service) conclusion.ProjectResolver {
	if svc == nil {
		return nil
	}
	return func(canonicalPath string) (string, string) {
		if canonicalPath == "" {
			return "", ""
		}
		p, err := svc.GetByPath(ctx, canonicalPath)
		if err != nil || p == nil {
			return "", ""
		}
		return p.ID, p.Name
	}
}

// projectRefResolverAdapter implements orchestrator.ProjectRefResolver over the
// project registry. It resolves a free-form reference (item B1) to a registered
// project by, in order: exact registry id, canonical directory path, then
// case-insensitive exact display name. Registry calls use the caller's ctx.
type projectRefResolverAdapter struct {
	svc project.Service
}

func (a projectRefResolverAdapter) ResolveProjectRef(ctx context.Context, ref string) (mesnadaOrch.ProjectRef, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" || a.svc == nil {
		return mesnadaOrch.ProjectRef{}, false
	}
	// 1) Exact registry id.
	if p, err := a.svc.Get(ctx, ref); err == nil && p != nil {
		return mesnadaOrch.ProjectRef{ID: p.ID, Name: p.Name, Path: p.Path}, true
	}
	// 2) Canonical directory path.
	if canonical := config.CanonicalProjectPath(ref); canonical != "" {
		if p, err := a.svc.GetByPath(ctx, canonical); err == nil && p != nil {
			return mesnadaOrch.ProjectRef{ID: p.ID, Name: p.Name, Path: p.Path}, true
		}
	}
	// 3) Case-insensitive exact display name (newest first on ambiguity).
	if list, err := a.svc.List(ctx); err == nil {
		for i := range list {
			if strings.EqualFold(strings.TrimSpace(list[i].Name), ref) {
				return mesnadaOrch.ProjectRef{ID: list[i].ID, Name: list[i].Name, Path: list[i].Path}, true
			}
		}
	}
	return mesnadaOrch.ProjectRef{}, false
}

func (a projectRefResolverAdapter) ListProjectRefs(ctx context.Context) []mesnadaOrch.ProjectRef {
	if a.svc == nil {
		return nil
	}
	list, err := a.svc.List(ctx)
	if err != nil {
		return nil
	}
	refs := make([]mesnadaOrch.ProjectRef, 0, len(list))
	for i := range list {
		refs = append(refs, mesnadaOrch.ProjectRef{ID: list[i].ID, Name: list[i].Name, Path: list[i].Path})
	}
	return refs
}

// makeProjectRefResolver returns an orchestrator.ProjectRefResolver backed by the
// project registry (item B1), or nil when no project service is available so the
// spawn tool's "project" argument is reported as unsupported.
func makeProjectRefResolver(svc project.Service) mesnadaOrch.ProjectRefResolver {
	if svc == nil {
		return nil
	}
	return projectRefResolverAdapter{svc: svc}
}

// warmTargetResolverFunc adapts a plain function to the orchestrator's
// WarmTargetResolver interface.
type warmTargetResolverFunc func(ctx context.Context, projectID, projectPath, promptText, correlationID string) (*mesnadaOrch.WarmRunResult, error)

func (f warmTargetResolverFunc) RunWarm(ctx context.Context, projectID, projectPath, promptText, correlationID string) (*mesnadaOrch.WarmRunResult, error) {
	return f(ctx, projectID, projectPath, promptText, correlationID)
}

// makeWarmTargetResolver bridges the orchestrator's WarmTargetResolver to the
// project Manager's warm-delegation path (Phase 7.3). It returns nil when warm
// reuse is disabled or no project manager is available, so the orchestrator keeps
// cold-spawning every delegated task. Project-level sentinels that mean "this
// project cannot be served warm" are mapped to orchestrator.ErrNoWarmTarget so
// the orchestrator falls back to the cold path; any other error is a genuine
// warm-run failure surfaced to the (terminal) task.
func makeWarmTargetResolver(mgr *project.Manager, cfg *config.Config) mesnadaOrch.WarmTargetResolver {
	if mgr == nil || cfg == nil || !cfg.Mesnada.Delegation.ReuseWarmInstances {
		return nil
	}
	autoStart := cfg.Mesnada.Delegation.AutoStartWarmInstance
	maxConcurrent := cfg.Mesnada.Delegation.MaxConcurrent
	queueDepth := cfg.Mesnada.Delegation.WarmQueueDepth
	// AllowExternalWarmTargets opts the caller into routing a delegated task whose
	// project is served by an external (editor-launched) instance to that peer over
	// the IPC bus (B3) instead of cold-spawning a CLI. Default OFF.
	allowExternal := cfg.Mesnada.Delegation.AllowExternalWarmTargets

	return warmTargetResolverFunc(func(ctx context.Context, projectID, projectPath, promptText, correlationID string) (*mesnadaOrch.WarmRunResult, error) {
		res, err := mgr.WarmDelegate(ctx, projectID, projectPath, promptText, autoStart, maxConcurrent, queueDepth, allowExternal, correlationID)
		if err != nil {
			// Map the cap-reached sentinel to the orchestrator's cap-specific
			// fallback error so it is counted separately in delegation metrics (E1);
			// every other cold-fallback reason maps to the generic ErrNoWarmTarget.
			if errors.Is(err, project.ErrWarmCapReached) {
				return nil, mesnadaOrch.ErrWarmCapReached
			}
			if isWarmColdFallback(err) {
				return nil, mesnadaOrch.ErrNoWarmTarget
			}
			return nil, err
		}
		return &mesnadaOrch.WarmRunResult{
			ChildSessionID: res.ChildSessionID,
			Output:         res.Output,
			StopReason:     res.StopReason,
			External:       res.External,
			Web:            res.Web,
			Model:          res.Model,
			Persona:        res.Persona,
		}, nil
	})
}

// externalDelegationRecovererFunc adapts a plain function to the orchestrator's
// ExternalDelegationRecoverer interface.
type externalDelegationRecovererFunc func(ctx context.Context, projectID, projectPath, correlationID string) (*mesnadaOrch.WarmRunResult, mesnadaOrch.ExternalRecoveryState, error)

func (f externalDelegationRecovererFunc) RecoverExternalDelegation(ctx context.Context, projectID, projectPath, correlationID string) (*mesnadaOrch.WarmRunResult, mesnadaOrch.ExternalRecoveryState, error) {
	return f(ctx, projectID, projectPath, correlationID)
}

// makeExternalDelegationRecoverer bridges the orchestrator's recovery interface to
// the project Manager's external re-attach query (A2). It maps the project layer's
// protocol-string state onto the orchestrator's ExternalRecoveryState enum and a
// project.DelegateResult onto a WarmRunResult, so the orchestrator stays free of an
// internal/project import (same pattern as makeWarmTargetResolver). A non-nil error
// (unreachable / declined peer) maps to RecoveryUnknown so the task is marked failed
// — the pre-A2 outcome.
func makeExternalDelegationRecoverer(mgr *project.Manager) mesnadaOrch.ExternalDelegationRecoverer {
	if mgr == nil {
		return nil
	}
	return externalDelegationRecovererFunc(func(ctx context.Context, projectID, projectPath, correlationID string) (*mesnadaOrch.WarmRunResult, mesnadaOrch.ExternalRecoveryState, error) {
		res, state, err := mgr.RecoverExternalDelegation(ctx, projectID, projectPath, correlationID)
		if err != nil {
			return nil, mesnadaOrch.RecoveryUnknown, err
		}
		switch state {
		case protocol.DelegationStateCompleted:
			var wr *mesnadaOrch.WarmRunResult
			if res != nil {
				wr = &mesnadaOrch.WarmRunResult{
					ChildSessionID: res.ChildSessionID,
					Output:         res.Output,
					StopReason:     res.StopReason,
					External:       res.External,
					Web:            res.Web,
					Model:          res.Model,
					Persona:        res.Persona,
				}
			}
			return wr, mesnadaOrch.RecoveryCompleted, nil
		case protocol.DelegationStateRunning:
			return nil, mesnadaOrch.RecoveryRunning, nil
		default:
			return nil, mesnadaOrch.RecoveryUnknown, nil
		}
	})
}

// isWarmColdFallback reports whether a WarmDelegate error means "no warm target;
// take the cold path" rather than a genuine run failure.
func isWarmColdFallback(err error) bool {
	return errors.Is(err, project.ErrInstanceNotRunning) ||
		errors.Is(err, project.ErrExternalInstance) ||
		errors.Is(err, project.ErrWebInstanceRunning) ||
		// The project is served by this very process: warm routing refuses to
		// delegate to itself, so the task cold-spawns its own subagent.
		errors.Is(err, project.ErrSelfInstance) ||
		errors.Is(err, project.ErrProjectNeedsInit) ||
		errors.Is(err, project.ErrProjectNotRegistered) ||
		errors.Is(err, project.ErrWarmCapReached) ||
		// External (editor-launched) peer that is unreachable or has not opted in
		// to accept delegations: take the cold path rather than fail the task (B3).
		errors.Is(err, project.ErrExternalUnreachable) ||
		errors.Is(err, project.ErrExternalDelegationRefused)
}

// makePandoModelResolver returns a function that converts a model ID (possibly
// empty or shorthand) into the full "provider.model" string expected by pando's
// -m flag when spawning CLI subagents.
//
// Resolution rules:
//  1. If modelID is non-empty and already contains "." or "/", return as-is.
//  2. If modelID is non-empty and exists in SupportedModels(), return the canonical ID
//     (which already encodes the provider as a prefix, e.g. "anthropic.claude-sonnet-4-6").
//  3. If modelID is non-empty but unknown, prepend the provider of the currently
//     active AgentCoder model so that the pando CLI can look it up correctly.
//  4. If modelID is empty, return the currently active AgentCoder model ID.
func makePandoModelResolver(current func() *config.Config) func(string) string {
	return func(modelID string) string {
		// Determine the currently active model for the coder agent.
		activeModel := ""
		if cfg := current(); cfg != nil {
			if coderAgent, ok := cfg.Agents[config.AgentCoder]; ok && coderAgent.Model != "" {
				activeModel = string(coderAgent.Model)
			}
		}

		if modelID == "" {
			// No model requested – use whatever pando itself is configured to use.
			return activeModel
		}

		// If the ID already encodes a provider (contains "." or "/"), use it directly.
		if strings.ContainsAny(modelID, "./") {
			return modelID
		}

		// Try to normalize via the models registry (handles shorthands like "sonnet").
		normalized := models.NormalizeModelID(modelID)
		if _, ok := models.SupportedModels()[normalized]; ok {
			return string(normalized)
		}

		// Unknown model ID – prepend the provider from the active model so the
		// pando CLI can resolve it against the configured provider.
		if activeModel != "" {
			sepIdx := strings.IndexAny(activeModel, "./")
			if sepIdx > 0 {
				provider := activeModel[:sepIdx]
				return provider + "." + modelID
			}
		}

		return modelID
	}
}

func convertToMesnadaAppConfig(cfg *config.Config) *mesnadaConfig.Config {
	mesnadaCfg := mesnadaConfig.DefaultConfig()
	if cfg == nil {
		return mesnadaCfg
	}

	mesnadaCfg.Server.Host = cfg.Mesnada.Server.Host
	mesnadaCfg.Server.Port = cfg.Mesnada.Server.Port

	if storePath := expandMesnadaPath(cfg.Mesnada.Orchestrator.StorePath); storePath != "" {
		mesnadaCfg.Orchestrator.StorePath = storePath
	}
	if logDir := expandMesnadaPath(cfg.Mesnada.Orchestrator.LogDir); logDir != "" {
		mesnadaCfg.Orchestrator.LogDir = logDir
	}
	if cfg.Mesnada.Orchestrator.MaxParallel > 0 {
		mesnadaCfg.Orchestrator.MaxParallel = cfg.Mesnada.Orchestrator.MaxParallel
	}
	if cfg.Mesnada.Orchestrator.DefaultEngine != "" {
		mesnadaCfg.Orchestrator.DefaultEngine = cfg.Mesnada.Orchestrator.DefaultEngine
	}
	if defaultMCPConfig := expandMesnadaMCPConfig(cfg.Mesnada.Orchestrator.DefaultMCPConfig); defaultMCPConfig != "" {
		mesnadaCfg.Orchestrator.DefaultMCPConfig = defaultMCPConfig
	}
	if personaPath := expandMesnadaPath(cfg.Mesnada.Orchestrator.PersonaPath); personaPath != "" {
		mesnadaCfg.Orchestrator.PersonaPath = personaPath
	}
	if enginesDir := expandMesnadaPath(cfg.Mesnada.Orchestrator.EnginesDir); enginesDir != "" {
		mesnadaCfg.Orchestrator.EnginesDir = enginesDir
	}
	if !config.ProjectEnginesTrusted(cfg) {
		mesnadaCfg.Orchestrator.EnginesDir = filepath.Join(filepath.Dir(mesnadaConfig.DefaultConfig().Orchestrator.LogDir), "engines")
	}

	mesnadaCfg.ACP.Enabled = cfg.Mesnada.ACP.Enabled
	mesnadaCfg.ACP.DefaultAgent = cfg.Mesnada.ACP.DefaultAgent
	mesnadaCfg.ACP.AutoPermission = cfg.Mesnada.ACP.AutoPermission

	// ACP Server configuration
	mesnadaCfg.ACP.Server.Enabled = cfg.Mesnada.ACP.Server.Enabled
	if cfg.Mesnada.ACP.Server.Host != "" {
		mesnadaCfg.ACP.Server.Host = cfg.Mesnada.ACP.Server.Host
	} else if mesnadaCfg.ACP.Server.Enabled {
		mesnadaCfg.ACP.Server.Host = "0.0.0.0"
	}
	if cfg.Mesnada.ACP.Server.Port > 0 {
		mesnadaCfg.ACP.Server.Port = cfg.Mesnada.ACP.Server.Port
	} else if mesnadaCfg.ACP.Server.Enabled {
		mesnadaCfg.ACP.Server.Port = 8766
	}
	if cfg.Mesnada.ACP.Server.MaxSessions > 0 {
		mesnadaCfg.ACP.Server.MaxSessions = cfg.Mesnada.ACP.Server.MaxSessions
	} else if mesnadaCfg.ACP.Server.Enabled {
		mesnadaCfg.ACP.Server.MaxSessions = 100
	}
	if cfg.Mesnada.ACP.Server.SessionTimeout != "" {
		mesnadaCfg.ACP.Server.SessionTimeout = cfg.Mesnada.ACP.Server.SessionTimeout
	} else if mesnadaCfg.ACP.Server.Enabled {
		mesnadaCfg.ACP.Server.SessionTimeout = "30m"
	}
	if len(cfg.Mesnada.ACP.Server.Transports) > 0 {
		mesnadaCfg.ACP.Server.Transports = cfg.Mesnada.ACP.Server.Transports
	} else if mesnadaCfg.ACP.Server.Enabled {
		mesnadaCfg.ACP.Server.Transports = []string{"http"}
	}
	mesnadaCfg.ACP.Server.RequireAuth = cfg.Mesnada.ACP.Server.RequireAuth

	return mesnadaCfg
}

// newPersonaManagerLoader returns functions that (re)build the global persona
// manager from the configured persona path and install it. refresh is meant for
// every prompt: it is a no-op while the path is unchanged and loaded, and
// retries a failed load at most every personaLoadRetry. onConfigChange retries
// a failed load immediately. A failed load keeps the previous manager.
func newPersonaManagerLoader() (refresh, onConfigChange func()) {
	var (
		mu       sync.Mutex
		loadedOK bool // the manager for lastPath was loaded successfully
		last     string
		failedAt time.Time
	)
	load := func(force bool) {
		cfg := config.Get()
		if cfg == nil {
			return
		}
		path := cfg.PersonaAutoSelect.PersonaPath
		if path == "" {
			path = expandMesnadaPath(cfg.Mesnada.Orchestrator.PersonaPath)
		}
		mu.Lock()
		defer mu.Unlock()
		now := time.Now()
		if !personaLoadDue(loadedOK, last, path, failedAt, now, force) {
			return
		}
		mgr, err := persona.NewManagerWithBuiltins(builtin.FS, path)
		if err != nil {
			logging.Warn("Failed to initialize persona manager", "reason", err)
			// Keep the previous manager; retry on a config event or after
			// personaLoadRetry on a later prompt.
			loadedOK, last, failedAt = false, path, now
			return
		}
		agent.SetPersonaManager(mgr)
		loadedOK, last = true, path
		logging.Debug("Persona manager initialized", "userPath", path, "count", len(mgr.ListPersonas()))
	}
	return func() { load(false) }, func() { load(true) }
}

// personaLoadRetry is the minimum time between failed persona manager loads
// triggered by prompts.
const personaLoadRetry = 30 * time.Second

// personaLoadDue decides whether the persona manager must be (re)loaded: a
// successfully loaded, unchanged path never reloads (no disk I/O per prompt); a
// new path or a config event (force) always does; a path whose load failed is
// retried from prompts no more often than personaLoadRetry.
func personaLoadDue(loadedOK bool, last, path string, failedAt, now time.Time, force bool) bool {
	if loadedOK && path == last {
		return false
	}
	if force || path != last || failedAt.IsZero() {
		return true
	}
	return now.Sub(failedAt) >= personaLoadRetry
}

func expandMesnadaPath(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return value
	}
	if value == "~" {
		home, err := os.UserHomeDir()
		if err != nil {
			return value
		}
		return home
	}
	if strings.HasPrefix(value, "~/") || strings.HasPrefix(value, "~\\") {
		home, err := os.UserHomeDir()
		if err != nil {
			return value
		}
		return filepath.Join(home, value[2:])
	}
	return value
}

func expandMesnadaMCPConfig(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return value
	}
	if strings.HasPrefix(value, "@") {
		return "@" + expandMesnadaPath(value[1:])
	}
	return expandMesnadaPath(value)
}

func newSkillManager(cfg *config.Config) (*skills.SkillManager, error) {
	discoveryPaths := skills.ConfiguredDiscoveryPaths(config.WorkingDirectory(), cfg.Skills.Paths)

	discoveredSkills, err := skills.DiscoverSkills(discoveryPaths)
	if err != nil {
		return nil, fmt.Errorf("discover skills: %w", err)
	}

	skillManager := skills.NewSkillManager(20)
	skillManager.SetDiscoveryPaths(discoveryPaths)
	if len(discoveredSkills) > 0 {
		skillPaths := make([]string, 0, len(discoveredSkills))
		for _, skill := range discoveredSkills {
			skillPaths = append(skillPaths, skill.SourcePath)
		}
		if err := skillManager.LoadAll(skillPaths); err != nil {
			return nil, fmt.Errorf("load skills: %w", err)
		}
	}

	logging.Info("Loaded skills", "count", len(discoveredSkills), "search_paths", discoveryPaths)
	logging.Debug("Skill manager initialized", "skillCount", len(discoveredSkills))
	return skillManager, nil
}

// evaluatorPromptAdapter adapts *evaluator.EvaluatorService to prompt.PromptEvaluator.
// It translates between the evaluator types and the prompt package types to avoid
// import cycles between internal/llm/prompt and internal/evaluator.
type evaluatorPromptAdapter struct {
	svc *evaluator.EvaluatorService
}

func (a *evaluatorPromptAdapter) SelectVariant(ctx context.Context, sessionID, section string, candidates []string) (string, error) {
	return a.svc.SelectVariant(ctx, sessionID, section, candidates)
}

func (a *evaluatorPromptAdapter) SessionSkills(ctx context.Context, sessionID, taskType string) ([]prompt.PromptEvaluatorSkill, error) {
	skills, err := a.svc.SessionSkills(ctx, sessionID, taskType)
	if err != nil || len(skills) == 0 {
		return nil, err
	}
	result := make([]prompt.PromptEvaluatorSkill, len(skills))
	for i, sk := range skills {
		result[i] = prompt.PromptEvaluatorSkill{Content: sk.Content}
	}
	return result, nil
}

func (a *evaluatorPromptAdapter) ClassifyTask(text string) string {
	return a.svc.ClassifyTask(text)
}

// agentContextTrimmerAdapter adapts *evaluator.ContextTrimmer to the agent.ContextTrimmer
// interface. It converts tool descriptions and delegates the profile confidence check so
// the agent package never needs to import the evaluator package directly.
type agentContextTrimmerAdapter struct {
	trimmer *evaluator.ContextTrimmer
}

func (a *agentContextTrimmerAdapter) ProfileTask(ctx context.Context, firstMessage string, availableTools []agent.ToolDescription) ([]string, error) {
	infos := make([]evaluator.ToolInfo, len(availableTools))
	for i, t := range availableTools {
		infos[i] = evaluator.ToolInfo{Name: t.Name, Description: t.Description}
	}
	profile, err := a.trimmer.ProfileTask(ctx, firstMessage, infos)
	if err != nil || profile == nil || profile.Confidence < a.trimmer.MinConfidence() {
		return nil, err //nolint:nilerr // intentional fallback: low confidence → use all tools
	}
	return profile.RelevantToolNames, nil
}

// initTheme sets the application theme based on the configuration
func (app *App) initTheme() {
	cfg := config.Get()
	if cfg == nil || cfg.TUI.Theme == "" {
		return // Use default theme
	}

	// Try to set the theme from config
	err := theme.ApplyTheme(cfg.TUI.Theme)
	if err != nil {
		logging.Warn("Failed to set theme from config, using default theme", "theme", cfg.TUI.Theme, "error", err)
	} else {
		logging.Debug("Set theme from config", "theme", cfg.TUI.Theme)
	}
}

// initIcons selects the active TUI icon set. When Nerd Fonts are disabled (via
// the TUI.NerdFonts config field or the PANDO_NERD_FONTS env override) the TUI
// falls back to plain BMP/ASCII glyphs that render on any terminal.
func (app *App) initIcons() {
	enabled := config.Get().NerdFontsEnabled()
	styles.SetNerdFonts(enabled)
	logging.Debug("Set TUI icon set", "nerdFonts", enabled)
}

type assistantTextStreamer struct {
	output               io.Writer
	sessionID            string
	currentSection       string
	lastEndedWithNewline bool
	wrote                bool
	wroteContent         bool
}

func newAssistantTextStreamer(output io.Writer, sessionID string) *assistantTextStreamer {
	return &assistantTextStreamer{
		output:    output,
		sessionID: sessionID,
	}
}

func (s *assistantTextStreamer) Consume(event pubsub.Event[agent.AgentEvent]) error {
	if event.Type != pubsub.CreatedEvent {
		return nil
	}

	return s.ConsumeAgentEvent(event.Payload)
}

func (s *assistantTextStreamer) ConsumeAgentEvent(event agent.AgentEvent) error {
	if event.SessionID != s.sessionID {
		return nil
	}

	switch event.Type {
	case agent.AgentEventTypeContentDelta:
		return s.consumeContentDelta(event.Delta)
	case agent.AgentEventTypeToolCall:
		if event.ToolCall == nil {
			return nil
		}
		return s.consumeToolCall(*event.ToolCall)
	case agent.AgentEventTypeToolResult:
		if event.ToolResult == nil {
			return nil
		}
		return s.consumeToolResult(*event.ToolResult)
	default:
		return nil
	}
}

func (s *assistantTextStreamer) consumeContentDelta(delta string) error {
	if delta == "" {
		return nil
	}

	if err := s.startSection("assistant"); err != nil {
		return err
	}

	if err := s.writeString(delta); err != nil {
		return err
	}

	s.wrote = true
	s.wroteContent = true
	return nil
}

func (s *assistantTextStreamer) consumeToolCall(toolCall message.ToolCall) error {
	if err := s.startSection("tool"); err != nil {
		return err
	}

	line := fmt.Sprintf("🔧 %s", toolCall.Name)
	if compactInput := compactSingleLine(toolCall.Input, 180); compactInput != "" {
		line += " " + compactInput
	}

	if err := s.writeString(line + "\n"); err != nil {
		return err
	}

	s.wrote = true
	return nil
}

func (s *assistantTextStreamer) consumeToolResult(result message.ToolResult) error {
	if err := s.startSection("tool"); err != nil {
		return err
	}

	toolName := result.Name
	if toolName == "" {
		toolName = result.ToolCallID
	}

	status := "✓"
	line := fmt.Sprintf("%s %s completed", status, toolName)
	if result.IsError {
		status = "✗"
		line = fmt.Sprintf("%s %s failed", status, toolName)
		if preview := compactSingleLine(result.Content, 200); preview != "" {
			line += ": " + preview
		}
	}

	if err := s.writeString(line + "\n"); err != nil {
		return err
	}

	s.wrote = true
	return nil
}

func (s *assistantTextStreamer) startSection(section string) error {
	if s.currentSection == section {
		return nil
	}

	if err := s.writeSeparator(); err != nil {
		return err
	}

	s.currentSection = section
	return nil
}

func (s *assistantTextStreamer) writeSeparator() error {
	if !s.wrote {
		return nil
	}

	separator := "\n\n"
	if s.lastEndedWithNewline {
		separator = "\n"
	}
	return s.writeString(separator)
}

func (s *assistantTextStreamer) PrintFinalContent(content string) error {
	content = strings.TrimSpace(content)
	if content == "" || s.wroteContent {
		return nil
	}

	if err := s.startSection("assistant"); err != nil {
		return err
	}
	if err := s.writeString(content); err != nil {
		return err
	}

	s.wrote = true
	s.wroteContent = true
	return nil
}

func compactSingleLine(value string, limit int) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}

	var compacted bytes.Buffer
	if err := json.Compact(&compacted, []byte(value)); err == nil {
		value = compacted.String()
	}

	value = strings.Join(strings.Fields(value), " ")
	if limit > 0 && len(value) > limit {
		value = value[:limit-3] + "..."
	}

	return value
}

func (s *assistantTextStreamer) CloseLine() error {
	if !s.wrote {
		return nil
	}

	if s.lastEndedWithNewline {
		return nil
	}

	return s.writeString("\n")
}

func (s *assistantTextStreamer) writeString(value string) error {
	if value == "" {
		return nil
	}

	if _, err := io.WriteString(s.output, value); err != nil {
		return err
	}

	s.lastEndedWithNewline = strings.HasSuffix(value, "\n")
	return nil
}

// NonInteractiveGoalResult is the serialized outcome of a CLI goal-mode run.
type NonInteractiveGoalResult struct {
	SessionID          string `json:"session_id"`
	Objective          string `json:"objective"`
	Status             string `json:"status"`
	Iteration          int64  `json:"iteration"`
	MaxIterations      int64  `json:"max_iterations"`
	MaxDurationSeconds int64  `json:"max_duration_seconds"`
	Response           string `json:"response"`
	Progress           string `json:"progress,omitempty"`
	NextStep           string `json:"next_step,omitempty"`
	BlockedReason      string `json:"blocked_reason,omitempty"`
}

// RunNonInteractive handles the execution flow when a prompt is provided via CLI flag.
func (a *App) RunNonInteractive(ctx context.Context, prompt string, outputFormat string, quiet bool, yoloMode bool) error {
	logging.Info("Running in non-interactive mode")
	logging.Debug("Non-interactive mode started", "promptLength", len(prompt), "outputFormat", outputFormat, "yoloMode", yoloMode)

	// Tell all agents to act autonomously — no user is present to answer questions.
	agent.SetNonInteractiveMode(true)

	if yoloMode {
		a.Permissions.SetGlobalAutoApprove(true)
	}

	// Start spinner if not in quiet mode
	var spinner *format.Spinner
	if !quiet {
		spinner = format.NewSpinner("Thinking...")
		spinner.Start()
		defer spinner.Stop()
	}

	const maxPromptLengthForTitle = 100
	titlePrefix := "Non-interactive: "
	var titleSuffix string

	if len(prompt) > maxPromptLengthForTitle {
		titleSuffix = prompt[:maxPromptLengthForTitle] + "..."
	} else {
		titleSuffix = prompt
	}
	title := titlePrefix + titleSuffix

	sess, err := a.Sessions.Create(ctx, title)
	if err != nil {
		return fmt.Errorf("failed to create session for non-interactive mode: %w", err)
	}
	logging.Info("Created session for non-interactive run", "session_id", sess.ID)

	if !yoloMode {
		// Automatically approve all permission requests for this non-interactive session
		a.Permissions.AutoApproveSession(sess.ID)
	}

	var (
		streamer     *assistantTextStreamer
		streamCancel context.CancelFunc
		streamWG     sync.WaitGroup
	)
	if outputFormat == format.Text.String() {
		streamer = newAssistantTextStreamer(os.Stdout, sess.ID)
		streamCtx, cancel := context.WithCancel(ctx)
		streamCancel = cancel
		agentEvents := a.CoderAgent.Subscribe(streamCtx)

		streamWG.Add(1)
		go func() {
			defer streamWG.Done()
			for event := range agentEvents {
				if err := streamer.Consume(event); err != nil {
					logging.Warn("Failed to stream non-interactive response", "session_id", sess.ID, "error", err)
					return
				}
			}
		}()
	}

	done, err := a.CoderAgent.Run(ctx, sess.ID, prompt)
	if err != nil {
		if streamCancel != nil {
			streamCancel()
			streamWG.Wait()
		}
		return fmt.Errorf("failed to start agent processing stream: %w", err)
	}

	var result agent.AgentEvent
	for event := range done {
		result = event
	}
	if streamCancel != nil {
		streamCancel()
		streamWG.Wait()
	}
	logging.Debug("Non-interactive agent completed", "sessionID", sess.ID, "hasError", result.Error != nil)
	if result.Error != nil {
		if streamer != nil {
			_ = streamer.CloseLine()
		}
		if errors.Is(result.Error, context.Canceled) || errors.Is(result.Error, agent.ErrRequestCancelled) {
			logging.Info("Agent processing cancelled", "session_id", sess.ID)
			return nil
		}
		return fmt.Errorf("agent processing failed: %w", result.Error)
	}

	// Stop spinner before printing output
	if !quiet && spinner != nil {
		spinner.Stop()
	}

	// Get the text content from the response
	content := "No content available"
	if result.Message.Content().String() != "" {
		content = result.Message.Content().String()
	}

	if streamer != nil {
		if err := streamer.PrintFinalContent(content); err != nil {
			return fmt.Errorf("failed to render final response: %w", err)
		}
		if streamer.wrote {
			if err := streamer.CloseLine(); err != nil {
				return fmt.Errorf("failed to finalize streamed response: %w", err)
			}
		} else {
			fmt.Println(content)
		}
	} else {
		fmt.Println(format.FormatOutput(content, outputFormat))
	}

	logging.Info("Non-interactive run completed", "session_id", sess.ID)

	return nil
}

func (a *App) RunNonInteractiveGoal(ctx context.Context, objective string, outputFormat string, quiet bool, yoloMode bool) (NonInteractiveGoalResult, error) {
	logging.Info("Running in non-interactive goal mode")
	logging.Debug("Non-interactive goal mode started", "objectiveLength", len(objective), "outputFormat", outputFormat, "yoloMode", yoloMode)

	objective = strings.TrimSpace(objective)
	if objective == "" {
		return NonInteractiveGoalResult{}, errors.New("goal objective cannot be empty")
	}

	agent.SetNonInteractiveMode(true)

	if yoloMode {
		a.Permissions.SetGlobalAutoApprove(true)
	}

	const maxObjectiveLengthForTitle = 100
	titleSuffix := objective
	if len(titleSuffix) > maxObjectiveLengthForTitle {
		titleSuffix = titleSuffix[:maxObjectiveLengthForTitle] + "..."
	}

	sess, err := a.Sessions.Create(ctx, "Goal: "+titleSuffix)
	if err != nil {
		return NonInteractiveGoalResult{}, fmt.Errorf("failed to create session for goal mode: %w", err)
	}
	logging.Info("Created session for non-interactive goal run", "session_id", sess.ID)

	if !yoloMode {
		a.Permissions.AutoApproveSession(sess.ID)
	}

	writeGoalProgress(os.Stderr, "Goal started: %s\n", objective)

	var (
		streamer     *assistantTextStreamer
		streamCancel context.CancelFunc
		streamWG     sync.WaitGroup
	)
	if outputFormat == format.Text.String() {
		streamer = newAssistantTextStreamer(os.Stdout, sess.ID)
		streamCtx, cancel := context.WithCancel(ctx)
		streamCancel = cancel
		agentEvents := a.CoderAgent.Subscribe(streamCtx)

		streamWG.Add(1)
		go func() {
			defer streamWG.Done()
			for event := range agentEvents {
				if err := streamer.Consume(event); err != nil {
					logging.Warn("Failed to stream non-interactive goal response", "session_id", sess.ID, "error", err)
					return
				}
			}
		}()
	}

	goalRunner := agent.NewGoalRunner(a.CoderAgent, a.DBQuerier)
	done, err := goalRunner.Run(ctx, sess.ID, objective, agent.GoalOptions{})
	if err != nil {
		if streamCancel != nil {
			streamCancel()
			streamWG.Wait()
		}
		return NonInteractiveGoalResult{}, fmt.Errorf("failed to start goal processing stream: %w", err)
	}

	var (
		lastEvent    agent.AgentEvent
		lastResponse string
		iterations   int
	)
	for event := range done {
		lastEvent = event
		if event.Type == agent.AgentEventTypeResponse {
			response := strings.TrimSpace(event.Message.Content().String())
			if response != "" {
				lastResponse = response
			}
			iterations++
			if !quiet {
				writeGoalProgress(os.Stderr, "Goal iteration %d completed.\n", iterations)
			}
		}
	}

	if streamCancel != nil {
		streamCancel()
		streamWG.Wait()
	}

	goal, goalErr := a.DBQuerier.GetGoalBySession(context.Background(), sess.ID)
	if goalErr != nil {
		if lastEvent.Error != nil {
			return NonInteractiveGoalResult{}, fmt.Errorf("goal processing failed: %w", lastEvent.Error)
		}
		return NonInteractiveGoalResult{}, fmt.Errorf("failed to load final goal status: %w", goalErr)
	}

	result := nonInteractiveGoalResultFromDB(goal, lastResponse)
	logGoalCompletion(os.Stderr, result)

	if outputFormat == format.Text.String() {
		content := result.Response
		if content == "" {
			content = result.Progress
		}
		if content == "" {
			content = result.BlockedReason
		}
		if content == "" {
			content = "No content available"
		}
		if streamer != nil {
			if err := streamer.PrintFinalContent(content); err != nil {
				return result, fmt.Errorf("failed to render final goal response: %w", err)
			}
			if streamer.wrote {
				if err := streamer.CloseLine(); err != nil {
					return result, fmt.Errorf("failed to finalize streamed goal response: %w", err)
				}
			} else {
				fmt.Println(content)
			}
		} else {
			fmt.Println(content)
		}
	} else {
		serialized, err := formatNonInteractiveGoalResult(result)
		if err != nil {
			return result, fmt.Errorf("failed to format goal result: %w", err)
		}
		fmt.Println(serialized)
	}

	if lastEvent.Error != nil && result.Status == agent.GoalStatusRunning {
		return result, fmt.Errorf("goal processing failed: %w", lastEvent.Error)
	}

	logging.Info("Non-interactive goal run completed", "session_id", sess.ID, "status", result.Status)
	return result, nil
}

func nonInteractiveGoalResultFromDB(goal db.SessionGoal, response string) NonInteractiveGoalResult {
	result := NonInteractiveGoalResult{
		SessionID:          goal.SessionID,
		Objective:          goal.Objective,
		Status:             goal.Status,
		Iteration:          goal.Iteration,
		MaxIterations:      goal.MaxIterations,
		MaxDurationSeconds: goal.MaxDurationSeconds,
		Response:           strings.TrimSpace(response),
	}
	if goal.LastProgress.Valid {
		result.Progress = strings.TrimSpace(goal.LastProgress.String)
	}
	if goal.NextStep.Valid {
		result.NextStep = strings.TrimSpace(goal.NextStep.String)
	}
	if goal.BlockedReason.Valid {
		result.BlockedReason = strings.TrimSpace(goal.BlockedReason.String)
	}
	return result
}

func formatNonInteractiveGoalResult(result NonInteractiveGoalResult) (string, error) {
	return format.FormatOutput(string(mustGoalResultJSON(result)), format.JSON.String()), nil
}

func mustGoalResultJSON(result NonInteractiveGoalResult) []byte {
	data, err := json.Marshal(result)
	if err != nil {
		return []byte("{}")
	}
	return data
}

func logGoalCompletion(w io.Writer, result NonInteractiveGoalResult) {
	statusLine := "Goal finished with status: " + result.Status
	if result.Status == agent.GoalStatusCompleted {
		statusLine = "Goal completed."
	}
	writeGoalProgress(w, "%s\n", statusLine)
	if result.Progress != "" {
		writeGoalProgress(w, "Progress: %s\n", result.Progress)
	}
	if result.BlockedReason != "" && result.BlockedReason != result.Progress {
		writeGoalProgress(w, "Reason: %s\n", result.BlockedReason)
	}
	if result.NextStep != "" {
		writeGoalProgress(w, "Next step: %s\n", result.NextStep)
	}
}

func writeGoalProgress(w io.Writer, format string, args ...any) {
	if w == nil {
		return
	}
	_, _ = fmt.Fprintf(w, format, args...)
}

// refreshDynamicModels fetches model lists from configured provider accounts asynchronously.
// modelRefreshInterval is how often dynamic models are re-fetched from providers while running.
const modelRefreshInterval = 24 * time.Hour

func (app *App) refreshDynamicModels(ctx context.Context) {
	RefreshDynamicModels(ctx)

	ticker := time.NewTicker(modelRefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			RefreshDynamicModels(ctx)
		}
	}
}

// RefreshDynamicModels fetches and caches models from all configured provider accounts.
// It is safe to call concurrently and is exported so other startup modes (e.g. LLM Proxy)
// can trigger the same refresh without a full App instance.
func RefreshDynamicModels(ctx context.Context) {
	cfg := config.Get()
	if cfg == nil {
		return
	}

	accounts := config.GetResolvedProviderAccounts()
	logging.Debug("Refreshing dynamic models", "accountCount", len(accounts))

	// Fill pricing/limits the curated static catalogues omit (Bedrock,
	// Vertex AI, …) from models.dev. Best-effort: a failure here leaves
	// every model exactly as it was.
	models.EnrichRegisteredModels(ctx)

	// Count non-disabled accounts per provider type (needed for model ID prefix logic)
	typeCount := make(map[models.ModelProvider]int)
	for _, acc := range accounts {
		if !acc.Disabled {
			typeCount[acc.Type]++
		}
	}

	localOwned := config.LocalRuntimesOwnedByOverlay()
	for _, acc := range accounts {
		if acc.Disabled {
			continue
		}
		// A configuration owner that forbids local runtimes gets no model from
		// a local account, even one that survived the load (local_runtimes.go).
		if localOwned && config.IsLocalRuntimeType(acc.Type) {
			continue
		}

		apiKey := acc.APIKey
		var bearerToken string

		switch acc.Type {
		case models.ProviderCopilot:
			token, err := auth.LoadGitHubOAuthToken()
			if err != nil || token == "" {
				continue
			}
			bearerToken = token
			apiKey = ""
		case models.ProviderOllama, models.ProviderLlamaCpp, models.ProviderOpenAICompatible, models.ProviderBedrock:
			// Local servers and OpenAI-compatible endpoints list their models
			// without a key (a configured key is still sent); Bedrock uses the
			// AWS credential chain (or a Bedrock API key in the key field).
		default:
			// Providers with a static catalog but no listing API (e.g. Vertex AI,
			// which authenticates via OAuth and has no API key) still need their
			// per-account static models registered, so don't skip them for a
			// missing key. Listing-capable providers do need a key to fetch.
			if apiKey == "" && models.ProviderSupportsModelListing(acc.Type) {
				continue
			}
		}

		params := models.AccountModelRefreshParams{
			AccountID:         acc.ID,
			ProviderType:      acc.Type,
			APIKey:            apiKey,
			BearerToken:       bearerToken,
			BaseURL:           acc.BaseURL,
			ExtraHeaders:      acc.ExtraHeaders,
			AllAccountsOfType: typeCount[acc.Type],
		}
		// One slow or unreachable account must not hold up the others.
		accCtx, accCancel := context.WithTimeout(ctx, 20*time.Second)
		err := models.RefreshProviderModelsForAccount(accCtx, params)
		accCancel()
		if err != nil {
			logging.Debug("Failed to refresh models from account", "account", acc.ID, "error", err)
		} else {
			logging.Debug("Refreshed models from account", "account", acc.ID)
			if err := models.SaveModelCache(); err != nil {
				logging.Debug("Failed to save model cache", "error", err)
			}
		}
	}
}

// startSessionPersonaCleanup drops the persona auto-selection state (sticky
// persona and last routing) of a session when the session is deleted, so the
// per-process maps do not grow in a long-lived server. It is tied to the
// watcher cancel funcs like the other background loops.
func (app *App) startSessionPersonaCleanup(ctx context.Context) {
	if app.Sessions == nil {
		return
	}
	cleanCtx, cancel := context.WithCancel(ctx)
	app.cancelFuncsMutex.Lock()
	app.watcherCancelFuncs = append(app.watcherCancelFuncs, cancel)
	app.cancelFuncsMutex.Unlock()

	events := app.Sessions.Subscribe(cleanCtx)
	go func() {
		for ev := range events {
			if ev.Type == pubsub.DeletedEvent {
				agent.ForgetSessionPersona(ev.Payload.ID)
			}
		}
	}()
}

// startExtensionEventFanout forwards core resource lifecycle events to the
// extensions that subscribed to them. Nothing starts when no extension
// subscribes, so a standard build gains no goroutines.
//
// The fan-out is tied to the watcher cancel funcs, so Shutdown stops it the
// same way it stops every other background loop.
func (app *App) startExtensionEventFanout(ctx context.Context) {
	if !extensions.HasEventSubscribers(app.Extensions) {
		return
	}
	evCtx, cancel := context.WithCancel(ctx)
	app.cancelFuncsMutex.Lock()
	app.watcherCancelFuncs = append(app.watcherCancelFuncs, cancel)
	app.cancelFuncsMutex.Unlock()

	extensions.Forward(evCtx, app.Extensions, extension.TopicSession, app.Sessions)
	extensions.Forward(evCtx, app.Extensions, extension.TopicMessage, app.Messages)
	extensions.Forward(evCtx, app.Extensions, extension.TopicPermission, app.Permissions)
	// Configuration is not one of core's resource brokers, so it needs its own
	// bridge; the topic reaches subscribers exactly like the others.
	extensions.ForwardConfigEvents(evCtx, app.Extensions)
	// Tool calls, MCP handshakes, skill activations and provider account edits
	// have no broker at all: they are published where they happen, through
	// internal/extevents, and reach subscribers on the same topics.
	extensions.StartEventPublisher(evCtx, app.Extensions)
	logging.Info("Extension event fan-out started")
}

// startExtensionMemoryHooks wires the memory capability into the knowledge
// base: the write observer that feeds MemorySinks, and the search middleware
// that lets a RemembranceSearchWrapper merge a remote store into local results.
//
// Both are opt-in and both are off in a standard build, where this function
// installs nothing and the store keeps its nil hooks.
func (app *App) startExtensionMemoryHooks(cfg *config.Config) {
	if app.Extensions == nil || app.Remembrances == nil || app.Remembrances.KB == nil {
		return
	}
	memCfg := cfg.Extensions.Memory

	app.MemorySink = extensions.NewMemoryPublisher(app.Extensions, memCfg, func() extensions.Attribution {
		attr := extensions.Attribution{
			ProjectID:  config.WorkingDirectory(),
			InstanceID: app.ipcInstanceID,
		}
		// Attribution carries the user id and nothing else from the identity:
		// the address and the group list are personal data that would then
		// leave the machine on every single write, with no separate consent.
		// An extension that legitimately needs them is the one that supplied
		// them and can read them from its own state.
		if app.Identity != nil {
			if id, ok := app.Identity(context.Background()); ok {
				attr.UserID = id.UserID
			}
		}
		return attr
	})
	if observer := app.MemorySink.Observer(); observer != nil {
		app.Remembrances.KB.SetWriteObserver(observer)
	}

	// Reads are a smaller exposure than writes but still leak the query, so
	// they have their own switch rather than riding on Enabled.
	if memCfg.WrapSearch {
		if mw := extensions.SearchMiddleware(app.Extensions); mw != nil {
			app.Remembrances.KB.SetSearchMiddleware(mw)
		}
	}
}

// StartModelRefreshLoop refreshes dynamic models immediately and then every 24 h until ctx is cancelled.
// Use this in startup modes that do not create a full App instance (e.g. LLM Proxy).
func StartModelRefreshLoop(ctx context.Context) {
	RefreshDynamicModels(ctx)

	ticker := time.NewTicker(modelRefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			RefreshDynamicModels(ctx)
		}
	}
}

// SetupIPC configures the IPC bus of the leader instance (the one holding the
// IPC lock) for event broadcasting. It is unrelated to database writes: every
// instance writes pando.db directly through the multi-writer engine.
// bus must already be started (bus.Start called) before calling SetupIPC.
func (app *App) SetupIPC(bus *ipc.Bus) {
	app.IPCBus = bus
	app.IPCIsPrimary = true
	// Wire the bus as the ZMQ publisher for the session service so session
	// create/update/delete events are broadcast over PUB to other instances.
	session.SetIPCPublisher(bus)
	// Followers report the sessions they write and run (follower.sync); the
	// agent refuses to start a run on a session one of them is running.
	bus.RegisterMethod(protocol.MethodFollowerSync, app.handleFollowerSync)
	agent.SetExternalRunCheck(app.SessionBusyElsewhere)
	app.startExternalRunSweeper()

	logging.Info("IPC bus wired to session service", "pubAddr", bus.PubAddr, "rpcAddr", bus.RPCAddr)
}

// SetIPCSecondaryContext records that this instance started as an IPC
// follower (another process holds the IPC lock) and stores what failover
// promotion needs to take over the leader role.
//
// busSetupFunc is called during promotion with the new Bus; it registers the
// bridge handlers. The database needs nothing: it is already open read-write.
func (app *App) SetIPCSecondaryContext(
	client *ipc.Client,
	workdir, instanceID string,
	pubPort, rpcPort int,
	watcher *failover.Watcher,
	busSetupFunc func(ctx context.Context, bus *ipc.Bus) error,
) {
	app.ipcSecondary = true
	app.ipcClient = client
	app.ipcWorkdir = workdir
	app.ipcInstanceID = instanceID
	app.ipcPubPort = pubPort
	app.ipcRPCPort = rpcPort
	app.ipcWatcher = watcher
	app.ipcBusSetupFunc = busSetupFunc
}

// isLeader reports whether this instance runs the singleton background jobs
// (code index + its watcher, evaluator sweeps): it holds the IPC lock, or it
// never joined IPC at all (CLI commands, tests). Followers become leader on
// failover promotion.
func (app *App) isLeader() bool {
	return app.IPCIsPrimary || !app.ipcSecondary
}

// EnsurePrimary performs an active liveness probe of the leader and, if it is
// unreachable and auto-failover is enabled, triggers the failover sequence so
// this instance takes over the singleton jobs. Safe to call on the leader
// (no-op).
func (app *App) EnsurePrimary(ctx context.Context) {
	if app.IPCIsPrimary || app.ipcWatcher == nil {
		return
	}
	if err := app.ipcWatcher.CheckAndMaybeFailover(ctx); err != nil {
		logging.Warn("EnsurePrimary: leader unavailable", "error", err)
	}
}

// CompactDatabase is the funnel for /db-compact in the TUI, WebUI and ACP.
// VACUUM rewrites the whole file, which needs every process — this one
// included — to have closed the database, so a running instance cannot compact
// it; it explains how to do it instead.
func (app *App) CompactDatabase(ctx context.Context, incremental, enableAutoVacuum bool) (protocol.DBCompactResult, error) {
	return protocol.DBCompactResult{}, fmt.Errorf("database compaction needs exclusive access: close every Pando instance using this database and run `pando db compact`")
}

// acpDBCompactorAdapter adapts App.CompactDatabase to the ACP package's
// DBCompactor interface (translating the protocol result to the acp result type),
// so the /db-compact slash command works over ACP without an import cycle.
type acpDBCompactorAdapter struct{ app *App }

func (a acpDBCompactorAdapter) CompactDatabase(ctx context.Context, incremental, enableAutoVacuum bool) (mesnadaACP.DBCompactResult, error) {
	r, err := a.app.CompactDatabase(ctx, incremental, enableAutoVacuum)
	if err != nil {
		return mesnadaACP.DBCompactResult{}, err
	}
	return mesnadaACP.DBCompactResult{
		Mode:       r.Mode,
		SizeBefore: r.SizeBefore,
		SizeAfter:  r.SizeAfter,
		Freed:      r.Freed,
	}, nil
}

// ACPDBCompactor returns an ACP DBCompactor backed by this app's CompactDatabase.
func (app *App) ACPDBCompactor() mesnadaACP.DBCompactor { return acpDBCompactorAdapter{app: app} }

// PromoteToPrimary is the failover.PromoteFunc implementation, called by the
// Watcher when this follower wins the IPC lock after the leader died. lockFile
// is the open flock file that must stay open while this instance leads.
//
// It creates and starts the IPC bus (bridge handlers via ipcBusSetupFunc),
// marks this instance as leader, starts the singleton jobs it skipped as a
// follower, and publishes instance.promoted. The database connection is left
// alone: followers already write it directly.
func (app *App) PromoteToPrimary(ctx context.Context, lockFile *os.File) error {
	logging.Info("failover: PromoteToPrimary starting",
		"instance_id", app.ipcInstanceID,
		"workdir", app.ipcWorkdir,
	)

	if app.ipcClient != nil {
		_ = app.ipcClient.Close()
		app.ipcClient = nil
	}

	// The promoted leader serves the bus with the workdir's existing IPC token,
	// so the remaining followers (which already hold it) keep authenticating.
	token, tokenErr := ipc.EnsureToken(app.ipcWorkdir)
	if tokenErr != nil {
		return fmt.Errorf("failover: IPC token: %w", tokenErr)
	}
	bus := ipc.NewBus(app.ipcInstanceID, token)
	if app.ipcBusSetupFunc != nil {
		if setupErr := app.ipcBusSetupFunc(ctx, bus); setupErr != nil {
			return fmt.Errorf("failover: bus setup: %w", setupErr)
		}
	}
	// Bind the ports recorded by the outgoing leader (see SetIPCSecondaryContext),
	// not the ports derived from the path: other followers are already dialling
	// those and an older leader may have derived them from the previous port range.
	// If an unrelated process took them meanwhile, ClaimLeaderPorts moves to
	// free ports and records them in the lock file, where followers re-read them.
	app.ipcPubPort, app.ipcRPCPort = ipc.ClaimLeaderPorts(ctx, lockFile, app.ipcPubPort, app.ipcRPCPort)
	if startErr := ipc.StartBusWithRetry(ctx, bus, app.ipcPubPort, app.ipcRPCPort); startErr != nil {
		return fmt.Errorf("failover: start bus: %w", startErr)
	}

	app.SetupIPC(bus)

	// The code index and its filesystem watcher run only on the leader: start
	// them now if they were skipped while this instance was a follower.
	app.startDeferredCodeIndex()

	_ = bus.Publish(protocol.TopicInstancePromoted, protocol.PromotedPayload{
		InstanceID: app.ipcInstanceID,
		PubAddr:    bus.PubAddr,
		RPCAddr:    bus.RPCAddr,
	})

	logging.Info("failover: PromoteToPrimary complete",
		"instance_id", app.ipcInstanceID,
		"pub_addr", bus.PubAddr,
		"rpc_addr", bus.RPCAddr,
	)

	// The lockFile is intentionally NOT closed here — it must remain open for the
	// duration of this instance's leader role to maintain the flock.
	_ = lockFile

	return nil
}

func (app *App) Shutdown() {
	logging.Debug("App shutdown started")
	// Report this follower's runs as finished before anything is torn down.
	app.stopFollowerSync()
	if app.acpResumeUnregister != nil {
		app.acpResumeUnregister()
	}
	// Let in-flight session evaluations finish (bounded) so they are not lost.
	if app.Evaluator != nil {
		flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := app.Evaluator.Flush(flushCtx); err != nil {
			logging.Warn("evaluator: pending evaluations not flushed before exit", "error", err)
		}
		cancel()
	}
	// Releases the shared headless browser the design tools render through.
	design.ClosePreviewServer()
	design.CloseDefaultProvider()
	if app.MesnadaServer != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := app.MesnadaServer.Shutdown(shutdownCtx); err != nil {
			logging.Error("Failed to shutdown Mesnada server", "error", err)
		}
		cancel()
	}
	if app.CronService != nil {
		app.CronService.Stop()
	}
	if app.delegationSupervisor != nil {
		app.delegationSupervisor.Stop()
	}
	app.stopAgentdPeer()
	app.stopSessionCron()
	if app.MesnadaOrchestrator != nil {
		if err := app.MesnadaOrchestrator.Shutdown(); err != nil {
			logging.Error("Failed to shutdown Mesnada orchestrator", "error", err)
		}
	}

	// Extensions go after everything that runs tools on its own: once they are
	// cleaned up their filters and interceptors no longer apply.
	//
	// Drain queued memory events before the extensions that consume them are
	// stopped: the writes made just before the user quit are the ones a
	// corporate sink is most likely to be missing.
	app.MemorySink.Close()

	if app.Extensions != nil {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := app.Extensions.Stop(stopCtx); err != nil {
			logging.Warn("Some extensions failed to stop", "error", err)
		}
		cancel()
		app.Extensions.Cleanup()
	}

	// Cleanup old agent-vcs data
	if app.AgentVCS != nil {
		cfg := config.Get()
		if cfg != nil {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			if err := app.AgentVCS.Cleanup(cleanupCtx, cfg.Snapshots.AutoCleanupDays, cfg.Snapshots.MaxSnapshots); err != nil {
				logging.Error("Failed to cleanup agent-vcs", "error", err)
			}
			cancel()
		}
	}

	// Flush the token-savings ledger background writer.
	savings.Close()

	// Close all browser sessions
	tools.CloseAllBrowserSessions()

	// Cancel all watcher goroutines
	app.cancelFuncsMutex.Lock()
	for _, cancel := range app.watcherCancelFuncs {
		cancel()
	}
	hub := app.wsHub
	app.cancelFuncsMutex.Unlock()
	app.watcherWG.Wait()
	// Release the shared workspace watcher's file descriptors.
	if hub != nil {
		hub.Close()
	}

	// Perform additional cleanup for LSP clients
	app.clientsMutex.RLock()
	clients := make(map[string]*lsp.Client, len(app.LSPClients))
	maps.Copy(clients, app.LSPClients)
	app.clientsMutex.RUnlock()

	for name, client := range clients {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := client.Shutdown(shutdownCtx); err != nil {
			logging.Error("Failed to shutdown LSP client", "name", name, "error", err)
		}
		cancel()
	}
	// Shutdown OpenLit OTLP exporter (flush traces before exit)
	if app.openlitShutdown != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = app.openlitShutdown(ctx)
	}
	// Stop the opt-in remote telemetry runtime: ships an "App shutdown"
	// record (when a shipper is running) and flushes it, bounded by
	// remoteSinkStopDeadline.
	if app.telemetryShutdown != nil {
		ctx, cancel := context.WithTimeout(context.Background(), remoteSinkStopDeadline)
		defer cancel()
		_ = app.telemetryShutdown(ctx)
	}
	// Shutdown project manager and all child project ACP processes.
	if app.ProjectManager != nil {
		app.ProjectManager.Shutdown()
	}
	// Shutdown IPC bus (primary only).
	if app.IPCBus != nil {
		if err := app.IPCBus.Shutdown(); err != nil {
			logging.Error("Failed to shutdown IPC bus", "error", err)
		}
	}
	logging.Debug("App shutdown completed")
}

// ---------------------------------------------------------------------------
// ACP adapter types — bridge app services to the narrow interfaces that
// PandoACPAgent requires, avoiding import cycles between mesnada/acp and
// internal/llm/agent, internal/session, and internal/permission.
// ---------------------------------------------------------------------------

type appACPAgentAdapter struct {
	svc        agent.Service
	goalRunner *agent.GoalRunner
	// permissions gates the tools of client-provided (per-session) MCP servers.
	permissions permission.Service
}

func (a *appACPAgentAdapter) Run(ctx context.Context, sessionID string, content string, attachments ...message.Attachment) (<-chan mesnadaACP.AgentEvent, error) {
	realCh, err := a.svc.Run(ctx, sessionID, content, attachments...)
	if err != nil {
		return nil, err
	}
	return a.forwardEvents(ctx, realCh), nil
}

func (a *appACPAgentAdapter) RunGoal(ctx context.Context, sessionID string, objective string) (<-chan mesnadaACP.AgentEvent, error) {
	realCh, err := a.goalRunner.Run(ctx, sessionID, objective, agent.GoalOptions{})
	if err != nil {
		return nil, err
	}
	return a.forwardEvents(ctx, realCh), nil
}

func (a *appACPAgentAdapter) forwardEvents(ctx context.Context, realCh <-chan agent.AgentEvent) <-chan mesnadaACP.AgentEvent {
	return ForwardACPAgentEvents(ctx, realCh)
}

// ForwardACPAgentEvents translates agent events into ACP agent events. It is
// shared by every ACP adapter (the in-app one and the `pando acp` stdio one in
// cmd/root.go) so fields such as MessageID cannot be forgotten in one copy:
// Xcode groups streamed chunks by messageId, and a dropped id merges turns.
func ForwardACPAgentEvents(ctx context.Context, realCh <-chan agent.AgentEvent) <-chan mesnadaACP.AgentEvent {
	// Buffered to decouple the event-drain goroutine from the ACP handler.
	// Without a buffer, each SendUpdate (RPC write) stalls the goroutine and
	// prevents it from draining agent.eventCh, causing overflow and lost events.
	acpCh := make(chan mesnadaACP.AgentEvent, 512)
	go func() {
		defer close(acpCh)
		for ev := range realCh {
			var acpEv mesnadaACP.AgentEvent
			switch ev.Type {
			case agent.AgentEventTypeError:
				acpEv.Type = mesnadaACP.AgentEventTypeError
				acpEv.Error = ev.Error
			case agent.AgentEventTypeResponse:
				acpEv.Type = mesnadaACP.AgentEventTypeResponse
				acpEv.Message = ev.Message
			case agent.AgentEventTypeSummarize:
				acpEv.Type = mesnadaACP.AgentEventTypeSummarize
				acpEv.Progress = ev.Progress
			case agent.AgentEventTypeSystemMessage:
				acpEv.Type = mesnadaACP.AgentEventTypeSystemMessage
				acpEv.SystemMessage = ev.SystemMessage
				acpEv.Routing = ev.Routing != nil
			case agent.AgentEventTypeContentDelta:
				acpEv.Type = mesnadaACP.AgentEventTypeContentDelta
				acpEv.Delta = ev.Delta
				acpEv.MessageID = ev.MessageID
			case agent.AgentEventTypeThinkingDelta:
				acpEv.Type = mesnadaACP.AgentEventTypeThinkingDelta
				acpEv.Delta = ev.Delta
				acpEv.MessageID = ev.MessageID
			case agent.AgentEventTypeToolCall:
				acpEv.Type = mesnadaACP.AgentEventTypeToolCall
				acpEv.ToolCall = ev.ToolCall
				acpEv.MessageID = ev.MessageID
			case agent.AgentEventTypeToolResult:
				acpEv.Type = mesnadaACP.AgentEventTypeToolResult
				acpEv.ToolResult = ev.ToolResult
			case agent.AgentEventTypeResurrected, agent.AgentEventTypeConclusionInjected, agent.AgentEventTypeScheduledFire:
				// Visible markers for a delegation-driven turn: why the session
				// woke, and that a subagent's result entered the running loop.
				// ConclusionQueued is not mapped: it is broker-only and its
				// "injected" counterpart already tells the user. Each marker gets
				// its own messageId so Xcode does not merge it into the previous
				// or next assistant message.
				if strings.TrimSpace(ev.SystemMessage) == "" {
					continue
				}
				acpEv.Type = mesnadaACP.AgentEventTypeSystemMessage
				acpEv.SystemMessage = ev.SystemMessage
				acpEv.MessageID = fmt.Sprintf("%s-notice-%d", ev.SessionID, time.Now().UnixNano())
			default:
				continue
			}
			select {
			case acpCh <- acpEv:
			case <-ctx.Done():
				return
			}
		}
	}()
	return acpCh
}

// RegisterACPResumeHandler makes an ACP agent the owner of the runs the
// delegation supervisor resumes for the idle sessions it serves, so the client
// gets them live. It is the single registration used by both ACP adapters (the
// in-app server and `pando acp` over stdio): the translation to ACP events is
// ForwardACPAgentEvents, the same one a prompt uses. The handler registers at
// owner priority and only takes sessions this agent has a live client for, so
// every other session still reaches the WebUI fallback or the plain drain.
// The returned function unregisters it.
func RegisterACPResumeHandler(reg *agent.ResumeRegistry, acpAgent *mesnadaACP.PandoACPAgent) (unregister func()) {
	if reg == nil || acpAgent == nil {
		return func() {}
	}
	return reg.Register(agent.ResumePriorityOwner, func(sessionID string, start agent.ResumeStart) (bool, error) {
		return acpAgent.TakeResumedRun(sessionID, func(ctx context.Context) (<-chan mesnadaACP.AgentEvent, error) {
			realCh, err := start(ctx)
			if err != nil {
				return nil, err
			}
			return ForwardACPAgentEvents(ctx, realCh), nil
		})
	})
}

func (a *appACPAgentAdapter) Cancel(sessionID string) { a.svc.Cancel(sessionID) }

func (a *appACPAgentAdapter) Steer(sessionID string, content string, attachments ...message.Attachment) error {
	return a.svc.Steer(sessionID, content, attachments...)
}

func (a *appACPAgentAdapter) PendingSteering(sessionID string) int {
	return a.svc.PendingSteering(sessionID)
}

func (a *appACPAgentAdapter) IsSessionBusy(sessionID string) bool {
	return a.svc.IsSessionBusy(sessionID)
}

func (a *appACPAgentAdapter) LastRunSystemMessages(sessionID string) []string {
	return a.svc.LastRunSystemMessages(sessionID)
}

func (a *appACPAgentAdapter) CurrentModelID() string { return string(a.svc.Model().ID) }

// SessionModelOverrideID reports a runtime model switch made for the session
// (pando_setup model), empty when it runs on the configured model.
func (a *appACPAgentAdapter) SessionModelOverrideID(sessionID string) string {
	return string(agent.SessionModelOverrideID(sessionID))
}

func (a *appACPAgentAdapter) AvailableModels() []mesnadaACP.ACPModelInfo {
	all := models.GetAllModels()
	result := make([]mesnadaACP.ACPModelInfo, 0, len(all))
	for _, m := range all {
		provider := string(m.Provider)
		displayName := m.Name
		if provider != "" && provider != "__mock" {
			providerLabel := strings.ToUpper(provider[:1]) + provider[1:]
			displayName = providerLabel + ": " + m.Name
		}
		result = append(result, mesnadaACP.ACPModelInfo{ID: string(m.ID), Name: displayName})
	}
	return result
}

func (a *appACPAgentAdapter) SetModelOverride(modelID string) error {
	if modelID == "" {
		return nil
	}
	return config.OverrideAgentModel(config.AgentCoder, models.ModelID(modelID))
}

// AttachSessionMCPServers connects the ACP client's MCP servers for the
// session and exposes their tools to that session only.
func (a *appACPAgentAdapter) AttachSessionMCPServers(ctx context.Context, sessionID string, servers []mesnadaACP.SessionMCPServer) error {
	return agent.AttachSessionMCPServers(ctx, sessionID, mesnadaACP.SessionMCPServerConfigs(servers), a.permissions)
}

// DetachSessionMCPServers releases the session's client-provided MCP servers.
func (a *appACPAgentAdapter) DetachSessionMCPServers(sessionID string) {
	agent.DetachSessionMCPServers(sessionID)
}

func (a *appACPAgentAdapter) SetSessionLLMOverrides(sessionID string, overrides mesnadaACP.SessionLLMOverrides) {
	agent.SetSessionLLMOverrides(sessionID, agent.SessionLLMOverrides{
		Model:           models.ModelID(overrides.Model),
		ReasoningEffort: overrides.ReasoningEffort,
		ThinkingMode:    config.ThinkingMode(overrides.ThinkingMode),
		Persona:         overrides.Persona,
		PersonaScoped:   overrides.PersonaScoped,
		// Copy AutoMode: a full-struct write would otherwise reset the
		// session's Auto flag.
		AutoMode: overrides.AutoMode,
	})
}

// AppliedAutoPersona reports the persona persona auto-selection applied to the
// session on its last turn.
func (a *appACPAgentAdapter) AppliedAutoPersona(sessionID string) (string, string) {
	return agent.AppliedAutoPersona(sessionID)
}

// SessionAutoMode reports whether the session runs in model auto mode.
func (a *appACPAgentAdapter) SessionAutoMode(sessionID string) bool {
	return agent.SessionAutoMode(sessionID)
}

func (a *appACPAgentAdapter) SetPonytailMode(sessionID string, mode string) (string, bool) {
	m, ok := ponytail.ParseMode(mode)
	if !ok {
		return "", false
	}
	agent.SetPonytailMode(sessionID, m)
	return m.String(), true
}

func (a *appACPAgentAdapter) SetCavemanMode(sessionID string, mode string) (string, bool) {
	m, ok := caveman.ParseMode(mode)
	if !ok {
		return "", false
	}
	agent.SetCavemanMode(sessionID, m)
	return m.String(), true
}

func (a *appACPAgentAdapter) SetSuperpowersMode(sessionID string, enabled bool) {
	agent.SetSuperpowersMode(sessionID, enabled)
}

func (a *appACPAgentAdapter) SuperpowersMode(sessionID string) bool {
	return agent.SuperpowersMode(sessionID)
}

func (a *appACPAgentAdapter) SuperpowersFinish(ctx context.Context, sessionID string) (<-chan mesnadaACP.AgentEvent, error) {
	realCh, err := agent.RunSuperpowersFinish(ctx, a.svc, sessionID)
	if err != nil {
		return nil, err
	}
	return a.forwardEvents(ctx, realCh), nil
}

func (a *appACPAgentAdapter) SetLearningMode(sessionID string, enabled bool) {
	agent.SetLearningMode(sessionID, enabled)
}

func (a *appACPAgentAdapter) LearningMode(sessionID string) bool {
	return agent.LearningMode(sessionID)
}

func (a *appACPAgentAdapter) LearningFinish(ctx context.Context, sessionID string) (<-chan mesnadaACP.AgentEvent, error) {
	realCh, err := agent.RunLearningFinish(ctx, a.svc, sessionID)
	if err != nil {
		return nil, err
	}
	return a.forwardEvents(ctx, realCh), nil
}

func (a *appACPAgentAdapter) ListPersonas() []string   { return agent.ListAvailablePersonas() }
func (a *appACPAgentAdapter) GetActivePersona() string { return agent.GetActivePersona() }
func (a *appACPAgentAdapter) SetActivePersona(name string) error {
	return agent.SetAndPersistActivePersona(name)
}
func (a *appACPAgentAdapter) Summarize(ctx context.Context, sessionID string) (<-chan mesnadaACP.AgentEvent, error) {
	realCh, err := a.svc.SummarizeStream(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	return a.forwardEvents(ctx, realCh), nil
}

func (a *appACPAgentAdapter) OpenCopilotUsage() error {
	status := auth.GetCopilotAuthStatus()
	if !status.Authenticated {
		return fmt.Errorf("/copilot-usage is only available when the copilot provider is authenticated")
	}
	return auth.OpenBrowser("https://github.com/settings/copilot/features")
}

// ---------------------------------------------------------------------------

type appACPSessionAdapter struct {
	svc    session.Service
	msgSvc message.Service
	q      db.Querier
}

func (a *appACPSessionAdapter) CreateSession(ctx context.Context, title string) (string, error) {
	sess, err := a.svc.Create(ctx, title)
	if err != nil {
		return "", err
	}
	return sess.ID, nil
}

func (a *appACPSessionAdapter) GetSession(ctx context.Context, id string) (mesnadaACP.ACPSessionInfo, error) {
	sess, err := a.svc.Get(ctx, id)
	if err != nil {
		return mesnadaACP.ACPSessionInfo{}, err
	}
	return mesnadaACP.ACPSessionInfo{ID: sess.ID, Title: sess.Title, UpdatedAt: sess.UpdatedAt}, nil
}

func (a *appACPSessionAdapter) SaveSessionTitle(ctx context.Context, id string, title string) (mesnadaACP.ACPSessionInfo, error) {
	sess, err := a.svc.Get(ctx, id)
	if err != nil {
		return mesnadaACP.ACPSessionInfo{}, err
	}
	sess.Title = title
	saved, err := a.svc.Save(ctx, sess)
	if err != nil {
		return mesnadaACP.ACPSessionInfo{}, err
	}
	return mesnadaACP.ACPSessionInfo{ID: saved.ID, Title: saved.Title, UpdatedAt: saved.UpdatedAt}, nil
}

func (a *appACPSessionAdapter) ListSessions(ctx context.Context) ([]mesnadaACP.ACPSessionInfo, error) {
	sessions, err := a.svc.List(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]mesnadaACP.ACPSessionInfo, len(sessions))
	for i, s := range sessions {
		result[i] = mesnadaACP.ACPSessionInfo{ID: s.ID, Title: s.Title, UpdatedAt: s.UpdatedAt}
	}
	return result, nil
}

func (a *appACPSessionAdapter) GetACPSessionState(ctx context.Context, sessionID string) (string, error) {
	return a.svc.GetACPSessionState(ctx, sessionID)
}

func (a *appACPSessionAdapter) GetActiveGoal(ctx context.Context, sessionID string) (db.SessionGoal, error) {
	return a.q.GetActiveGoal(ctx, sessionID)
}

func (a *appACPSessionAdapter) GetGoalBySession(ctx context.Context, sessionID string) (db.SessionGoal, error) {
	return a.q.GetGoalBySession(ctx, sessionID)
}

func (a *appACPSessionAdapter) CancelGoal(ctx context.Context, sessionID string) (db.SessionGoal, error) {
	goal, err := a.q.GetActiveGoal(ctx, sessionID)
	if err != nil {
		return db.SessionGoal{}, err
	}
	return a.q.UpdateGoalStatus(ctx, db.UpdateGoalStatusParams{
		Status:        agent.GoalStatusCancelled,
		Iteration:     goal.Iteration,
		LastProgress:  goal.LastProgress,
		NextStep:      sql.NullString{},
		BlockedReason: sql.NullString{},
		CompletedAt:   sql.NullInt64{Int64: time.Now().Unix(), Valid: true},
		ID:            goal.ID,
	})
}

func (a *appACPSessionAdapter) GetMessages(ctx context.Context, sessionID string) ([]message.Message, error) {
	return a.msgSvc.List(ctx, sessionID)
}

func (a *appACPSessionAdapter) SaveACPSessionState(ctx context.Context, sessionID string, state string) error {
	return a.svc.SaveACPSessionState(ctx, sessionID, state)
}

// ---------------------------------------------------------------------------

type appACPPermissionAdapter struct{ svc permission.Service }

func (a *appACPPermissionAdapter) AutoApproveSession(sessionID string) {
	a.svc.AutoApproveSession(sessionID)
}

func (a *appACPPermissionAdapter) RemoveAutoApproveSession(sessionID string) {
	a.svc.RemoveAutoApproveSession(sessionID)
}

func (a *appACPPermissionAdapter) RegisterSessionHandler(sessionID string, handler func(req mesnadaACP.PermissionRequestData) bool) {
	a.svc.RegisterSessionHandler(sessionID, func(req permission.CreatePermissionRequest) bool {
		return handler(mesnadaACP.PermissionRequestData{
			SessionID:   req.SessionID,
			ToolName:    req.ToolName,
			Description: req.Description,
			Action:      req.Action,
			Path:        req.Path,
			Params:      req.Params,
		})
	})
}

func (a *appACPPermissionAdapter) UnregisterSessionHandler(sessionID string) {
	a.svc.UnregisterSessionHandler(sessionID)
}

// RefreshAgentTools rebuilds the coder agent's tool set from the current
// configuration and installs it on the running agent. It is called after the
// MCP server configuration changes so newly configured tools become usable
// without restarting Pando. It is a no-op when the agent does not support a
// runtime swap or the builder is not wired yet.
func (a *App) RefreshAgentTools() {
	if a == nil || a.CoderAgent == nil || a.coderToolsBuilder == nil {
		return
	}
	setter, ok := a.CoderAgent.(agent.ToolsSetter)
	if !ok {
		return
	}
	newTools := a.coderToolsBuilder()
	setter.SetTools(newTools)
	logging.Debug("Coder agent tools refreshed", "count", len(newTools))
}
