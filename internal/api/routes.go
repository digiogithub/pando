package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/design/preview"
	"github.com/digiogithub/pando/internal/evaluator"
	"github.com/digiogithub/pando/internal/extensions"
	"github.com/digiogithub/pando/internal/llm/modelrouter"
	"github.com/digiogithub/pando/internal/logging"
)

func (s *Server) registerRoutes(mux *http.ServeMux) {
	// Extension routes are mounted first so that a conflicting core pattern is
	// reported by ServeMux at startup instead of silently winning. They all
	// live under /api/ext/, so a conflict means the extension claimed a core
	// path, which is a build error worth surfacing.
	if s.app != nil {
		if mounted := extensions.RegisterRoutes(s.app.Extensions, mux); len(mounted) > 0 {
			logging.Info("Extension HTTP routes mounted", "count", len(mounted))
		}
	}

	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc(TokenPath, s.handleToken)
	mux.HandleFunc("/api/v1/project", s.handleProject)
	mux.HandleFunc("GET /api/v1/version", s.handleVersion)
	mux.HandleFunc("GET /api/v1/gate/status", s.handleGateStatus)
	mux.HandleFunc("/api/v1/project/context", s.handleProjectContext)
	mux.HandleFunc("/api/v1/sessions", s.handleSessions)
	mux.HandleFunc("GET /api/v1/sessions/{id}/stream", s.handleSessionStream)
	mux.HandleFunc("GET /api/v1/sessions/{id}/watch", s.handleSessionWatch)
	mux.HandleFunc("GET /api/v1/sessions/events", s.handleSessionEvents)
	mux.HandleFunc("POST /api/v1/sessions/{id}/steer", s.handleSteer)
	mux.HandleFunc("POST /api/v1/sessions/{id}/cancel", s.handleSessionCancel)
	mux.HandleFunc("GET /api/v1/sessions/{id}/crons", s.handleListSessionCrons)
	mux.HandleFunc("DELETE /api/v1/sessions/{id}/crons/{cronId}", s.handleDeleteSessionCron)
	mux.HandleFunc("GET /api/v1/sessions/{id}/goal", s.handleGoalStatus)
	mux.HandleFunc("GET /api/v1/sessions/{id}/file-original", s.handleSessionFileOriginal)
	mux.HandleFunc("POST /api/v1/sessions/{id}/goal/cancel", s.handleCancelGoal)
	mux.HandleFunc("GET /api/v1/sessions/{id}/model", s.handleGetSessionModel)
	mux.HandleFunc("GET /api/v1/sessions/{id}/auto-approve", s.handleGetAutoApprove)
	mux.HandleFunc("POST /api/v1/sessions/{id}/auto-approve", s.handleSetAutoApprove)
	mux.HandleFunc("GET /api/v1/sessions/{id}/pending", s.handleSessionPending)
	mux.HandleFunc("POST /api/v1/permissions/respond", s.handlePermissionRespond)
	mux.HandleFunc("POST /api/v1/questions/respond", s.handleQuestionRespond)
	mux.HandleFunc("/api/v1/sessions/", s.handleSessionByID)
	mux.HandleFunc("/api/v1/tools", s.handleTools)
	mux.HandleFunc("/api/v1/files", s.handleFiles)
	mux.HandleFunc("/api/v1/files/rename", s.handleRenameFile)
	mux.HandleFunc("/api/v1/files/search", s.handleSearchFiles)
	mux.HandleFunc("/api/v1/files/raw/", s.handleRawFile)
	mux.HandleFunc("/api/v1/files/", s.handleFileByPath)
	mux.HandleFunc("GET /api/v1/fs/browse", s.handleFSBrowse)
	mux.HandleFunc("/api/v1/chat", s.handleChat)
	mux.HandleFunc("/api/v1/chat/stream", s.handleChatStream)
	mux.HandleFunc("GET /api/v1/commands", s.handleGetCommands)
	// Settings
	mux.HandleFunc("/api/v1/settings", s.handleSettings)
	mux.HandleFunc("/api/v1/settings/providers", s.handleGetProviders)
	// Container runtime
	mux.HandleFunc("GET /api/v1/container/capabilities", s.handleContainerCapabilities)
	mux.HandleFunc("GET /api/container/capabilities", s.handleContainerCapabilities)
	mux.HandleFunc("/api/v1/container/config", s.handleContainerConfig)
	mux.HandleFunc("/api/container/config", s.handleContainerConfig)
	mux.HandleFunc("GET /api/v1/container/sessions", s.handleContainerSessions)
	mux.HandleFunc("GET /api/container/sessions", s.handleContainerSessions)
	mux.HandleFunc("POST /api/v1/container/sessions/{sessionId}/stop", s.handleStopContainerSession)
	mux.HandleFunc("POST /api/container/sessions/{sessionId}/stop", s.handleStopContainerSession)
	mux.HandleFunc("GET /api/v1/container/events", s.handleContainerEvents)
	mux.HandleFunc("GET /api/container/events", s.handleContainerEvents)
	mux.HandleFunc("GET /api/v1/container/images", s.handleContainerImages)
	mux.HandleFunc("GET /api/container/images", s.handleContainerImages)
	mux.HandleFunc("DELETE /api/v1/container/images/{ref...}", s.handleDeleteContainerImage)
	mux.HandleFunc("DELETE /api/container/images/{ref...}", s.handleDeleteContainerImage)
	mux.HandleFunc("POST /api/v1/container/images/gc", s.handleContainerImageGC)
	mux.HandleFunc("POST /api/container/images/gc", s.handleContainerImageGC)
	// Config hot-reload events (SSE)
	mux.HandleFunc("GET /api/v1/config/events", s.handleConfigEvents)
	mux.HandleFunc("GET /api/v1/config/restart", s.handleRestartStatus)
	// User-facing notifications (SSE): LLM retries, tool errors, LSP diagnostics
	mux.HandleFunc("GET /api/v1/notifications/stream", s.handleNotificationsStream)
	// Config sections
	mux.HandleFunc("/api/v1/config/providers", s.handleConfigProviders)
	mux.HandleFunc("/api/v1/config/agents", s.handleConfigAgents)
	mux.HandleFunc("/api/v1/config/mcp-servers", s.handleConfigMCPServers)
	mux.HandleFunc("DELETE /api/v1/config/mcp-servers/{name}", s.handleDeleteConfigMCPServer)
	mux.HandleFunc("POST /api/v1/config/mcp-servers/{name}/reload", s.handleReloadMCPServer)
	mux.HandleFunc("/api/v1/config/mcp-gateway", s.handleConfigMCPGateway)
	// MCP client authentication (OAuth login/logout/status)
	mux.HandleFunc("POST /api/v1/mcp/{name}/login", s.handleMCPLogin)
	mux.HandleFunc("POST /api/v1/mcp/{name}/logout", s.handleMCPLogout)
	mux.HandleFunc("GET /api/v1/mcp/{name}/status", s.handleMCPAuthStatus)
	mux.HandleFunc("/api/v1/config/mcp-server", s.handleConfigMCPServer)
	mux.HandleFunc("/api/v1/config/lsp", s.handleConfigLSP)
	mux.HandleFunc("GET /api/v1/config/lsp/catalog", s.handleConfigLSPCatalog)
	// Registered per method: a catch-all pattern here would conflict with the
	// DELETE /api/v1/config/lsp/{language} wildcard below (ServeMux panics when a
	// pattern matches fewer methods but has a more general path).
	mux.HandleFunc("GET /api/v1/config/lsp/activation", s.handleConfigLSPActivation)
	mux.HandleFunc("PUT /api/v1/config/lsp/activation", s.handleConfigLSPActivation)
	mux.HandleFunc("DELETE /api/v1/config/lsp/{language}", s.handleDeleteConfigLSP)
	mux.HandleFunc("/api/v1/config/tools", s.handleConfigTools)
	mux.HandleFunc("GET /api/v1/config/browsers", s.handleConfigBrowsers)
	mux.HandleFunc("/api/v1/config/openlit", s.handleConfigOpenLit)
	mux.HandleFunc("/api/v1/config/sandbox", s.handleConfigSandbox)
	mux.HandleFunc("/api/v1/config/bash", s.handleConfigBash)
	mux.HandleFunc("/api/v1/config/native-server-tools", s.handleConfigNativeServerTools)
	mux.HandleFunc("/api/v1/config/token-optimization", s.handleConfigTokenOptimization)
	mux.HandleFunc("/api/v1/savings", s.handleSavings)
	mux.HandleFunc("/api/v1/config/extensions", s.handleConfigExtensions)
	mux.HandleFunc("/api/v1/config/locked-keys", s.handleConfigLockedKeys)
	// Sibling of the line above: what the settings surfaces should hide or draw
	// read-only, as declared by the loaded extensions.
	mux.HandleFunc("/api/v1/config/ui-policy", s.handleConfigUIPolicy)
	// User-level WebUI preferences (chat mode) that outlive the origin/port.
	mux.HandleFunc("/api/v1/ui/preferences", s.handleUIPrefs)
	// Distinct from the line above: this one is the UI manifest of compiled-in
	// extension modules, not the skills/Lua settings section.
	mux.HandleFunc("/api/v1/extensions/ui", s.handleExtensionsUI)
	// Host document of one panel for shells without the React WebUI (native desktop).
	mux.HandleFunc("/api/v1/extensions/host", s.handleExtensionsHost)
	mux.HandleFunc("/api/v1/extensions/memory", s.handleExtensionsMemory)
	mux.HandleFunc("/api/v1/extensions/license", s.handleExtensionsLicense)
	mux.HandleFunc("/api/v1/config/services", s.handleConfigServices)
	mux.HandleFunc("/api/v1/config/evaluator", s.handleConfigEvaluator)
	// Provider Accounts
	mux.HandleFunc("GET /api/v1/config/provider-accounts", s.handleListProviderAccounts)
	mux.HandleFunc("POST /api/v1/config/provider-accounts", s.handleCreateProviderAccount)
	mux.HandleFunc("GET /api/v1/config/provider-types", s.handleListProviderTypes)
	mux.HandleFunc("GET /api/v1/config/provider-accounts/{id}", s.handleGetProviderAccount)
	mux.HandleFunc("PUT /api/v1/config/provider-accounts/{id}", s.handleUpdateProviderAccount)
	mux.HandleFunc("DELETE /api/v1/config/provider-accounts/{id}", s.handleDeleteProviderAccount)
	mux.HandleFunc("POST /api/v1/config/provider-accounts/{id}/test", s.handleTestProviderAccount)
	// Auth providers
	mux.HandleFunc("GET /api/v1/auth/providers/{provider}/status", s.handleAuthProviderStatus)
	mux.HandleFunc("POST /api/v1/auth/providers/copilot/login", s.handleCopilotLoginStart)
	mux.HandleFunc("POST /api/v1/auth/providers/copilot/logout", s.handleCopilotLogout)
	mux.HandleFunc("POST /api/v1/config/api-server/regenerate-token", s.handleRegenerateAPIToken)
	// WebUI Access (basic auth)
	mux.HandleFunc("/api/v1/config/api-server/external-access", s.handleExternalAccess)
	mux.HandleFunc("/api/v1/config/api-server/basic-auth", s.handleConfigBasicAuth)
	mux.HandleFunc("POST /api/v1/config/api-server/basic-auth/users", s.handleCreateBasicAuthUser)
	mux.HandleFunc("DELETE /api/v1/config/api-server/basic-auth/users/{username}", s.handleDeleteBasicAuthUser)
	mux.HandleFunc("POST /api/v1/config/api-server/basic-auth/users/{username}/reveal", s.handleRevealBasicAuthUser)
	// First-run / config generation
	mux.HandleFunc("GET /api/v1/config/init-status", s.handleConfigInitStatus)
	mux.HandleFunc("POST /api/v1/config/generate", s.handleConfigGenerate)
	// First-run setup assistant
	mux.HandleFunc("GET /api/v1/setup/status", s.handleSetupStatus)
	mux.HandleFunc("POST /api/v1/setup/scope", s.handleSetupScope)
	mux.HandleFunc("GET /api/v1/setup/suggested-models", s.handleSetupSuggestModels)
	mux.HandleFunc("POST /api/v1/setup/models", s.handleSetupModels)
	mux.HandleFunc("GET /api/v1/setup/ollama/status", s.handleSetupOllamaStatus)
	mux.HandleFunc("POST /api/v1/setup/ollama/install", s.handleSetupOllamaInstall)
	mux.HandleFunc("POST /api/v1/setup/ollama/start", s.handleSetupOllamaStart)
	mux.HandleFunc("POST /api/v1/setup/ollama/pull", s.handleSetupOllamaPull)
	mux.HandleFunc("GET /api/v1/setup/jobs/{id}", s.handleSetupJob)
	mux.HandleFunc("POST /api/v1/setup/remembrances", s.handleSetupRemembrances)
	mux.HandleFunc("POST /api/v1/setup/complete", s.handleSetupComplete)
	// Remembrances
	mux.HandleFunc("GET /api/v1/remembrances/projects", s.handleListCodeProjects)
	mux.HandleFunc("POST /api/v1/remembrances/projects/index", s.handleIndexCodeProject)
	mux.HandleFunc("POST /api/v1/remembrances/reindex", s.handleReindexAllCodeProjects)
	mux.HandleFunc("POST /api/v1/remembrances/test-connection", s.handleTestEmbeddingConnection)
	mux.HandleFunc("GET /api/v1/remembrances/embedding-models", s.handleListEmbeddingModels)
	// KB document upsert/delete/reindex (host-driven freshness over REST)
	mux.HandleFunc("POST /api/v1/remembrances/kb/documents", s.handleUpsertKBDocument)
	mux.HandleFunc("DELETE /api/v1/remembrances/kb/documents", s.handleDeleteKBDocument)
	mux.HandleFunc("POST /api/v1/remembrances/kb/reindex", s.handleReindexKB)
	// KB and code search over REST (no MCP client needed)
	mux.HandleFunc("POST /api/v1/remembrances/kb/search", s.handleKBSearch)
	mux.HandleFunc("POST /api/v1/remembrances/code/search", s.handleCodeSearch)
	// Context enrichment runtime toggle
	mux.HandleFunc("GET /api/v1/remembrances/enrichment", s.handleGetEnrichmentStatus)
	mux.HandleFunc("PUT /api/v1/remembrances/enrichment", s.handleToggleEnrichment)
	// Skills
	mux.HandleFunc("GET /api/v1/skills/installed", s.handleListInstalledSkills)
	mux.HandleFunc("GET /api/v1/skills/catalog", s.handleSkillsCatalog)
	mux.HandleFunc("POST /api/v1/skills/install", s.handleInstallSkill)
	mux.HandleFunc("DELETE /api/v1/skills/{name}", s.handleUninstallSkill)
	// Logs
	mux.HandleFunc("/api/v1/logs", s.handleGetLogs)
	mux.HandleFunc("/api/v1/logs/stream", s.handleLogsStream)
	// Orchestrator
	mux.HandleFunc("GET /api/v1/orchestrator/tasks", s.handleGetTasks)
	mux.HandleFunc("POST /api/v1/orchestrator/tasks", s.handleCreateTask)
	mux.HandleFunc("GET /api/v1/orchestrator/tasks/{id}", s.handleGetTaskByID)
	mux.HandleFunc("DELETE /api/v1/orchestrator/tasks/{id}", s.handleDeleteTask)
	mux.HandleFunc("POST /api/v1/orchestrator/tasks/{id}/cancel", s.handleCancelTask)
	mux.HandleFunc("GET /api/v1/orchestrator/delegation/metrics", s.handleGetDelegationMetrics)
	// Mesnada subagent engines (detection + enabled state for the settings UI).
	mux.HandleFunc("GET /api/v1/mesnada/engines", s.handleGetMesnadaEngines)
	// Terminal
	mux.HandleFunc("POST /api/v1/terminal/exec", s.handleTerminalExec)
	// Interactive terminal: shell in a real PTY over a websocket (xterm.js client).
	mux.HandleFunc("GET /api/v1/terminal/pty", s.handleTerminalPTY)
	// Snapshots (backward-compatible, delegating to agent-vcs)
	mux.HandleFunc("GET /api/v1/snapshots/count", s.handleSnapshotsCount)
	mux.HandleFunc("GET /api/v1/snapshots", s.handleGetSnapshots)
	mux.HandleFunc("POST /api/v1/snapshots", s.handleCreateSnapshot)
	mux.HandleFunc("GET /api/v1/snapshots/{id}", s.handleGetSnapshotByID)
	mux.HandleFunc("POST /api/v1/snapshots/{id}/apply", s.handleApplySnapshot)
	mux.HandleFunc("POST /api/v1/snapshots/{id}/revert", s.handleRevertSnapshot)
	mux.HandleFunc("DELETE /api/v1/snapshots/{id}", s.handleDeleteSnapshot)
	// Agent-VCS native endpoints
	mux.HandleFunc("GET /api/v1/agentvcs/sessions", s.handleAgentVCSSessions)
	mux.HandleFunc("GET /api/v1/agentvcs/sessions/{id}/log", s.handleAgentVCSLog)
	mux.HandleFunc("GET /api/v1/agentvcs/sessions/{id}/diff", s.handleAgentVCSSessionDiff)
	mux.HandleFunc("GET /api/v1/agentvcs/commits/{id}", s.handleAgentVCSCommit)
	mux.HandleFunc("GET /api/v1/agentvcs/commits/{id}/diff", s.handleAgentVCSDiff)
	mux.HandleFunc("GET /api/v1/agentvcs/blobs/{hash}", s.handleAgentVCSBlobContent)
	mux.HandleFunc("POST /api/v1/agentvcs/commits/{id}/revert", s.handleAgentVCSRevert)
	mux.HandleFunc("POST /api/v1/agentvcs/commits/{id}/revert-files", s.handleAgentVCSRevertFiles)
	// Evaluator
	mux.HandleFunc("GET /api/v1/evaluator/metrics", s.handleGetEvaluatorMetrics)
	mux.HandleFunc("GET /api/v1/evaluator/doctor", s.handleGetEvaluatorDoctor)
	mux.HandleFunc("GET /api/v1/evaluator/templates", s.handleGetEvaluatorTemplates)
	mux.HandleFunc("GET /api/v1/evaluator/judge-prompt/default", s.handleGetJudgePromptDefault)
	mux.HandleFunc("GET /api/v1/evaluator/skills", s.handleGetEvaluatorSkills)
	mux.HandleFunc("POST /api/v1/evaluator/skills/{id}/approve", s.handleReviewEvaluatorSkill(evaluator.SkillStatusApproved))
	mux.HandleFunc("POST /api/v1/evaluator/skills/{id}/reject", s.handleReviewEvaluatorSkill(evaluator.SkillStatusRejected))
	mux.HandleFunc("GET /api/v1/evaluator/sessions", s.handleGetEvaluatorSessions)
	mux.HandleFunc("POST /api/v1/evaluator/sessions/{id}/evaluate", s.handleEvaluateSession)
	mux.HandleFunc("POST /api/v1/evaluator/sessions/{id}/feedback", s.handleSessionFeedback)
	// Skill proposals (reviewable SKILL.md patches, new skills, rule retirements)
	mux.HandleFunc("GET /api/v1/skills/proposals", s.handleListSkillProposals)
	mux.HandleFunc("GET /api/v1/skills/proposals/count", s.handleSkillProposalCount)
	mux.HandleFunc("POST /api/v1/skills/proposals/seen", s.handleSkillProposalsSeen)
	mux.HandleFunc("GET /api/v1/skills/proposals/{id}", s.handleGetSkillProposal)
	mux.HandleFunc("POST /api/v1/skills/proposals/{id}/apply", s.handleApplySkillProposal)
	mux.HandleFunc("POST /api/v1/skills/proposals/{id}/reject", s.handleRejectSkillProposal)
	// Models
	mux.HandleFunc("GET /api/v1/models", s.handleListModels)
	mux.HandleFunc("PUT /api/v1/models/active", s.handleSetActiveModel)

	// Operating modes offered by an extension (extension.ModeProvider).
	mux.HandleFunc("GET /api/v1/modes", s.handleGetModes)
	mux.HandleFunc("PUT /api/v1/modes/active", s.handleSetSessionMode)
	mux.HandleFunc("PUT /api/v1/modes/default", s.handleSetDefaultMode)

	// Model auto mode: config, decision-provider probes and routing playground.
	modelrouter.StartWarmupOnReload()
	mux.HandleFunc("/api/v1/config/model-auto-mode", s.handleConfigModelAutoMode)
	mux.HandleFunc("/api/v1/config/decision-model", s.handleConfigDecisionModel)
	mux.HandleFunc("DELETE /api/v1/config/decision-model/api-key", s.handleDecisionModelAPIKey)
	mux.HandleFunc("GET /api/v1/decision-model/router/models", s.handleDecisionRouterModels)
	mux.HandleFunc("POST /api/v1/decision-model/router/models", s.handleDecisionRouterModels)
	mux.HandleFunc("POST /api/v1/decision-model/router/test", s.handleDecisionRouterTest)
	mux.HandleFunc("GET /api/v1/decision-model/router/health", s.handleDecisionRouterHealth)
	mux.HandleFunc("POST /api/v1/decision-model/router/pull", s.handleDecisionRouterPull)
	mux.HandleFunc("GET /api/v1/decision-model/router/pull/{id}", s.handleDecisionRouterPullJob)
	// Deprecated aliases of the decision-model router endpoints (one release).
	mux.HandleFunc("GET /api/v1/model-auto-mode/router/models", legacyRouterAlias(s.handleDecisionRouterModels))
	mux.HandleFunc("POST /api/v1/model-auto-mode/router/models", legacyRouterAlias(s.handleDecisionRouterModels))
	mux.HandleFunc("POST /api/v1/model-auto-mode/router/test", legacyRouterAlias(s.handleDecisionRouterTest))
	mux.HandleFunc("GET /api/v1/model-auto-mode/router/health", legacyRouterAlias(s.handleDecisionRouterHealth))
	mux.HandleFunc("POST /api/v1/model-auto-mode/router/pull", legacyRouterAlias(s.handleDecisionRouterPull))
	mux.HandleFunc("GET /api/v1/model-auto-mode/router/pull/{id}", legacyRouterAlias(s.handleDecisionRouterPullJob))
	mux.HandleFunc("POST /api/v1/model-auto-mode/playground", s.handleModelAutoPlayground)
	// Personas
	mux.HandleFunc("GET /api/v1/personas", s.handleListPersonas)
	mux.HandleFunc("GET /api/v1/personas/active", s.handleGetActivePersona)
	mux.HandleFunc("PUT /api/v1/personas/active", s.handleSetActivePersona)
	// CronJobs
	mux.HandleFunc("GET /api/v1/cronjobs", s.handleListCronJobs)
	mux.HandleFunc("POST /api/v1/cronjobs", s.handleCreateCronJob)
	mux.HandleFunc("PUT /api/v1/cronjobs/{name}", s.handleCronJobByName)
	mux.HandleFunc("DELETE /api/v1/cronjobs/{name}", s.handleCronJobByName)
	mux.HandleFunc("POST /api/v1/cronjobs/{name}/run", s.handleRunCronJobNow)
	// Projects — specific static and method-qualified control paths are
	// registered alongside the proxy and {id} wildcard so Go 1.22 ServeMux
	// routes POST .../web/open and POST .../web/close to the control handlers,
	// while GET .../web/open and POST .../web/api/v1/... still reach the proxy.
	mux.HandleFunc("GET /api/v1/projects", s.handleListProjects)
	mux.HandleFunc("POST /api/v1/projects", s.handleCreateProject)
	mux.HandleFunc("GET /api/v1/projects/active", s.handleGetActiveProject)
	mux.HandleFunc("GET /api/v1/projects/events", s.handleProjectEvents)
	mux.HandleFunc("GET /api/v1/projects/web", s.handleListProjectWebInstances)
	mux.HandleFunc("POST /api/v1/projects/{id}/web/open", s.handleOpenProjectWeb)
	mux.HandleFunc("POST /api/v1/projects/{id}/web/close", s.handleCloseProjectWeb)
	mux.HandleFunc("POST /api/v1/projects/{id}/web/ticket", s.handleProjectWebTicket)
	mux.HandleFunc("/api/v1/projects/{id}/web", s.handleProjectWebRedirect)
	mux.HandleFunc("/api/v1/projects/{id}/web/", s.handleProjectWebProxy)
	mux.HandleFunc("GET /api/v1/projects/{id}", s.handleGetProject)
	mux.HandleFunc("DELETE /api/v1/projects/{id}", s.handleDeleteProject)
	mux.HandleFunc("PATCH /api/v1/projects/{id}", s.handleRenameProject)
	mux.HandleFunc("POST /api/v1/projects/{id}/activate", s.handleActivateProject)
	mux.HandleFunc("POST /api/v1/projects/{id}/deactivate", s.handleDeactivateProject)
	mux.HandleFunc("POST /api/v1/projects/{id}/stop", s.handleStopProject)
	mux.HandleFunc("POST /api/v1/projects/{id}/init", s.handleInitProject)
	mux.HandleFunc("POST /api/v1/projects/{id}/open-desktop", s.handleOpenProjectDesktop)
	// IPC topology diagnostics
	mux.HandleFunc("GET /api/v1/ipc/status", s.handleIPCStatus)
	// Instances — remote observation and control
	mux.HandleFunc("GET /api/v1/instances", s.handleListInstances)
	mux.HandleFunc("GET /api/v1/instances/{id}", s.handleGetInstance)
	mux.HandleFunc("GET /api/v1/instances/{id}/stream", s.handleInstanceStream)
	mux.HandleFunc("GET /api/v1/instances/{id}/sessions", s.handleInstanceListSessions)
	mux.HandleFunc("GET /api/v1/instances/{id}/sessions/{sid}", s.handleInstanceGetSession)
	mux.HandleFunc("GET /api/v1/instances/{id}/sessions/{sid}/messages", s.handleInstanceListMessages)
	mux.HandleFunc("GET /api/v1/instances/{id}/sessions/{sid}/stream", s.handleInstanceSessionStream)
	mux.HandleFunc("DELETE /api/v1/instances/{id}/sessions/{sid}/cancel", s.handleInstanceCancelSession)
	mux.HandleFunc("POST /api/v1/instances/{id}/sessions/{sid}/message", s.handleInstanceSendMessage)

	// Design Studio. The status route is unconditional so a client can ask
	// whether the section exists; everything else is registered only when the
	// subsystem is enabled, so a project that never designs anything pays
	// nothing for it.
	mux.HandleFunc("GET /api/v1/design/status", s.handleDesignStatus)
	if s.preview != nil {
		mux.Handle(preview.Prefix, s.preview)
		mux.HandleFunc("GET /api/v1/design/artifacts", s.handleDesignArtifacts)
		mux.HandleFunc("GET /api/v1/design/events", s.handleDesignEvents)
		mux.HandleFunc("GET /api/v1/design/canvas", s.handleDesignCanvas)
		mux.HandleFunc("GET /api/v1/design/artifacts/{id}", s.handleDesignArtifact)
		mux.HandleFunc("GET /api/v1/design/artifacts/{id}/versions", s.handleDesignVersions)
		mux.HandleFunc("POST /api/v1/design/artifacts/{id}/checkout", s.handleDesignCheckout)
		mux.HandleFunc("GET /api/v1/design/artifacts/{id}/nodes", s.handleDesignNodes)
		mux.HandleFunc("POST /api/v1/design/artifacts/{id}/render", s.handleDesignRender)
		mux.HandleFunc("GET /api/v1/design/artifacts/{id}/screenshot", s.handleDesignScreenshot)
		mux.HandleFunc("POST /api/v1/design/artifacts/{id}/export", s.handleDesignExport)
		mux.HandleFunc("GET /api/v1/design/artifacts/{id}/download", s.handleDesignDownload)
		mux.HandleFunc("POST /api/v1/design/artifacts/{id}/apply-system", s.handleDesignSystemApply)
		mux.HandleFunc("POST /api/v1/design/artifacts/{id}/critique", s.handleDesignCritique)
		mux.HandleFunc("GET /api/v1/design/artifacts/{id}/critique", s.handleDesignLatestCritique)
		mux.HandleFunc("GET /api/v1/design/system", s.handleDesignSystem)
		mux.HandleFunc("PUT /api/v1/design/system", s.handleDesignSystemUpdate)
		mux.HandleFunc("GET /api/v1/design/system/examples", s.handleDesignSystemExamples)
		mux.HandleFunc("POST /api/v1/design/system/extract", s.handleDesignSystemExtract)
		mux.HandleFunc("GET /api/v1/design/skills", s.handleDesignSkills)
		mux.HandleFunc("POST /api/v1/design/skills/{name}/install", s.handleDesignSkillInstall)
	}

	// AG-UI protocol adapter (CopilotKit / Generative-UI frontends). Registered
	// only when [AGUI] Enabled is set; it owns its own auth and CORS policy.
	// A dedicated listener (aguiPath empty) serves those routes itself.
	if s.agui != nil && s.aguiPath != "" {
		s.agui.Register(mux)
	}
}

func writeJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

// writeConfigError reports the failure of a configuration write.
//
// A refusal because an extension locked the key is not a server fault and not
// a malformed request: the value is simply not this client's to set. It gets
// 409 Conflict and a stable code so a UI can render the field as managed
// instead of showing a save error. Everything else keeps the status the caller
// chose.
func writeConfigError(w http.ResponseWriter, status int, message string, err error) {
	if errors.Is(err, config.ErrKeyLocked) {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": err.Error(),
			"code":  "config_key_locked",
		})
		return
	}
	writeError(w, status, message)
}
