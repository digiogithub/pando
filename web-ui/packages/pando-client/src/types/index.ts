// Session & Message types (matching backend Go structs)
export interface Session {
  id: string
  parent_session_id?: string
  title: string
  message_count: number
  prompt_tokens: number
  completion_tokens: number
  cache_read_tokens?: number
  cache_creation_tokens?: number
  reasoning_tokens?: number
  cost: number
  created_at: string
  updated_at: string
  /** true when the session has an active background agent run */
  is_running?: boolean
  /** number of agent runs the server accepted for this session (monotonic) */
  run_seq?: number
  /** true while another Pando process (a subagent) runs the session: read-only here */
  busy_elsewhere?: boolean
  /** effective context window for the active model (from live token updates) */
  context_window?: number
  /** true while prompt/completion tokens are a provisional live estimate */
  tokens_estimated?: boolean
  /** first user prompt (≤100 chars) shown on hover for placeholder-titled sessions */
  prompt_preview?: string
}

export interface ContentPart {
  type: 'text' | 'tool_call' | 'tool_result' | 'image' | 'reasoning'
  text?: string
  tool_name?: string
  tool_call_id?: string
  tool_input?: Record<string, unknown>
  tool_result?: string
  is_error?: boolean
  image_url?: string
}

/** Structured model auto mode routing notice (mirrors agent.RoutingInfo). */
export interface RoutingInfo {
  routeId?: string
  model?: string
  matched?: boolean
  probability?: number
  confidence?: number
  reason?: string
  fallbackUsed?: boolean
  errorClass?: string
  routerProvider?: string
  routerModel?: string
  routerLatencyMs?: number
  routerCostUsd?: number
  candidates?: string[]
  kind?: 'routed' | 'no_match' | 'router_unavailable' | 'route_unusable' | 'failover' | string
  notice?: string
}

/** Kept/dropped counts of one source of the context filter. */
export interface ContextFilterCounts {
  kept: number
  dropped: number
}

/** Structured context-filter notice (mirrors agent.ContextFilterInfo). */
export interface ContextFilterInfo {
  kept: number
  dropped: number
  /** Keys: code, kb, events, memory; only sources with candidates are present. */
  bySource?: Record<string, ContextFilterCounts>
  threshold?: number
  latencyMs?: number
  routerProvider?: string
  routerModel?: string
  /** Empty on full success, otherwise `partial:<class>`. */
  reason?: string
  notice?: string
}

/** GET /api/v1/personas/active. The auto fields are absent on older servers. */
export interface ActivePersonaResponse {
  /** manually selected persona, '' when Auto */
  active: string
  /** true when no persona is selected manually and auto-select is enabled */
  auto?: boolean
  /** the persona-selector "use decision model" option is on (only while auto) */
  decisionModel?: boolean
  /** persona auto-selection applied to the session on its last turn */
  applied?: string
  /** decision, llm, sticky or default */
  source?: string
}

export interface Message {
  id: string
  session_id: string
  role: 'user' | 'assistant' | 'system'
  content: ContentPart[]
  model?: string
  created_at: string
  /** Set on client-side routing rows (model auto mode); rendered as a chip. */
  routing?: RoutingInfo
  /** Set on client-side context-filter rows; rendered as a collapsible chip. */
  contextFilter?: ContextFilterInfo
  /** True for client-side generic system notices rendered as a muted row. */
  notice?: boolean
  /** i18n key of a client-side notice whose text is translated at render time. */
  noticeKey?: string
  /** True for user-role harness notices (`<system-update>`); rendered as a muted collapsed row. */
  systemUpdate?: boolean
}

export interface FileNode {
  name: string
  path: string
  is_dir: boolean
  size?: number
  modified?: string
  children?: FileNode[]
}

export interface Tool {
  name: string
  description: string
  input_schema: Record<string, unknown>
}

export interface ServerStatus {
  connected: boolean
  version?: string
  model?: string
}

export interface ServerInfo {
  status: string
  version: string
  startup_mode: string
  parent_instance_id: string
  project_id: string
  project_name: string
  public_base_path: string
}

export interface ChatRequest {
  session_id?: string
  message: string
  model?: string
}

// Tool call kinds (matches backend toolmeta.ToolKind)
export type ToolKind = 'execute' | 'edit' | 'read' | 'search' | 'fetch' | 'think' | 'switch_mode' | 'other'

// Tool call lifecycle status (matches backend toolmeta.ToolCallStatus)
export type ToolCallStatus = 'pending' | 'in_progress' | 'completed' | 'failed'

export interface ToolCallLocation {
  path: string
}

export interface SSEToolCall {
  id: string
  name: string
  input: string
  kind?: ToolKind
  title?: string
  status?: ToolCallStatus
  locations?: ToolCallLocation[]
}

export interface SSEToolCallUpdate {
  id: string
  status?: ToolCallStatus
  kind?: ToolKind
  title?: string
  input?: string
  locations?: ToolCallLocation[]
}

export interface SSEToolResult {
  tool_call_id: string
  name: string
  content: string
  is_error: boolean
  kind?: ToolKind
  title?: string
  status?: ToolCallStatus
  locations?: ToolCallLocation[]
  /** Data URIs of image(s) returned by an image-type tool (e.g. screenshots). */
  images?: string[]
  raw_output?: Record<string, unknown>
  terminal?: {
    terminal_id: string
    exit_code: number
  }
  diff?: {
    file_path: string
    old_string?: string
    new_string?: string
    new_content?: string
  }
}

export interface SSEPlanEntry {
  title: string
  status: string
  active_form?: string
}

export interface GoalStatus {
  objective: string
  status: string
  iteration: number
  maxIterations: number
  progress?: string
  nextStep?: string
  startedAt: number
  completedAt?: number
}

export interface SSEEvent {
  type: 'session' | 'run' | 'content' | 'content_delta' | 'thinking_delta'
      | 'tool_call' | 'tool_call_update' | 'tool_result'
      | 'plan_update' | 'todos_update' | 'goal_status'
      | 'token_usage' | 'permission_request' | 'question_request'
      | 'steering_queued' | 'steering_injected' | 'system_message'
      | 'resurrected' | 'conclusion_queued' | 'conclusion_injected' | 'scheduled_fire'
      | 'error' | 'done'
  session_id?: string
  /** `run` event: sequence of the run this stream is about to deliver */
  run_seq?: number
  content?: string
  message?: string
  error?: string
  tool_call?: SSEToolCall
  tool_call_update?: SSEToolCallUpdate
  tool_result?: SSEToolResult
  plan_entries?: SSEPlanEntry[]
  goal?: GoalStatus
  token_usage?: SSETokenUsage
  permission_request?: PermissionRequest
  question_request?: QuestionRequest
  routing?: RoutingInfo
  context_filter?: ContextFilterInfo
}

// PermissionRequest is a pending tool permission prompt surfaced by the agent
// when a session is not in auto-approve ("auto mode") state.
export interface PermissionRequest {
  id: string
  session_id: string
  tool_name: string
  description?: string
  action?: string
  path?: string
  params?: unknown
  /**
   * Agent's reason, set for sandbox escalations: action "execute_unsandboxed"
   * asks to run a bash command once outside the host sandbox.
   */
  justification?: string
  /** Scope of an "allow for session" answer: "prefix:<words>" or "exact:<command>". */
  grant_key?: string
  require_explicit_approval?: boolean
  /** True when no auto-approve mode can grant the request (sandbox escalation). */
  never_auto_approve?: boolean
}

export type PermissionAction = 'allow' | 'allow_session' | 'deny'

// QuestionRequest is a set of selectable questions the agent asks the user via
// the AskUserQuestion tool. The agent blocks until the user responds.
export interface QuestionRequest {
  id: string
  session_id: string
  questions: QuestionItem[]
}

export interface QuestionItem {
  id: string
  header: string
  question: string
  multi_select: boolean
  options: QuestionOption[]
}

export interface QuestionOption {
  label: string
  description: string
}

// QuestionAnswer is the user's answer to a single question.
export interface QuestionAnswer {
  questionId: string
  selected: string[]
  otherText: string
}

// SSETokenUsage carries a live context-window token update. When estimated is true
// the value is provisional (estimated while tools run) and rendered with a "~".
export interface SSETokenUsage {
  prompt_tokens: number
  completion_tokens: number
  context_window: number
  estimated: boolean
  cache_read_tokens?: number
  cache_creation_tokens?: number
  reasoning_tokens?: number
  cost?: number
}

// Log types
export interface LogEntry {
  id: string
  timestamp: string
  level: 'debug' | 'info' | 'warn' | 'error'
  source: string
  message: string
  details?: string
}

// Snapshot types
export interface Snapshot {
  id: string
  name: string
  session_id: string
  status: 'active' | 'archived' | 'pending'
  created_at: string
  size: number
  files_count: number
}

// Evaluator / self-improvement types
export interface TemplateVariant {
  id: string
  name: string
  /** File path of the variant; empty for the embedded "default" variant. */
  path?: string
  is_default: boolean
  /** Statistics exist but the variant file was removed. */
  missing?: boolean
  times_used: number
  avg_reward: number
  ucb_score: number
}

export interface TemplateSection {
  section: string
  variants: TemplateVariant[]
}

export type SkillStatus = 'pending' | 'approved' | 'rejected'

export interface Skill {
  id: string
  name: string
  description: string
  task_type?: string
  /** Judge confidence when the skill was proposed. */
  confidence: number
  /** Sessions the skill was injected in. */
  uses: number
  /** Review state; only approved skills are injected into prompts. */
  status: SkillStatus
  /** Mean reward of the evaluated sessions the skill was injected in. */
  success_rate: number
  eval_count: number
  judge_model?: string
  source_session?: string
  created?: number
}

// Reward decomposition persisted in session_scores.components (JSON).
export interface EvaluatorPatternHit {
  index: number
  pattern: string
  weight: number
  afterAssistant: boolean
  snippet: string
}

export interface EvaluatorScoreComponents {
  /** score in [0,1] per available component (success, tokens, toolErrors, ...) */
  components?: Record<string, number>
  /** weight applied to each available component */
  weights?: Record<string, number>
  patternHits?: EvaluatorPatternHit[]
  /** explicit user rating ("good" | "bad") that overrode the total */
  feedback?: 'good' | 'bad'
  feedbackNote?: string
  userTurns?: number
  toolCalls?: number
  toolErrors?: number
  cancels?: number
  repeats?: number
  baseline?: number
  /** total before the explicit-feedback override */
  weightedTotal?: number
}

// One row of GET /api/v1/evaluator/sessions.
export interface EvaluatorSessionVariant {
  section: string
  variant: string
}

export interface EvaluatorSessionSkill {
  id: string
  title: string
}

export interface EvaluatorSessionScore {
  id: string
  session_id: string
  template_id?: string
  title?: string
  /** user turns flagged as corrections */
  corrections: number
  pattern_hits: EvaluatorPatternHit[]
  feedback?: 'good' | 'bad'
  feedback_note?: string
  /** prompt variants the session ran with */
  variants: EvaluatorSessionVariant[]
  /** learned skills injected into the session */
  skills: EvaluatorSessionSkill[]
  reward: number
  success_score: number
  efficiency_score: number
  message_count: number
  evaluated_at: number
  components: EvaluatorScoreComponents
  // LLM judge output; null when the judge did not run for this session.
  judge_analysis: EvaluatorJudgeAnalysis | null
  judge_model?: string
  judge_prompt_tokens: number
  judge_completion_tokens: number
}

export interface EvaluatorJudgeAnalysis {
  reasoning: string
  key_points: string[] | null
  new_skill: string
  task_type: string
  confidence: number
}

export interface EvaluatorDailyMetric {
  /** local day, YYYY-MM-DD */
  day: string
  evaluations: number
  avg_reward: number
  judge_calls: number
  judge_prompt_tokens: number
  judge_completion_tokens: number
}

export interface EvaluatorMetrics {
  total_sessions: number
  total_templates: number
  avg_reward: number
  active_skills?: number
  is_enabled?: boolean
  /** last 14 local days, oldest first */
  daily?: EvaluatorDailyMetric[]
  judge_calls?: number
  judge_prompt_tokens?: number
  judge_completion_tokens?: number
  /** one-line doctor warning, empty when healthy */
  problem?: string
}

// GET /api/v1/evaluator/doctor (the text is what `pando evaluator doctor` prints).
export interface EvaluatorDoctor {
  problem: string
  text: string
  report: {
    enabled: boolean
    disabled_reasons?: string[]
    warnings?: string[]
    eligible_sessions: number
    evaluated_sessions: number
    never_evaluated: number
  }
}

// Orchestrator types
export interface OrchestratorToolCall {
  id: string
  name: string
  title: string
  kind: string
  arguments?: Record<string, unknown>
  result?: string
  status: string
  locations?: string[]
  diffs?: Record<string, string>
  started_at: string
  ended_at?: string
}

export interface OrchestratorTask {
  id: string
  name: string
  /** full prompt the task received (name is the truncated form) */
  prompt?: string
  agent: string
  model: string
  /** persona in effect for this delegated/persona-scoped run; empty when unset */
  persona?: string
  /** model the delegated session actually ran with, when known (E2); `model` is the requested one */
  effective_model?: string
  /** persona the delegated session actually ran with, when known (E2); `persona` is the requested one */
  effective_persona?: string
  status: 'running' | 'completed' | 'error' | 'pending'
  progress: number
  tokens: number
  created_at: string
  output?: string
  current_tool?: string
  tool_calls?: OrchestratorToolCall[]
}

// DelegationMetrics mirrors orchestrator.DelegationMetricsSnapshot (item E1):
// process-lifetime counters describing warm-vs-cold routing and parent-loop
// re-entry for delegated tasks.
export interface DelegationMetrics {
  warm_attempts: number
  warm_hits: number
  external_hits: number  // subset of warm_hits served by external (editor-launched) peers (B3)
  warm_failures: number
  cold_fallbacks: number
  cap_rejections: number
  resurrections: number
  live_injections: number
  external_reattach_recovered: number // interrupted external delegations recovered on restart (A2)
  external_reattach_failed: number    // interrupted external delegations that could not be recovered (A2)
  warm_hit_rate: number // 0..1
}

// Provider config types (matching backend ProviderConfigItem)
export interface ProviderConfigItem {
  name: string
  apiKey: string // masked in GET responses (e.g. "••••last4")
  baseUrl: string
  disabled: boolean
}

export interface ProvidersConfigResponse {
  providers: ProviderConfigItem[]
}

// Agent config types (matching backend AgentConfigItem)
export interface AgentConfigItem {
  name: string
  model: string
  maxTokens: number
  resolvedMaxTokens?: number // effective value after auto-budget resolution (read-only)
  reasoningEffort: string
  thinkingMode: string
  autoCompact: boolean
  autoCompactThreshold: number
  // contextControls is false for the auxiliary agents (title, summarizer, task,
  // …), whose token budget is resolved automatically: the UI hides the
  // maxTokens / autoCompact knobs for them.
  contextControls?: boolean
  // useDecisionModel is only reported/sent for persona-selector: when on, the
  // persona is chosen by the model auto mode decision model.
  useDecisionModel?: boolean
}

export interface AgentsConfigResponse {
  agents: AgentConfigItem[]
}

// MCP / LSP config types
export type MCPType = 'stdio' | 'sse' | 'streamable-http'

export interface MCPToolInfo {
  name: string
  description: string
}

export type MCPAuthType = 'none' | 'bearer' | 'basic' | 'header' | 'oauth'

export interface MCPServerOAuthConfig {
  clientID?: string
  // clientSecret is write-only: send a new value to set/replace it, omit or
  // leave empty to keep the one already stored. Never populated on reads.
  clientSecret?: string
  hasClientSecret: boolean
  scopes?: string[]
  redirectURI?: string
  callbackPort?: number
  authServerMetadataURL?: string
}

export interface MCPServerAuthConfig {
  type: MCPAuthType
  // token/password are write-only: send a new value to set/replace it, omit
  // or leave empty to keep the one already stored. Never populated on reads.
  token?: string
  hasToken: boolean
  username?: string
  password?: string
  hasPassword: boolean
  headerName?: string
  oauth?: MCPServerOAuthConfig
}

export interface MCPServerAuthStatus {
  type: string
  hasTokens: boolean
  expired: boolean
  expiresAt?: string
  clientID?: string
  dynamicallyRegistered: boolean
}

export interface MCPServerConfig {
  name: string
  command: string
  args: string[]
  env: string[]
  type: MCPType
  url: string
  headers: Record<string, string>
  running?: boolean
  tools?: MCPToolInfo[]
  auth?: MCPServerAuthConfig
  authStatus?: MCPServerAuthStatus
}

export interface MCPGatewayConfig {
  enabled: boolean
  favorite_threshold: number
  max_favorites: number
  favorite_window_days: number
  decay_days: number
}

export interface LSPConfig {
  language: string
  disabled: boolean
  command: string
  args: string[]
  languages: string[]
  /** Base names handled regardless of extension (Dockerfile, CMakeLists.txt). */
  filenames?: string[]
  autostart?: boolean
}

/** Global on-demand activation knobs. */
export interface LSPActivation {
  autoActivate: boolean
  /** "off" | "edits" | "reads" | "workspace" */
  activateOn: string
  autoInstall: boolean
  /** "auto" | "bun" | "npm" | "off" — package manager used for npm servers */
  runner: string
  startupTimeout: string
  installTimeout: string
}

/** One entry of the language-server catalogue with its live status. */
export interface LSPServerStatus {
  name: string
  description?: string
  command: string
  /** Executable Pando would actually spawn (absolute path). */
  resolvedCommand?: string
  args?: string[]
  languages?: string[]
  filenames?: string[]
  configured: boolean
  optIn: boolean
  disabled: boolean
  autostart: boolean
  /** "installed" | "installable" | "manual" */
  availability: string
  availabilityLabel: string
  reason?: string
  hint?: string
  url?: string
  /** "stopped" | "starting" | "ready" | "error" */
  runState: string
  installing: boolean
}

// Extensions config types
export interface SkillsConfig {
  enabled: boolean
  paths: string[]
}

export interface SkillsCatalogConfig {
  enabled: boolean
  baseUrl: string
  autoUpdate: boolean
  defaultScope: string // "session" | "global" | "project"
}

export interface LuaConfig {
  enabled: boolean
  script_path: string
  timeout: string  // e.g. "30s"
  strict_mode: boolean
  hot_reload: boolean
  log_filtered_data: boolean
}

export interface ExtensionsConfig {
  skills: SkillsConfig
  skillsCatalog: SkillsCatalogConfig
  lua: LuaConfig
}

// Relative reward-component weights (matches backend EvaluatorWeights)
export interface EvaluatorWeights {
  success: number
  tokens: number
  toolErrors: number
  cancels: number
  repetition: number
  turns: number
  endState: number
}

// Evaluator config types (matches backend EvaluatorConfig)
export interface EvaluatorSettingsConfig {
  enabled: boolean
  model: string
  provider: string
  /** legacy: only used when `weights` is unset */
  alphaWeight: number
  /** legacy: only used when `weights` is unset */
  betaWeight: number
  weights?: EvaluatorWeights
  explorationC: number
  minSessionsForUCB: number
  correctionsPatterns: string[]
  maxTokensBaseline: number
  maxSkills: number
  judgePromptTemplate: string
  async: boolean
  idleTimeout?: string
  backfillLimit?: number
  backfillJudge?: boolean
  includeSubagents?: boolean
  contextTrimmer?: {
    enabled: boolean
    minConfidence?: number
  }
  templates?: {
    enabled: boolean
  }
  judge?: {
    highReward?: number
    lowReward?: number
    minTurns?: number
    maxTranscriptTokens?: number
    dailyCalls?: number
    dailyTokens?: number
  }
}

// Skills catalog item (from GET /api/v1/skills/catalog?q=... → skills.sh CatalogSkill)
export interface SkillCatalogItem {
  id: string
  skillId: string
  name: string
  installs: number
  source: string // "owner/repo" GitHub source
}

// Installed skill (from GET /api/v1/skills/installed)
export interface InstalledSkill {
  name: string
  description: string
  version: string
  source: string   // "owner/repo" or "(local)"
  scope: string    // "global" | "project" | "(local)"
  active: boolean  // loaded in running SkillManager
  skillId: string
}

// Project types
export interface Project {
  id: string
  name: string
  path: string
  status: 'running' | 'stopped' | 'error' | 'initializing' | 'missing'
  initialized: boolean
  external?: boolean // running but launched by another application (e.g. an editor in ACP mode)
  delegations?: number // count of delegated agent loops running inside the warm instance
  delegation_spawned?: boolean // instance auto-started by the delegation router (vs user-activated)
  acp_pid?: number
  web_state?: 'starting' | 'running' | 'error' | 'stopped'
  web_port?: number
  web_url?: string
  last_opened?: number
  created_at: number
  updated_at: number
}

export interface ProjectWebInstance {
  project_id: string
  name: string
  path: string
  web_port?: number
  /** Absolute frame-listener URL with a single-use ticket. */
  web_url?: string
  /** Origin of the frame listener the project UI is served from. */
  frame_origin?: string
  pid?: number
  state: 'starting' | 'running' | 'error' | 'stopped'
  started_at: string
  delegations?: number
  error?: string
}

export interface ProjectTab {
  projectId: string
  name: string
  path: string
  state: 'starting' | 'running' | 'error' | 'stopped'
  webUrl?: string
  webPort?: number
  delegations?: number
  openedAt: string
  error?: string
  busy?: boolean
  childTitle?: string
  /**
   * State of the tab's frame on the frame origin: `pending` when a retry was
   * requested, `checking` while a ticket is fetched and the frame origin
   * probed, `ready` once it answered, `unreachable` when the browser cannot
   * reach the frame listener (closed port, refused certificate), `unavailable`
   * when the server has no frame listener.
   */
  frameStatus?: ProjectFrameStatus
  frameOrigin?: string
}

export type ProjectFrameStatus = 'pending' | 'checking' | 'ready' | 'unreachable' | 'unavailable'

// Settings / config types (matching SettingsResponse in handlers_settings.go)
export interface SettingsConfig {
  home_directory: string       // read-only: OS home dir
  working_directory: string    // editable working dir
  default_model: string
  default_provider: string
  theme: string                // combined theme ID: 'pando-light' | 'pando-dark' | etc.
  debug: boolean
  log_file: string
  auto_compact: boolean
  skills_enabled: boolean
  data_directory: string
  show_hidden_files: boolean
  nerd_fonts: boolean
  /** Desktop window: minimise/close go to the tray instead of the taskbar/Dock and quitting. Default false. */
  desktop_tray_on_minimize_close: boolean
  llm_cache_enabled: boolean
  /** Complete model pricing/limits from the models.dev catalog. Default true. */
  models_dev_enabled: boolean
  /** Resize/recompress images to the model's vision tier before sending. Default true. */
  image_auto_resize: boolean
  /** Opt-in Anthropic beta Messages API + Files API (file_id image refs). Default false. */
  image_use_files_api: boolean
  output_filter_enabled: boolean        // RTK-style command-output compression (inverse of Bash.OutputFilterDisabled)
  context_strategy: string              // global compaction strategy: 'compact' | 'recall' | 'hybrid' (per-agent override wins)
  context_budget_tokens: number         // soft context cap in tokens (0 disables)
  tool_result_clearing: boolean         // clear stale tool results past the budget
  caveman_default_mode: string          // output brevity default: '' (off) | 'lite' | 'full' | 'ultra'
  // Remote telemetry: opt-in logs/diagnostics shipping to Better Stack. Off by
  // default and GLOBAL-only (see internal/config.TelemetryConfig).
  telemetry_enabled: boolean
  /** Display format "1234-5678-9012-3456", or "" if telemetry was never enabled. Read-only. */
  telemetry_debug_id: string
  telemetry_min_level: string           // 'debug' | 'info' | 'warn' | 'error'
  /** Whether this build carries a Better Stack ingest token. Read-only; disables the toggle client-side when false. */
  telemetry_available: boolean
  /** Request-only: set to true to replace the debug id with a freshly generated one. Never persisted in store state, never echoed back by the server. */
  telemetry_regenerate_id?: boolean
  evaluator_enabled: boolean
  judge_model: string
  tool_discovery_enabled: boolean
  tool_discovery_mode: string            // 'auto' | 'always' | 'off'
  tool_discovery_max_direct_tools: number
  tool_discovery_search_limit: number
  projects_max_web_instances: number
  projects_web_startup_timeout: string
  // Delegation (mesnada delegated-task conclusions + agent-loop resurrection)
  delegation_enabled: boolean
  delegation_inject_into_live_loop: boolean
  delegation_resurrect_idle_loop: boolean
  delegation_synthesize_fallback: boolean
  delegation_max_resurrections: number
  delegation_max_depth: number                       // deepest delegation level allowed (1 = subagents cannot spawn)
  delegation_allow_nested_subagents: boolean         // false = subagents cannot launch subagents (cap 1)
  delegation_max_concurrent: number
  delegation_resurrection_timeout: string  // e.g. "10m", "1h"
  delegation_reuse_warm_instances: boolean            // route delegated tasks to a warm per-project instance
  delegation_auto_start_warm: boolean                 // auto-start a child instance when none is running
  delegation_warm_idle_timeout: string                // stop idle warm instances after this long ("0" = never)
  delegation_warm_queue_depth: number                 // queue this many delegations for a free warm slot (0 = cold-spawn at cap)
  delegation_allow_external_warm_targets: boolean     // caller opt-in: route delegated tasks to external (editor-launched) peers over IPC
  delegation_accept_delegations: boolean              // target opt-in: accept incoming delegation requests from peers over IPC
  delegation_conclusion_gate: boolean                 // downgrade a "success" conclusion citing artifacts/memory refs that do not exist
  delegation_breaker: boolean                         // refuse a relaunch/retry after repeated failures, an auth blocker or inside a rate-limit cooldown
  delegation_max_task_retries: number                 // consecutive failures tolerated before the breaker trips
  delegation_rate_limit_cooldown: string              // defer a respawn this long after a quota wall (e.g. "5m")
  delegation_recent_success_window: string            // treat a re-run within this window of a success as redundant (e.g. "2m")
  delegation_event_log: boolean                       // record terminal outcomes on disk and deliver them through an acked cursor
  delegation_event_log_max_entries: number            // events retained before the log is compacted
  orchestrator_max_parallel: number                   // tasks in flight at once; over the cap a ready task queues
  orchestrator_max_per_engine: number                 // per-engine in-flight cap (0 = no per-engine limit)
  orchestrator_claim_ttl: string                      // how long a dispatch reservation is held (e.g. "2m")
  orchestrator_dispatch_interval: string              // how often stranded claims are reclaimed and deferred tasks started (e.g. "10s")
  // UI-only fields (not persisted via /api/v1/settings)
  language: string
}

// Tools config (matching ToolsConfigResponse in handlers_config.go)
export interface ToolsConfig {
  fetchEnabled: boolean
  fetchMaxSizeMB: number

  braveSearchEnabled: boolean
  braveApiKey: string

  perplexitySearchEnabled: boolean
  perplexityApiKey: string

  exaSearchEnabled: boolean
  exaApiKey: string

  sourcegraphEnabled: boolean
  sourcegraphToken: string

  context7Enabled: boolean

  browserType: string
  browserExecutable: string
  browserEnabled: boolean
  browserHeadless: boolean
  browserTimeout: number
  browserUserDataDir: string
  browserMaxSessions: number

  desktopEnabled: boolean
  desktopBackend: string
  desktopAllowPhysicalInput: boolean
  desktopMaxNodes: number
  desktopDefaultDepth: number
  desktopActionTimeout: number
  desktopSnapshotTTL: number
  desktopScreenshotScale: number
  desktopAllowedApps: string[]
  desktopDeniedApps: string[]
}

export interface BrowserInstallInfo {
  type: string
  label: string
  executable: string
  userDataDir?: string
}

// Bash config (matching BashConfig in config.go)
export interface BashConfig {
  bannedCommands: string[]
  allowedCommands: string[]
}

// Host command sandbox (matching SandboxConfig in internal/config/config.go).
// Every field is optional: empty means the default (sandbox on,
// workspace-write, network allowed, bash auto-allowed while enforced).
export interface SandboxEnvConfig {
  inherit?: string
  keepSecrets?: boolean
  exclude?: string[]
  keep?: string[]
}

export interface SandboxConfig {
  disabled?: boolean
  mode?: string
  network?: string
  autoAllowBashDisabled?: boolean
  writableRoots?: string[]
  readOnlyRoots?: string[]
  denyPaths?: string[]
  cacheDirsDisabled?: boolean
  useBwrap?: string
  extendTo?: string[]
  allowAutoEscalation?: boolean
  env?: SandboxEnvConfig
}

export interface SandboxCapability {
  backend: string
  version?: string
  enforced: boolean
  reason?: string
  protectsNestedPaths?: boolean
  blocksPorts?: boolean
}

export interface SandboxStatus {
  label: string
  active: boolean
  // full: active without gaps; a partial sandbox keeps the bash prompt.
  full?: boolean
  gaps?: string[]
  enabled: boolean
  mode: string
  network: string
  source: string
  hash: string
}

export interface SandboxPolicyView {
  workspace: string
  writableRoots: string[]
  readableRoots: string[]
  protectedPaths: string[]
  denyPaths: string[]
  extendTo: string[]
  autoAllowBash: boolean
  useBwrap: string
  guardedPorts?: number[]
}

// GET/PUT /api/v1/config/sandbox. PUT takes the `config` object back.
export interface SandboxConfigResponse {
  config: SandboxConfig
  effective: SandboxConfig
  capability: SandboxCapability
  status: SandboxStatus
  policy: SandboxPolicyView
  locked: string[]
  platform: string
  envOverride?: string
}

// Token Optimization config (matching TokenOptimizationConfig in config.go, plus
// the surfaced RTK shell-output filter knobs from BashConfig).
export interface TokenOptimizationConfig {
  readModeDefault: string            // "full" | "auto" | "signatures" | "map"
  readDedupDisabled: boolean
  readModeLearning: boolean
  buildCodeGraph: boolean
  relatedFilesHint: boolean
  savingsLedgerDisabled: boolean
  // Surfaced from Bash (not moved): RTK shell-output compression toggle + extra paths.
  outputFilterEnabled: boolean       // inverse of Bash.OutputFilterDisabled
  outputFilterPaths?: string[]
}

// Aggregated token-savings ledger (Phase 5), matching savings.Report in Go.
export interface SavingsSourceTotal {
  source: string
  events: number
  baseline_tokens: number
  actual_tokens: number
  saved_tokens: number
}

export interface SavingsReport {
  events: number
  baseline_tokens: number
  actual_tokens: number
  saved_tokens: number
  reduction_pct: number
  by_source: SavingsSourceTotal[] | null
  ledgerEnabled: boolean
}

export interface ContainerConfig {
  runtime: string
  image: string
  pull_policy: string
  socket: string
  work_dir: string
  network: string
  read_only: boolean
  user: string
  cpu_limit: string
  mem_limit: string
  pids_limit: number
  no_new_privileges: boolean
  allow_env: string[]
  allow_mounts: string[]
  extra_env: string[]
  extra_mounts: string[]
  embedded_cache_dir: string
  embedded_gc_keep_n: number
}

export interface RuntimeCapability {
  type: string
  available: boolean
  exec: boolean
  fs: boolean
  version?: string
  socket?: string
}

export interface ContainerCapabilitiesResponse {
  runtimes: RuntimeCapability[]
  current: string
}

export interface ContainerSessionInfo {
  sessionId: string
  runtime: string
  containerId?: string
  workDir: string
  createdAt: string
}

export interface ContainerEvent {
  sessionId: string
  runtimeType: string
  containerId?: string
  event: string
  timestamp: string
  details?: string
}

// Services config types (matching backend Go structs)

export interface MesnadaServerConfig {
  host: string
  port: number
}

export interface MesnadaOrchestratorConfig {
  storePath: string
  logDir: string
  enginesDir: string
  maxParallel: number
  defaultEngine: string
  defaultModel: string
  defaultMcpConfig: string
  personaPath: string
  // Subagent engines a delegated task may not use (native Pando engines are never listed).
  disabledEngines?: string[]
}

// Subset of mesnada.delegation edited from the Mesnada settings page. The
// services config round-trips the whole object, so unknown keys are preserved.
export interface MesnadaDelegationConfig {
  maxDepth?: number
  // Unset means true (subagents may launch subagents, capped by maxDepth).
  allowNestedSubagents?: boolean
  [key: string]: unknown
}

export type MesnadaEngineKind = 'native' | 'cli' | 'acp' | 'custom'

// One entry of GET /api/v1/mesnada/engines.
export interface MesnadaEngineStatus {
  name: string
  label: string
  kind: MesnadaEngineKind
  binary: string
  installed: boolean
  path: string
  enabled: boolean
  locked: boolean
}

export interface MesnadaACPServerConfig {
  enabled: boolean
  transports: string[]
  host: string
  port: number
  maxSessions: number
  sessionTimeout: string
  requireAuth: boolean
}

export interface MesnadaACPConfig {
  enabled: boolean
  defaultAgent: string
  autoPermission: boolean
  server: MesnadaACPServerConfig
}

export interface MesnadaTUIConfig {
  enabled: boolean
  webui: boolean
}

export interface MesnadaConfig {
  enabled: boolean
  server: MesnadaServerConfig
  orchestrator: MesnadaOrchestratorConfig
  acp: MesnadaACPConfig
  tui: MesnadaTUIConfig
  delegation?: MesnadaDelegationConfig
}

export interface RemembrancesConfig {
  enabled: boolean
  kb_path: string
  kb_watch: boolean
  kb_auto_import: boolean
  kb_convert_documents: boolean
  kb_wiki_links: boolean
  document_embedding_provider: string
  document_embedding_model: string
  document_embedding_base_url: string
  document_embedding_api_key: string
  code_embedding_provider: string
  code_embedding_model: string
  code_embedding_base_url: string
  code_embedding_api_key: string
  use_same_model: boolean
  chunk_size: number
  chunk_overlap: number
  index_workers: number
  // Context Enrichment
  context_enrichment_enabled: boolean
  context_enrichment_kb_results: number
  context_enrichment_code_results: number
  context_enrichment_code_project: string
  context_enrichment_events_results: number
  context_enrichment_events_subject: string
  context_enrichment_events_last_days: number
  context_enrichment_use_agent_planner: boolean
  context_enrichment_planner_fallback_to_coder: boolean
  context_enrichment_agent_loop_enabled?: boolean
  context_enrichment_agent_loop_timeout_seconds?: number
  context_enrichment_agent_loop_max_chars?: number
  context_enrichment_agent_loop_every_message?: boolean
  context_enrichment_agent_loop_silent?: boolean
  context_enrichment_agent_loop_fallback_disabled?: boolean
  context_enrichment_agent_loop_hidden_in_chat?: boolean
  // Decision-model relevance filter (optional: absent on older servers)
  context_enrichment_decision_filter_enabled?: boolean
  memory_context_decision_filter_enabled?: boolean
  context_enrichment_decision_filter_threshold?: number
  context_enrichment_decision_filter_max_candidates?: number
  context_enrichment_decision_filter_max_candidate_chars?: number
  context_enrichment_decision_filter_allow_hosted?: boolean
  // Memory System
  memory_enabled: boolean
  memory_context_enrichment_enabled: boolean
  memory_context_max_items: number
  memory_context_max_chars: number
  memory_default_ttl_days: number
  memory_gc_interval: string
  memory_auto_capture: boolean
}

export interface CodeProjectInfo {
  project_id: string
  name: string
  root_path: string
  status: string
}

export interface SnapshotsConfig {
  enabled: boolean
  maxSnapshots: number
  maxFileSize: string
  excludePatterns: string[]
  autoCleanupDays: number
}

export interface APIServerConfig {
  enabled: boolean
  host: string
  port: number
  requireAuth: boolean
  basicAuth?: BasicAuthConfig
}

export interface BasicAuthConfig {
  enabled: boolean
  users?: { username: string; password: string }[]
}

export interface ServicesConfig {
  mesnada: MesnadaConfig
  remembrances: RemembrancesConfig
  snapshots: SnapshotsConfig
  server: APIServerConfig
}

export interface CronJob {
  name: string
  schedule: string
  enabled: boolean
  prompt?: string
  engine?: string
  model?: string
  workDir?: string
  tags?: string[]
  timeout?: string
  nextRun?: string
}

export interface CronJobCreate {
  name: string
  schedule: string
  prompt: string
  enabled: boolean
  engine?: string
  model?: string
  workDir?: string
  tags?: string[]
  timeout?: string
}

// Provider Account types
export interface ProviderAccount {
  id: string
  displayName: string
  type: string
  apiKey?: string
  baseUrl?: string
  extraHeaders?: Record<string, string>
  disabled?: boolean
}

export interface ProviderTypeInfo {
  type: string
  displayName: string
  requiresAPIKey: boolean
  requiresBaseUrl: boolean
  supportsOAuth: boolean
  supportsExtraHeaders: boolean
}

export interface ProviderAccountTestResult {
  ok: boolean
  modelCount: number
  error?: string
}

/** One session-scoped scheduled job (cron_create, schedule_wakeup, /loop). */
export interface SessionCron {
  id: string
  schedule: string
  cron?: string
  prompt: string
  recurring: boolean
  reason?: string
  created_at: string
  next_fire: string
  last_fired_at?: string
  expires_at?: string
}

// Skill proposals: pending changes to SKILL.md skills / learned rules that a
// human applies or rejects (GET /api/v1/skills/proposals).
export type SkillProposalKind = 'patch' | 'new_skill' | 'retire'
export type SkillProposalStatus = 'pending' | 'applied' | 'rejected' | 'stale' | 'rolled_back'
export type SkillProposalOrigin = 'judge' | 'user' | 'agent' | 'trigger-eval' | 'sweeper'

export interface SkillProposal {
  id: string
  kind: SkillProposalKind
  skill: string
  skill_path: string
  status: SkillProposalStatus | string
  origin: SkillProposalOrigin | string
  source_session?: string
  model?: string
  confidence?: number
  /** RFC3339 creation time. */
  created: string
  rationale?: string
  /** Unified diff of the change. */
  diff: string
  /** File path of the proposal itself. */
  path: string
}

export interface SkillProposalCount {
  pending: number
  /** Pending proposals created since the user last acknowledged them. */
  new: number
}

export interface SkillProposalApplyResult {
  proposal: SkillProposal
  ledger_id: string
}

// Response of POST /api/v1/evaluator/sessions/{id}/feedback.
export type SessionFeedbackRating = 'good' | 'bad'

export interface SessionFeedbackResult {
  session_id: string
  skipped?: string
  reward: number
  success_score: number
  efficiency_score: number
  user_corrections: number
  message_count: number
  judged?: boolean
}
