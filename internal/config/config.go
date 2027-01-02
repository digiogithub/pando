// Package config manages application configuration from various sources.
package config

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	toml "github.com/pelletier/go-toml/v2"
	"github.com/robfig/cron/v3"
	"gopkg.in/yaml.v3"

	"github.com/digiogithub/pando/internal/auth"
	"github.com/digiogithub/pando/internal/extevents"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/models/modelsdev"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/pkg/product"
	"github.com/spf13/viper"
)

// MCPType defines the type of MCP (Model Control Protocol) server.
type MCPType string

// Supported MCP types
const (
	MCPStdio          MCPType = "stdio"
	MCPSse            MCPType = "sse"
	MCPStreamableHTTP MCPType = "streamable-http"
)

// MCPServer defines the configuration for a Model Control Protocol server.
type MCPServer struct {
	Command string            `json:"command" toml:"Command" yaml:"command"`
	Env     []string          `json:"env" toml:"Env" yaml:"env"`
	Args    []string          `json:"args" toml:"Args" yaml:"args"`
	Type    MCPType           `json:"type" toml:"Type" yaml:"type"`
	URL     string            `json:"url" toml:"URL" yaml:"url"`
	Headers map[string]string `json:"headers" toml:"Headers" yaml:"headers"`
	Timeout string            `json:"timeout,omitempty" toml:"Timeout" yaml:"timeout"`
	// Auth declares static (phase 1) or OAuth (phase 2) authentication for this
	// MCP server. Nil means no authentication beyond whatever is already baked
	// into Headers/Env/Args, preserving pre-existing behavior. See mcp_auth.go.
	Auth *MCPAuth `json:"auth,omitempty" toml:"Auth" yaml:"auth"`
	// Sandbox opts a stdio MCP server into the host sandbox (PurposeMCP)
	// regardless of the global Sandbox.ExtendTo list, for a server whose
	// command is untrusted or handles untrusted input. Ignored for
	// non-stdio (sse/streamable-http) servers, which are network clients,
	// not local processes. Default false: most stdio servers are trusted,
	// already-installed tools that a wrap could break (e.g. one that shells
	// out further); see docs/sandbox-coverage.md.
	Sandbox bool `json:"sandbox,omitempty" toml:"Sandbox" yaml:"sandbox"`
	// NoSandbox keeps a stdio MCP server out of the host sandbox even when the
	// global Sandbox.ExtendTo list covers MCP, for a trusted server that has to
	// inspect its parent process (Xcode's mcpbridge identifies the calling
	// agent by path and code signature, which the sandbox hides). Servers
	// handed over by an ACP client and Xcode's mcpbridge are exempt without it
	// (see SandboxExempt). Ignored for non-stdio servers.
	NoSandbox bool `json:"noSandbox,omitempty" toml:"NoSandbox" yaml:"noSandbox"`
}

type AgentName string

const (
	AgentCoder           AgentName = "coder"
	AgentSummarizer      AgentName = "summarizer"
	AgentTask            AgentName = "task"
	AgentTitle           AgentName = "title"
	AgentCLIAssist       AgentName = "cli-assist"
	AgentPersonaSelector AgentName = "persona-selector"
	AgentContextEnricher AgentName = "context-enricher"
	// AgentFetch answers the fetch tool's prompt parameter over a fetched
	// page. Without a model of its own it follows the summarizer model (see
	// FetchPromptAgent).
	AgentFetch AgentName = "fetch"
)

// KnownAgentNames is the canonical, ordered set of built-in agents. It is the
// single source of truth shared by the TUI settings page, the web-UI config API
// and config validation: any agent entry whose name is not in this set is pruned
// on load (e.g. a malformed legacy "cliassist" key alongside "cli-assist"), and
// both UIs render exactly these agents in this order.
var KnownAgentNames = []AgentName{
	AgentCoder,
	AgentSummarizer,
	AgentTask,
	AgentTitle,
	AgentCLIAssist,
	AgentPersonaSelector,
	AgentContextEnricher,
	AgentFetch,
}

// IsKnownAgent reports whether name is one of the built-in agents.
func IsKnownAgent(name AgentName) bool {
	for _, n := range KnownAgentNames {
		if n == name {
			return true
		}
	}
	return false
}

// CLIAssistConfig defines configuration for the CLI assist mode.
type CLIAssistConfig struct {
	Model   models.ModelID `toml:"Model"`
	Timeout int            `toml:"Timeout"` // seconds, default 30
}

// ThinkingMode controls extended thinking for Anthropic models that support it.
type ThinkingMode string

const (
	ThinkingDisabled ThinkingMode = "disabled"
	ThinkingLow      ThinkingMode = "low"
	ThinkingMedium   ThinkingMode = "medium"
	ThinkingHigh     ThinkingMode = "high"
)

// Agent defines configuration for different LLM models and their token limits.
type Agent struct {
	Model                 models.ModelID `json:"model"`
	MaxTokens             int64          `json:"maxTokens"`
	ReasoningEffort       string         `json:"reasoningEffort"`                                    // For openai models low,medium,high
	ThinkingMode          ThinkingMode   `json:"thinkingMode,omitempty"`                             // For anthropic models: disabled,low,medium,high
	AutoCompact           *bool          `json:"autoCompact,omitempty" toml:"AutoCompact,omitempty"` // per-agent override of the global AutoCompact; nil = inherit the global value
	AutoCompactThreshold  float64        `json:"autoCompactThreshold,omitempty"`                     // 0.0-1.0, default 0.85
	ContextWindowOverride int64          `json:"contextWindowOverride,omitempty"`                    // override model's reported context window (tokens); 0 = use model default
	// UseDecisionModel makes the persona selector pick the persona with a
	// decision model from model auto mode, keeping the agent's own LLM model
	// as the fallback. Only honoured for the persona-selector agent (cleared
	// with a warning on any other agent); default false.
	UseDecisionModel bool `json:"useDecisionModel,omitempty"`
	// MaxSteps caps the model requests of one run (a step is one request, with
	// its tool calls). 0 = default: unlimited for the interactive coder,
	// DefaultUnattendedMaxSteps for non-interactive runs and non-coder agents.
	// Negative = unlimited everywhere. On the final step the model is told to
	// wrap up and tool calls are refused.
	MaxSteps int `json:"maxSteps,omitempty"`
	// CompletionCheck is the single end-of-run check: "off" (default) or
	// "light" (one reminder when the run ends with unfinished todo items).
	CompletionCheck string `json:"completionCheck,omitempty"`
	// RunEndCompactThreshold is the context usage fraction (0.0-1.0) above
	// which a finished run compacts in the background while the prompt cache is
	// warm. 0 = default (0.70); negative disables.
	RunEndCompactThreshold float64 `json:"runEndCompactThreshold,omitempty"`
	// ElapsedNoticeMinutes adds a wall-time <system-update> to long runs every N
	// minutes. 0 = off.
	ElapsedNoticeMinutes int `json:"elapsedNoticeMinutes,omitempty"`
	// ContextStrategy selects how a compaction boundary is built: "compact"
	// (default, LLM summary), "recall" (experimental: deterministic checkpoint
	// plus a verbatim tail, no summarizer call) or "hybrid" (lean LLM summary
	// plus the checkpoint sections). Empty inherits Config.ContextStrategy.
	ContextStrategy string `json:"contextStrategy,omitempty"`
	// ContextBudgetTokens caps the working context in tokens: auto-compaction
	// fires at min(autoCompactThreshold x window, budget). nil inherits
	// Config.ContextBudgetTokens (default DefaultContextBudgetTokens); 0 or a
	// negative value disables the cap (window fraction only).
	ContextBudgetTokens *int64 `json:"contextBudgetTokens,omitempty"`
	// ToolResultClearing replaces old, large tool results in the outgoing
	// request with a short recovery placeholder once the context passes a
	// fraction of the compaction trigger. nil inherits
	// Config.ToolResultClearing (default on). Stored messages are never changed.
	ToolResultClearing *bool `json:"toolResultClearing,omitempty"`
	// NativeServerTools overrides Config.NativeServerTools for this agent
	// (provider-executed web search/fetch, see native_server_tools.go).
	NativeServerTools *NativeServerTools `json:"nativeServerTools,omitempty" toml:"NativeServerTools,omitempty"`
}

// DefaultContextBudgetTokens is the default absolute working-context cap.
// 200k is the classic large window (Claude, GPT-4.1-class long-context
// tiers): models are tuned and evaluated up to it, it keeps every step's input
// bounded on 1M-token models (cost, latency, lost-in-the-middle) and it does
// not change anything on windows up to ~235k, where 85% of the window is
// already below it.
const DefaultContextBudgetTokens int64 = 200_000

// ResolveContextBudgetTokens returns the effective working-context cap in
// tokens for an agent (agent value, then global, then the default), or 0 when
// the cap is disabled.
func ResolveContextBudgetTokens(global *int64, a Agent) int64 {
	v := DefaultContextBudgetTokens
	switch {
	case a.ContextBudgetTokens != nil:
		v = *a.ContextBudgetTokens
	case global != nil:
		v = *global
	}
	if v <= 0 {
		return 0
	}
	return v
}

// NestedContextFilesEnabled reports whether nested project instruction files
// (sub/dir/AGENTS.md) are loaded on demand. Default true.
func (c *Config) NestedContextFilesEnabled() bool {
	if c == nil || c.NestedContextFiles == nil {
		return true
	}
	return *c.NestedContextFiles
}

// ResolveToolResultClearing reports whether client-side tool-result clearing
// is on for an agent (agent value, then global, default true).
func ResolveToolResultClearing(global *bool, a Agent) bool {
	switch {
	case a.ToolResultClearing != nil:
		return *a.ToolResultClearing
	case global != nil:
		return *global
	}
	return true
}

// ContextStrategy values.
const (
	ContextStrategyCompact = "compact"
	ContextStrategyRecall  = "recall"
	ContextStrategyHybrid  = "hybrid"
)

// ResolveContextStrategy returns the effective context strategy for an agent:
// the agent's own value when valid, otherwise the global one, otherwise
// "compact". Unknown values fall back to the next level.
func ResolveContextStrategy(global string, a Agent) string {
	for _, v := range []string{a.ContextStrategy, global} {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case ContextStrategyCompact:
			return ContextStrategyCompact
		case ContextStrategyRecall:
			return ContextStrategyRecall
		case ContextStrategyHybrid:
			return ContextStrategyHybrid
		}
	}
	return ContextStrategyCompact
}

// DefaultUnattendedMaxSteps is the step cap applied to non-interactive runs and
// to non-coder agents when MaxSteps is 0. Unattended runs have no user to
// interrupt a runaway loop, so they get a generous but finite bound.
const DefaultUnattendedMaxSteps = 200

// CompletionCheck values.
const (
	CompletionCheckOff   = "off"
	CompletionCheckLight = "light"
)

// DefaultRunEndCompactThreshold is the usage fraction that triggers background
// compaction when a run ends.
const DefaultRunEndCompactThreshold = 0.70

// ResolveMaxSteps returns the effective step cap of a run; 0 means unlimited.
func ResolveMaxSteps(name AgentName, a Agent, nonInteractive bool) int {
	switch {
	case a.MaxSteps > 0:
		return a.MaxSteps
	case a.MaxSteps < 0:
		return 0
	case nonInteractive || name != AgentCoder:
		return DefaultUnattendedMaxSteps
	}
	return 0
}

// ResolveCompletionCheck returns the normalized completion check mode.
func ResolveCompletionCheck(a Agent) string {
	if strings.EqualFold(strings.TrimSpace(a.CompletionCheck), CompletionCheckLight) {
		return CompletionCheckLight
	}
	return CompletionCheckOff
}

// ResolveRunEndCompactThreshold returns the background-compaction threshold, or
// 0 when disabled.
func ResolveRunEndCompactThreshold(a Agent) float64 {
	switch {
	case a.RunEndCompactThreshold < 0:
		return 0
	case a.RunEndCompactThreshold == 0:
		return DefaultRunEndCompactThreshold
	case a.RunEndCompactThreshold > 1:
		return 1
	}
	return a.RunEndCompactThreshold
}

// Provider defines configuration for an LLM provider.
type Provider struct {
	APIKey   string `json:"apiKey"`
	BaseURL  string `json:"baseURL,omitempty"`
	Disabled bool   `json:"disabled"`
}

// Data defines storage configuration.
type Data struct {
	Directory string `json:"directory,omitempty"`
}

// LSPConfig defines configuration for Language Server Protocol integration.
type LSPConfig struct {
	Disabled bool     `json:"disabled"`
	Command  string   `json:"command"`
	Args     []string `json:"args"`
	Options  any      `json:"options"`
	// Languages is a list of file extensions (e.g. ".go", ".ts") or language IDs
	// this server handles. Used to filter which LSP clients are queried for a
	// given file. If empty, the server is queried for all files.
	Languages []string `json:"languages,omitempty"`
	// Filenames are base names this server handles regardless of extension
	// (e.g. "Dockerfile"). They complement Languages for file types whose
	// suffix carries no information.
	Filenames []string `json:"filenames,omitempty" toml:"Filenames,omitempty"`
	// Autostart, when true, eagerly starts this server at application boot
	// instead of waiting for a file of its language to be edited. Defaults to
	// false: servers are activated lazily on demand (see LSPAutoActivate).
	Autostart bool `json:"autostart,omitempty" toml:"Autostart,omitempty"`
}

// DesktopConfig holds preferences of the native desktop window (pando desktop).
type DesktopConfig struct {
	// TrayOnMinimizeClose sends the window to the system tray (menu bar on
	// macOS) when it is minimised or closed, keeping Pando running. When false
	// (default) minimise goes to the taskbar/Dock and close quits.
	TrayOnMinimizeClose bool `json:"trayOnMinimizeClose,omitempty" toml:"TrayOnMinimizeClose,omitempty"`
}

// TUIConfig defines the configuration for the Terminal User Interface.
type TUIConfig struct {
	Theme string `json:"theme,omitempty"`
	// ShowHiddenFiles controls whether hidden files and directories (dotfiles)
	// are shown in the file tree. Defaults to false (hidden), matching the
	// historical behavior.
	ShowHiddenFiles bool `json:"showHiddenFiles,omitempty"`
	// ChatSidebar controls the info sidebar displayed to the right of the chat
	// in the Chat tab. Accepted values: "auto" (default — show when the
	// terminal is wide enough) or "off" (never show). Unknown values are
	// treated as "auto" for forward compatibility.
	ChatSidebar string `json:"chatSidebar,omitempty"`
	// ChatSidebarMinWidth is the minimum terminal width in columns at which the
	// chat info sidebar becomes visible when ChatSidebar is "auto". When zero
	// or unset the default of 120 columns is used.
	ChatSidebarMinWidth int `json:"chatSidebarMinWidth,omitempty"`
	// NerdFonts controls whether the TUI uses Nerd Font glyphs for icons. These
	// only render correctly when the user's terminal is configured with a
	// patched Nerd Font; otherwise the icons appear as tofu (□). When disabled,
	// the TUI falls back to plain BMP/ASCII symbols that render on any terminal.
	// A nil pointer (the field being absent from config) means enabled, matching
	// the historical default. The env var PANDO_NERD_FONTS=0/1 overrides this.
	NerdFonts *bool `json:"nerdFonts,omitempty"`
}

// NerdFontsEnabled resolves whether the TUI should use Nerd Font glyphs,
// honoring the PANDO_NERD_FONTS environment override first, then the
// TUI.NerdFonts config field, defaulting to true (enabled) when unset.
func (c *Config) NerdFontsEnabled() bool {
	if v, ok := os.LookupEnv("PANDO_NERD_FONTS"); ok {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "0", "false", "no", "off":
			return false
		case "1", "true", "yes", "on":
			return true
		}
	}
	if c != nil && c.TUI.NerdFonts != nil {
		return *c.TUI.NerdFonts
	}
	return true
}

// PermissionsConfig defines runtime permission behavior for local interactive sessions.
type PermissionsConfig struct {
	AutoApproveTools bool `json:"autoApproveTools,omitempty"`
}

// GoalConfig defines execution and safety defaults for goal/autopilot mode.
type GoalConfig struct {
	MaxIterations     int64    `json:"maxIterations,omitempty" toml:"MaxIterations"`
	MaxDuration       string   `json:"maxDuration,omitempty" toml:"MaxDuration"`
	StallIterations   int      `json:"stallIterations,omitempty" toml:"StallIterations"`
	AutoApprove       bool     `json:"autoApprove,omitempty" toml:"AutoApprove"`
	DangerousPatterns []string `json:"dangerousPatterns,omitempty" toml:"DangerousPatterns"`
}

// MesnadaServerConfig holds mesnada HTTP server configuration
type MesnadaServerConfig struct {
	Host string `json:"host,omitempty"`
	Port int    `json:"port,omitempty"`
}

// MesnadaOrchestratorConfig holds orchestrator settings
type MesnadaOrchestratorConfig struct {
	StorePath string `json:"storePath,omitempty"`
	LogDir    string `json:"logDir,omitempty"`
	// EnginesDir is the directory scanned for *.template.yaml custom engine files.
	// Defaults to <dirname(LogDir)>/engines when empty.
	EnginesDir string `json:"enginesDir,omitempty"`
	// MaxParallel caps how many tasks the orchestrator keeps in flight at once
	// (0 = unlimited). Tasks over the cap stay pending and start as slots free
	// up, so a wide fan-out queues instead of spawning without bound.
	MaxParallel int `json:"maxParallel,omitempty"`
	// MaxPerEngine caps in-flight tasks per engine (0 = unlimited), so one
	// engine's fan-out cannot consume every slot — and every one of that
	// provider's rate-limit tokens — while the other engines idle.
	MaxPerEngine int `json:"maxPerEngine,omitempty"`
	// ClaimTTL bounds a dispatch claim: the reservation a dispatcher takes on a
	// ready task so two concurrent readiness evaluations cannot start it twice.
	// A claim that expires without the task starting is reclaimed. Go duration
	// string ("2m").
	ClaimTTL string `json:"claimTtl,omitempty"`
	// DispatchInterval is how often the dispatch tick reclaims stranded claims
	// and starts tasks that a concurrency cap had deferred. Go duration string
	// ("10s").
	DispatchInterval string `json:"dispatchInterval,omitempty"`
	DefaultEngine    string `json:"defaultEngine,omitempty"`
	DefaultModel     string `json:"defaultModel,omitempty"`
	DefaultMCPConfig string `json:"defaultMcpConfig,omitempty"`
	PersonaPath      string `json:"personaPath,omitempty"`
	// DisabledEngines lists subagent engines (e.g. "claude", "copilot") that
	// delegated tasks may not use, so a subagent cannot call an installed CLI by
	// mistake. Pando's own engines (pando, warm-acp, acp-server) can never be
	// disabled and are stripped on load and save. Empty (the default) leaves
	// every engine available.
	DisabledEngines []string `json:"disabledEngines,omitempty"`
}

// NestedSubagentsAllowed reports whether subagents may launch subagents of
// their own (AllowNestedSubagents, default true).
func (d MesnadaDelegationConfig) NestedSubagentsAllowed() bool {
	return d.AllowNestedSubagents == nil || *d.AllowNestedSubagents
}

// EffectiveMaxDepth is the nesting cap actually enforced: MaxDepth (default 3
// when unset), or 1 when nested subagents are disallowed.
func (d MesnadaDelegationConfig) EffectiveMaxDepth() int {
	if !d.NestedSubagentsAllowed() {
		return 1
	}
	if d.MaxDepth <= 0 {
		return defaultDelegationMaxDepth
	}
	return d.MaxDepth
}

// NormalizeMesnadaDisabledEngines canonicalises a disabled-engines list: it
// resolves the claude-code / gemini-cli aliases, lowercases, drops blanks,
// duplicates and Pando's native engines (never disableable), and sorts the
// result. It returns nil when nothing remains so the key is omitted.
func NormalizeMesnadaDisabledEngines(list []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(list))
	for _, raw := range list {
		n := strings.ToLower(strings.TrimSpace(raw))
		switch n {
		case "claude-code":
			n = "claude"
		case "gemini-cli":
			n = "gemini"
		}
		switch n {
		case "", "pando", "warm-acp", "acp-server":
			continue
		}
		if seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

// MesnadaACPServerConfig holds configuration for the ACP server.
type MesnadaACPServerConfig struct {
	Enabled        bool     `json:"enabled,omitempty"`
	Transports     []string `json:"transports,omitempty"` // ["stdio", "http"]
	Host           string   `json:"host,omitempty"`
	Port           int      `json:"port,omitempty"`
	MaxSessions    int      `json:"maxSessions,omitempty"`
	SessionTimeout string   `json:"sessionTimeout,omitempty"`
	RequireAuth    bool     `json:"requireAuth,omitempty"`
}

// MesnadaACPConfig holds ACP agent configuration
type MesnadaACPConfig struct {
	Enabled        bool                   `json:"enabled,omitempty"`
	DefaultAgent   string                 `json:"defaultAgent,omitempty"`
	AutoPermission bool                   `json:"autoPermission,omitempty"`
	Server         MesnadaACPServerConfig `json:"server,omitempty"`
}

// MesnadaTUIConfig holds mesnada TUI settings
type MesnadaTUIConfig struct {
	Enabled bool `json:"enabled,omitempty"`
	WebUI   bool `json:"webui,omitempty"`
}

// MesnadaConfig holds all mesnada integration configuration
type MesnadaConfig struct {
	Enabled      bool                      `json:"enabled,omitempty"`
	Server       MesnadaServerConfig       `json:"server,omitempty"`
	Orchestrator MesnadaOrchestratorConfig `json:"orchestrator,omitempty"`
	ACP          MesnadaACPConfig          `json:"acp,omitempty"`
	TUI          MesnadaTUIConfig          `json:"tui,omitempty"`
	Delegation   MesnadaDelegationConfig   `json:"delegation,omitempty"`
}

// MesnadaDelegationConfig controls the delegated-task conclusion capture and
// agent-loop resurrection feature. It is default-OFF: when Enabled is false the
// orchestrator preserves today's fire-and-forget semantics. No consumer reads
// these flags yet (Phase 0 only persists/loads them).
type MesnadaDelegationConfig struct {
	// Master switch for conclusion capture + re-entry. Off => current behavior.
	Enabled bool `json:"enabled,omitempty"`
	// Case A: inject conclusions into a still-running parent loop.
	InjectIntoLiveLoop bool `json:"injectIntoLiveLoop,omitempty"`
	// Case B: resurrect an idle parent session when a correlated task completes.
	ResurrectIdleLoop bool `json:"resurrectIdleLoop,omitempty"`
	// Synthesize a conclusion when the subagent omits the block.
	SynthesizeFallback bool `json:"synthesizeFallback,omitempty"`
	// MaxResurrections caps resurrections per session per turn-chain.
	MaxResurrections int `json:"maxResurrections,omitempty"`
	// MaxDepth caps delegated-of-delegated nesting (anti-fork-bomb). It is the
	// highest level a delegated task may run at: the main session is level 0, so
	// MaxDepth=1 lets it delegate while its subagents cannot spawn their own.
	// Enforced at spawn time; the spawn/swarm/await tools are hidden from an agent
	// already at the cap.
	MaxDepth int `json:"maxDepth,omitempty"`
	// AllowNestedSubagents lets a subagent launch other subagents (still capped
	// by MaxDepth). When false the effective cap is 1 whatever MaxDepth says: the
	// main session can delegate, subagents cannot. A pointer so "unset" (nil, the
	// default) reads as true while an explicit false survives viper's nested
	// default shadowing and JSON omitempty. Read it via NestedSubagentsAllowed.
	AllowNestedSubagents *bool `json:"allowNestedSubagents,omitempty"`
	// MaxConcurrent caps outstanding correlated tasks per parent. It also bounds
	// the number of concurrent delegated sessions routed to a single warm instance
	// (Phase 7.3): over the cap a delegated task falls back to the cold path.
	MaxConcurrent int `json:"maxConcurrent,omitempty"`
	// ResurrectionTimeout is how long to wait for pending sibling conclusions.
	ResurrectionTimeout string `json:"resurrectionTimeout,omitempty"`
	// ReuseWarmInstances routes a delegated task whose project is known to an
	// already-running ("warm") per-project ACP instance, capturing its conclusion
	// over the wire instead of cold-spawning a CLI subprocess (Phase 7.3). Master
	// switch for warm reuse, default OFF. Requires Enabled.
	ReuseWarmInstances bool `json:"reuseWarmInstances,omitempty"`
	// AutoStartWarmInstance, when true (the default under ReuseWarmInstances),
	// auto-starts a child instance for the project if none is running rather than
	// only reusing an existing one. Set false for reuse-only routing.
	AutoStartWarmInstance bool `json:"autoStartWarmInstance,omitempty"`
	// WarmInstanceIdleTimeout is how long a router-auto-started ("warm") instance
	// may sit with no in-flight delegated sessions before the idle auto-GC stops
	// it (item C1). A Go duration string ("10m"); "0" or empty disables the GC
	// (warm instances then persist until stopped from the Projects panel). Only
	// delegation-spawned, non-active instances are ever GC'd.
	WarmInstanceIdleTimeout string `json:"warmInstanceIdleTimeout,omitempty"`
	// WarmQueueDepth bounds a per-instance FIFO of delegated tasks that wait for a
	// free slot when the warm instance is at MaxConcurrent, instead of cold-spawning
	// a CLI under load (item A3). 0 (the default) preserves the cold-fallback
	// behaviour; a positive value lets up to that many delegations queue before the
	// rest still fall back to the cold path. Only meaningful under ReuseWarmInstances.
	WarmQueueDepth int `json:"warmQueueDepth,omitempty"`
	// AllowExternalWarmTargets lets the orchestrator route a delegated task whose
	// project is served by an EXTERNAL (editor-launched) instance to that peer over
	// the IPC bus (hot-peer delegation, B3), instead of refusing it with
	// ErrExternalInstance and cold-spawning a CLI. Caller-side opt-in, default OFF.
	// The chosen peer must itself have AcceptDelegations enabled, else the caller
	// cold-falls-back. Requires Enabled. We never stop/SIGTERM an external instance;
	// on cancel we best-effort interrupt only the delegated session.
	AllowExternalWarmTargets bool `json:"allowExternalWarmTargets,omitempty"`
	// AcceptDelegations lets THIS instance accept incoming `delegation.run` IPC
	// requests from peer instances and run them in a fresh ephemeral session
	// (hot-peer delegation, B3). Target-side opt-in, default OFF: when false no
	// `delegation.run` handler is active and the instance advertises
	// AcceptsDelegations=false over instance.info, so peers will not route to it.
	AcceptDelegations bool `json:"acceptDelegations,omitempty"`
	// ConclusionGateDisabled turns OFF the anti-hallucination conclusion gate.
	// The gate downgrades a delegated task's "success" conclusion to "partial"
	// (adding a warning, never discarding data) when the artifacts or memory refs
	// it cites cannot be found. Default false = gate ACTIVE whenever Enabled.
	// Inverted so the zero value is the safe behaviour and viper's nested-default
	// shadowing cannot silently disable it.
	ConclusionGateDisabled bool `json:"conclusionGateDisabled,omitempty"`
	// BreakerDisabled turns OFF the delegated-task circuit breaker and respawn
	// guard, which refuse a Relaunch/Retry that reached the consecutive-failure
	// limit, failed on authentication, or is inside a rate-limit cooldown.
	// Default false = breaker ACTIVE. Unlike the flags above the breaker does not
	// require Enabled: it guards the plain task respawn paths too.
	BreakerDisabled bool `json:"breakerDisabled,omitempty"`
	// MaxTaskRetries is how many consecutive failures a task may accumulate
	// before the breaker trips. The count accumulates across retry chains and is
	// reset by any success.
	MaxTaskRetries int `json:"maxTaskRetries,omitempty"`
	// RateLimitCooldown is how long a respawn is deferred after a run failed on a
	// rate limit / quota wall. A Go duration string ("5m").
	RateLimitCooldown string `json:"rateLimitCooldown,omitempty"`
	// RecentSuccessWindow is how long after a success re-running the same task is
	// treated as redundant and refused. A Go duration string ("2m").
	RecentSuccessWindow string `json:"recentSuccessWindow,omitempty"`
	// EventLogDisabled turns OFF the durable delegation event log. With the log
	// on (the default) every terminal task outcome is appended to disk before it
	// is broadcast, and the delegation supervisor consumes it through an acked
	// cursor — so a signal dropped by the non-blocking in-memory bus, or produced
	// while pando was down, is still delivered instead of vanishing. Inverted for
	// the same reason as the flags above. Does not require Enabled.
	EventLogDisabled bool `json:"eventLogDisabled,omitempty"`
	// EventLogMaxEntries bounds how many events are retained; past twice this
	// many the log is compacted to the newest EventLogMaxEntries.
	EventLogMaxEntries int `json:"eventLogMaxEntries,omitempty"`
	// BlackboardMaxEntriesPerSwarm bounds one swarm's shared-blackboard append
	// log. Past it the log is compacted to the newest entries while every key's
	// winning value is kept, so GC never loses a fact the merged view still shows.
	// 0 falls back to the documented default (garbage collection stays on).
	BlackboardMaxEntriesPerSwarm int `json:"blackboardMaxEntriesPerSwarm,omitempty"`
	// BlackboardTTL purges a swarm's blackboard once its newest entry is older
	// than this Go duration string ("168h") — a finished swarm ages out without
	// the board tracking task lifecycle. 0 falls back to the documented default.
	BlackboardTTL string `json:"blackboardTtl,omitempty"`
}

// Documented defaults for the delegation caps/timeout. They are the single
// source of truth shared by setDefaults (viper layer) and
// normalizeMesnadaDelegationDefaults (Go-side fallback). The Go-side fallback is
// required because viper drops nested defaults under mesnada.delegation.* when an
// unrelated sibling key (e.g. [Mesnada].Enabled) is present in a config file —
// the well-known viper nested-default shadowing behaviour. See
// pando/plans/delegation_future_improvements.md item A1.
const (
	defaultDelegationMaxResurrections     = 4
	defaultDelegationMaxDepth             = 3
	defaultDelegationMaxConcurrent        = 8
	defaultDelegationResurrectionTimeout  = "10m"
	defaultDelegationMaxTaskRetries       = 3
	defaultDelegationRateLimitCooldown    = "5m"
	defaultDelegationRecentSuccessWindow  = "2m"
	defaultDelegationEventLogMaxEntries   = 5000
	defaultDelegationBlackboardMaxEntries = 200
	defaultDelegationBlackboardTTL        = "168h"
)

// Documented defaults for the claim-lease dispatcher. They share the same
// shadowing workaround as the delegation defaults above (see
// normalizeMesnadaOrchestratorDefaults).
const (
	defaultOrchestratorMaxParallel      = 5
	defaultOrchestratorClaimTTL         = "2m"
	defaultOrchestratorDispatchInterval = "10s"
)

// ShellConfig defines the configuration for the shell used by the bash tool.
type ShellConfig struct {
	Path string   `json:"path,omitempty"`
	Args []string `json:"args,omitempty"`
}

// BashConfig defines configuration for the bash tool, including command restrictions.
type BashConfig struct {
	// BannedCommands is the list of commands that the bash tool will refuse to execute.
	// If empty, the default built-in list is used.
	BannedCommands []string `json:"bannedCommands,omitempty"`
	// AllowedCommands, when non-empty, removes specific commands from the default banned list.
	AllowedCommands []string `json:"allowedCommands,omitempty"`
	// OutputFilterDisabled turns off RTK-style output compression of command
	// results. The filter is fail-safe and on by default; set this to true to
	// always return raw command output to the model.
	OutputFilterDisabled bool `json:"outputFilterDisabled,omitempty"`
	// OutputFilterPaths lists extra TOML filter files (user-global or project
	// overrides) layered on top of the embedded built-in filters. Earlier paths
	// take precedence; all paths override the built-ins.
	OutputFilterPaths []string `json:"outputFilterPaths,omitempty"`
}

// SkillsConfig defines configuration for skill discovery and prompt injection.
type SkillsConfig struct {
	Enabled bool     `json:"enabled,omitempty"`
	Paths   []string `json:"paths,omitempty"`
}

// SkillsCatalogConfig holds configuration for the skills.sh catalog integration.
type SkillsCatalogConfig struct {
	Enabled      bool   `json:"enabled" yaml:"enabled"`
	BaseURL      string `json:"baseUrl" yaml:"baseUrl"`
	AutoUpdate   bool   `json:"autoUpdate" yaml:"autoUpdate"`
	DefaultScope string `json:"defaultScope" yaml:"defaultScope"` // "global" | "project"
}

// OpenLitConfig holds configuration for OpenLit LLM observability via OTLP
type OpenLitConfig struct {
	Enabled       bool              `json:"enabled" toml:"Enabled"`
	Endpoint      string            `json:"endpoint" toml:"Endpoint"`       // e.g. "http://localhost:4318"
	ServiceName   string            `json:"serviceName" toml:"ServiceName"` // e.g. "pando"
	Insecure      bool              `json:"insecure" toml:"Insecure"`
	CustomHeaders map[string]string `json:"customHeaders,omitempty" toml:"CustomHeaders"`
}

// RemembrancesConfig defines configuration for the remembrances system.
type RemembrancesConfig struct {
	Enabled      bool   `json:"enabled" toml:"Enabled"`
	KBPath       string `json:"kb_path" toml:"KBPath"`
	KBWatch      bool   `json:"kb_watch" toml:"KBWatch"`
	KBAutoImport bool   `json:"kb_auto_import" toml:"KBAutoImport"`
	// KBConvertDocuments enables on-the-fly conversion of rich document formats
	// (docx, pdf, xlsx, pptx, …) found in the KB directory to Markdown before
	// indexing. The indexed document references the original file. Default true.
	KBConvertDocuments bool `json:"kb_convert_documents" toml:"KBConvertDocuments"`
	// KBConvertExtensions optionally overrides the curated set of document
	// extensions (with or without leading dot) that are auto-converted. Empty
	// uses the built-in default set.
	KBConvertExtensions []string `json:"kb_convert_extensions,omitempty" toml:"KBConvertExtensions"`
	// KBWikiLinks enables the [[wiki link]] document graph: links written in KB
	// documents are indexed, and the KB tools report outgoing links, backlinks,
	// related documents and undocumented ("wanted") concepts. Default true; when
	// false nothing is indexed and the tools answer as they did before the graph
	// existed. Already-indexed links survive a disable and light up again on
	// re-enable.
	KBWikiLinks               bool   `json:"kb_wiki_links" toml:"KBWikiLinks"`
	AutoIndexSessions         bool   `json:"auto_index_sessions" toml:"AutoIndexSessions"`
	DocumentEmbeddingProvider string `json:"document_embedding_provider" toml:"DocumentEmbeddingProvider"`
	DocumentEmbeddingModel    string `json:"document_embedding_model" toml:"DocumentEmbeddingModel"`
	// DocumentEmbeddingBaseURL and DocumentEmbeddingAPIKey are used when DocumentEmbeddingProvider is "openai-compatible";
	// for "ollama" a non-empty DocumentEmbeddingBaseURL overrides the ollama provider URL.
	DocumentEmbeddingBaseURL string `json:"document_embedding_base_url" toml:"DocumentEmbeddingBaseURL"`
	DocumentEmbeddingAPIKey  string `json:"document_embedding_api_key" toml:"DocumentEmbeddingAPIKey"`
	CodeEmbeddingProvider    string `json:"code_embedding_provider" toml:"CodeEmbeddingProvider"`
	CodeEmbeddingModel       string `json:"code_embedding_model" toml:"CodeEmbeddingModel"`
	// CodeEmbeddingBaseURL and CodeEmbeddingAPIKey are used when CodeEmbeddingProvider is "openai-compatible";
	// for "ollama" a non-empty CodeEmbeddingBaseURL overrides the ollama provider URL.
	CodeEmbeddingBaseURL string `json:"code_embedding_base_url" toml:"CodeEmbeddingBaseURL"`
	CodeEmbeddingAPIKey  string `json:"code_embedding_api_key" toml:"CodeEmbeddingAPIKey"`
	UseSameModel         bool   `json:"use_same_model" toml:"UseSameModel"`
	ChunkSize            int    `json:"chunk_size" toml:"ChunkSize"`
	ChunkOverlap         int    `json:"chunk_overlap" toml:"ChunkOverlap"`
	IndexWorkers         int    `json:"index_workers" toml:"IndexWorkers"`

	// ContextEnrichment enables pre-prompt KB, events and code search to inject relevant context.
	ContextEnrichmentEnabled        bool   `json:"context_enrichment_enabled" toml:"ContextEnrichmentEnabled"`
	ContextEnrichmentKBResults      int    `json:"context_enrichment_kb_results" toml:"ContextEnrichmentKBResults"`
	ContextEnrichmentCodeResults    int    `json:"context_enrichment_code_results" toml:"ContextEnrichmentCodeResults"`
	ContextEnrichmentCodeProject    string `json:"context_enrichment_code_project" toml:"ContextEnrichmentCodeProject"`
	ContextEnrichmentEventsResults  int    `json:"context_enrichment_events_results" toml:"ContextEnrichmentEventsResults"`
	ContextEnrichmentEventsSubject  string `json:"context_enrichment_events_subject" toml:"ContextEnrichmentEventsSubject"`
	ContextEnrichmentEventsLastDays int    `json:"context_enrichment_events_last_days" toml:"ContextEnrichmentEventsLastDays"`
	// ContextEnrichmentMinScore is the minimum relevance score (0–1) for a result to be included.
	// Results below this threshold are discarded; entire sections are dropped if all results fail.
	ContextEnrichmentMinScore float64 `json:"context_enrichment_min_score" toml:"ContextEnrichmentMinScore"`

	// ContextEnrichmentKBMaxChars limits the number of characters emitted for the KB section.
	// 0 means no limit beyond the individual result truncation.
	ContextEnrichmentKBMaxChars int `json:"context_enrichment_kb_max_chars" toml:"ContextEnrichmentKBMaxChars"`
	// ContextEnrichmentCodeMaxChars limits characters for the Code Index section.
	ContextEnrichmentCodeMaxChars int `json:"context_enrichment_code_max_chars" toml:"ContextEnrichmentCodeMaxChars"`
	// ContextEnrichmentEventsMaxChars limits characters for the Past Session Events section.
	ContextEnrichmentEventsMaxChars int `json:"context_enrichment_events_max_chars" toml:"ContextEnrichmentEventsMaxChars"`
	// ContextEnrichmentTotalMaxChars caps the combined context block (all sections). 0 = unlimited.
	ContextEnrichmentTotalMaxChars int `json:"context_enrichment_total_max_chars" toml:"ContextEnrichmentTotalMaxChars"`

	// ContextEnrichmentUseAgentPlanner enables the LLM-based query planner for context enrichment.
	// When true the agent defined by AgentContextEnricher is called before each retrieval to derive
	// optimised per-source queries from the raw user prompt.
	// When false (default) the heuristic planner is used (no extra LLM call).
	ContextEnrichmentUseAgentPlanner bool `json:"context_enrichment_use_agent_planner" toml:"ContextEnrichmentUseAgentPlanner"`
	// ContextEnrichmentPlannerFallbackToCoder allows the planner to fall back to the coder agent
	// when the dedicated context-enricher agent fails. Defaults to true.
	ContextEnrichmentPlannerFallbackToCoder bool `json:"context_enrichment_planner_fallback_to_coder" toml:"ContextEnrichmentPlannerFallbackToCoder"`

	// ContextEnrichmentAgentLoopEnabled replaces the single-shot retrieval pipeline with a
	// dedicated agent loop that runs on the context-enricher model (Agents["context-enricher"]),
	// independent of the model the user selected for the main agent. The loop can call the
	// memory, knowledge-base and code-index tools iteratively and returns a single enriched
	// context block that is appended to the user prompt; the main agent only sees that block.
	ContextEnrichmentAgentLoopEnabled bool `json:"context_enrichment_agent_loop_enabled" toml:"ContextEnrichmentAgentLoopEnabled"`
	// ContextEnrichmentAgentLoopTimeoutSeconds bounds a single enrichment loop run.
	// 0 uses the default (60s). The main prompt waits for the loop, so keep it short.
	ContextEnrichmentAgentLoopTimeoutSeconds int `json:"context_enrichment_agent_loop_timeout_seconds" toml:"ContextEnrichmentAgentLoopTimeoutSeconds"`
	// ContextEnrichmentAgentLoopMaxChars caps the enriched block produced by the loop.
	// 0 uses the default (6000).
	ContextEnrichmentAgentLoopMaxChars int `json:"context_enrichment_agent_loop_max_chars" toml:"ContextEnrichmentAgentLoopMaxChars"`
	// ContextEnrichmentAgentLoopFallbackDisabled turns off the fallback to the classic
	// search-based enrichment when the loop fails, times out or returns nothing.
	// Inverted flag: the fallback is on by default.
	ContextEnrichmentAgentLoopFallbackDisabled bool `json:"context_enrichment_agent_loop_fallback_disabled" toml:"ContextEnrichmentAgentLoopFallbackDisabled"`
	// ContextEnrichmentAgentLoopEveryMessage runs the loop on every user turn instead of
	// only on the first message of a session. Off by default: one enrichment per session
	// keeps the extra latency and cost bounded, and later turns already have the context
	// in the conversation history.
	ContextEnrichmentAgentLoopEveryMessage bool `json:"context_enrichment_agent_loop_every_message" toml:"ContextEnrichmentAgentLoopEveryMessage"`
	// ContextEnrichmentAgentLoopSilent suppresses the start/end notices shown in the chat
	// while the loop runs. Inverted flag: the notices are shown by default.
	ContextEnrichmentAgentLoopSilent bool `json:"context_enrichment_agent_loop_silent" toml:"ContextEnrichmentAgentLoopSilent"`
	// ContextEnrichmentAgentLoopHiddenInChat stops the loop from being recorded as a child
	// session of the active chat session. Inverted flag: the loop is visible by default,
	// so its tool calls and reasoning can be inspected from the UI.
	ContextEnrichmentAgentLoopHiddenInChat bool `json:"context_enrichment_agent_loop_hidden_in_chat" toml:"ContextEnrichmentAgentLoopHiddenInChat"`

	// ContextEnrichmentDecisionFilterEnabled asks the shared decision model which
	// context-enrichment results are relevant before they are injected. Off by default.
	ContextEnrichmentDecisionFilterEnabled bool `json:"context_enrichment_decision_filter_enabled" toml:"ContextEnrichmentDecisionFilterEnabled"`
	// MemoryContextDecisionFilterEnabled does the same for the memory context block. Off by default.
	MemoryContextDecisionFilterEnabled bool `json:"memory_context_decision_filter_enabled" toml:"MemoryContextDecisionFilterEnabled"`
	// ContextEnrichmentDecisionFilterThreshold is the minimum p(useful) a candidate needs to
	// be kept by the decision-model relevance filter. 0 = default (0.60); valid range (0, 1].
	ContextEnrichmentDecisionFilterThreshold float64 `json:"context_enrichment_decision_filter_threshold" toml:"ContextEnrichmentDecisionFilterThreshold"`
	// ContextEnrichmentDecisionFilterMaxCandidates caps how many candidates per turn are
	// asked to the decision model; the rest are kept unfiltered. 0 = default (32).
	ContextEnrichmentDecisionFilterMaxCandidates int `json:"context_enrichment_decision_filter_max_candidates" toml:"ContextEnrichmentDecisionFilterMaxCandidates"`
	// ContextEnrichmentDecisionFilterMaxCandidateChars caps the text of one candidate sent to
	// the decision model. 0 = default (400).
	ContextEnrichmentDecisionFilterMaxCandidateChars int `json:"context_enrichment_decision_filter_max_candidate_chars" toml:"ContextEnrichmentDecisionFilterMaxCandidateChars"`
	// ContextEnrichmentDecisionFilterAllowHosted lets the relevance filter send snippets to a
	// hosted decision provider (typesafe/custom). Inverted flag: the filter is local-only
	// (ollama) by default, so an absent key and old clients that omit the field keep the safe
	// behaviour. The config file is rewritten from a raw struct on every save, so a
	// "default true" bool would silently flip to false; see DecisionFilterLocalOnly.
	ContextEnrichmentDecisionFilterAllowHosted bool `json:"context_enrichment_decision_filter_allow_hosted" toml:"ContextEnrichmentDecisionFilterAllowHosted"`

	// Memory System — key/value store layered on top of KB with TTL, scoping, and auto-injection.
	MemoryEnabled                  bool     `json:"memory_enabled" toml:"MemoryEnabled"`
	MemoryContextEnrichmentEnabled bool     `json:"memory_context_enrichment_enabled" toml:"MemoryContextEnrichmentEnabled"`
	MemoryContextMaxItems          int      `json:"memory_context_max_items" toml:"MemoryContextMaxItems"`
	MemoryContextMaxChars          int      `json:"memory_context_max_chars" toml:"MemoryContextMaxChars"`
	MemoryDefaultTTLDays           int      `json:"memory_default_ttl_days" toml:"MemoryDefaultTTLDays"`
	MemoryGCInterval               string   `json:"memory_gc_interval" toml:"MemoryGCInterval"`
	MemoryPinnedScopes             []string `json:"memory_pinned_scopes" toml:"MemoryPinnedScopes"`
}

// APIServerConfig holds configuration for the HTTP API server (WebUI backend).
type APIServerConfig struct {
	Enabled     bool            `json:"enabled,omitempty"`
	Host        string          `json:"host,omitempty"`
	Port        int             `json:"port,omitempty"`
	RequireAuth bool            `json:"requireAuth,omitempty"`
	BasicAuth   BasicAuthConfig `json:"basicAuth,omitempty" toml:"BasicAuth"`
}

// BasicAuthConfig guards the HTTP API with username/password credentials when the
// server is reachable from outside the machine. Requests arriving from loopback,
// and servers bound to a loopback address, are never challenged.
type BasicAuthConfig struct {
	Enabled bool            `json:"enabled" toml:"Enabled"`
	Users   []BasicAuthUser `json:"users,omitempty" toml:"Users"`
}

// BasicAuthUser is a single credential pair. Password is plaintext in memory and
// stored age-encrypted (age1: prefix) in the config file.
type BasicAuthUser struct {
	Username string `json:"username" toml:"Username"`
	Password string `json:"password" toml:"Password"`
}

// MCPServerConfig controls which tool groups are exposed when Pando runs as an MCP server.
// Each tool group can be independently enabled or disabled. The settings here serve as
// defaults that can be overridden by CLI flags when running `pando mcp-server`.
type MCPServerConfig struct {
	// Enabled can be checked by other subsystems to know MCP server mode is active.
	Enabled bool `json:"enabled,omitempty" toml:"Enabled"`
	// HttpPort is the port for the HTTP/streamable transport. Default: 9777.
	HttpPort int `json:"httpPort,omitempty" toml:"HttpPort"`
	// HttpHost is the interface to bind the HTTP transport. Default: "localhost".
	HttpHost string `json:"httpHost,omitempty" toml:"HttpHost"`
	// HttpToken is the bearer token clients must present as
	// "Authorization: Bearer <token>" to reach /mcp and /mcp/sse. When empty,
	// the server generates a random token at startup (loopback binds only; see
	// HttpHost) and prints it once to stderr. The field name intentionally ends
	// in "Token" so internal/redact.IsSecretKey masks it from any config dump.
	HttpToken string `json:"httpToken,omitempty" toml:"HttpToken"`
	// HttpAllowedOrigins is the browser-origin allow-list for the HTTP
	// transport's CORS policy. An empty (or absent) list is the safe default:
	// no Access-Control-* headers are emitted and preflight requests are
	// refused, since loopback Go/CLI clients are not browsers and need none.
	HttpAllowedOrigins []string `json:"httpAllowedOrigins,omitempty" toml:"HttpAllowedOrigins"`
	// StdioEnabled enables the stdio transport. Default: true.
	StdioEnabled bool `json:"stdioEnabled,omitempty" toml:"StdioEnabled"`
	// HttpEnabled enables the HTTP/streamable transport. Default: true.
	HttpEnabled bool `json:"httpEnabled,omitempty" toml:"HttpEnabled"`

	// Profile narrows the exposed tools after the group flags are applied:
	// "coder" (default, every enabled tool), "readonly" (no tool that changes
	// local state) or "research" (web, documentation, KB and code search).
	Profile string `json:"profile,omitempty" toml:"Profile"`
	// Permissions decides how permission prompts of MCP clients are answered:
	// "ask" (default: MCP elicitation, denied when the client cannot be
	// asked), "auto" (approve all; only with HTTP on loopback) or "deny".
	Permissions string `json:"permissions,omitempty" toml:"Permissions"`
	// Compact serves three meta-tools (search_tools, describe_tool,
	// call_tool) instead of the whole tool catalog, for small-context agents.
	// HTTP clients can also pick per request with "X-Pando-Tools: compact|full".
	Compact bool `json:"compact,omitempty" toml:"Compact"`

	// FileTools exposes file-system tools (view/read, glob, grep, ls) and optionally
	// write-side tools (write, edit, patch) to MCP clients.
	FileTools MCPServerFileToolsConfig `json:"fileTools,omitempty" toml:"FileTools"`

	// Design exposes the Design Studio tools (design_*).
	Design MCPServerDesignToolsConfig `json:"design,omitempty" toml:"Design"`
	// SystemExecution exposes the bash/shell execution tool to MCP clients.
	SystemExecution MCPServerSystemConfig `json:"systemExecution,omitempty" toml:"SystemExecution"`
	// GatewayExpose re-exports every tool discovered by the MCPGateway so that
	// external agents can reach all connected MCP servers through this Pando instance.
	GatewayExpose MCPServerGatewayExposeConfig `json:"gatewayExpose,omitempty" toml:"GatewayExpose"`
	// SelfImprovement exposes the evaluator/self-improvement agent as MCP tools
	// so external orchestrators can query UCB stats, skills, and trigger evaluation.
	SelfImprovement MCPServerSelfImprovementConfig `json:"selfImprovement,omitempty" toml:"SelfImprovement"`
}

// MCPServerDesignToolsConfig controls Design Studio tool exposure in MCP server
// mode. It only affects MCP exposure: the Design Studio itself is always active
// in the main application.
type MCPServerDesignToolsConfig struct {
	// Enabled exposes the design_* tools to MCP clients. Default: false.
	Enabled bool `json:"enabled,omitempty" toml:"Enabled"`
}

// MCPServerFileToolsConfig controls file-system tool exposure in MCP server mode.
type MCPServerFileToolsConfig struct {
	// Enabled exposes read-only file tools: view, glob, grep, ls. Default: false.
	Enabled bool `json:"enabled,omitempty" toml:"Enabled"`
	// AllowWrite also exposes write-side tools: write, edit, patch. Default: false.
	// Requires Enabled = true.
	AllowWrite bool `json:"allowWrite,omitempty" toml:"AllowWrite"`
}

// MCPServerSystemConfig controls shell/bash tool exposure in MCP server mode.
type MCPServerSystemConfig struct {
	// Enabled exposes the bash execution tool. Default: false.
	Enabled bool `json:"enabled,omitempty" toml:"Enabled"`
	// AllowedCommands is an optional allowlist of shell commands (first token).
	// When non-empty only commands whose first token matches an entry are executed.
	// An empty slice means all commands are permitted.
	AllowedCommands []string `json:"allowedCommands,omitempty" toml:"AllowedCommands"`
}

// MCPServerGatewayExposeConfig controls re-export of MCPGateway tools.
type MCPServerGatewayExposeConfig struct {
	// Enabled re-exports every tool discovered by MCPGateway through this MCP server.
	// Requires MCPGateway.Enabled = true in the main config. Default: false.
	Enabled bool `json:"enabled,omitempty" toml:"Enabled"`
}

// MCPServerSelfImprovementConfig controls self-improvement tool exposure.
type MCPServerSelfImprovementConfig struct {
	// Enabled exposes evaluator tools: get stats, list skills, trigger evaluation.
	// Requires Evaluator.Enabled = true in the main config. Default: false.
	Enabled bool `json:"enabled,omitempty" toml:"Enabled"`
}

// ToolDiscoveryConfig configures dynamic tool discovery and deferred tool selection.
type ToolDiscoveryConfig struct {
	// Enabled activates the tool discovery subsystem. Default: true.
	Enabled bool `json:"enabled,omitempty" toml:"Enabled"`
	// Mode controls when deferred selection activates: "auto" (default), "always", or "off".
	Mode string `json:"mode,omitempty" toml:"Mode"`
	// MaxDirectTools is the tool-count threshold above which auto mode activates. Default: 64.
	MaxDirectTools int `json:"maxDirectTools,omitempty" toml:"MaxDirectTools"`
	// SearchLimit is the default number of results returned by tool_search. Default: 8.
	SearchLimit int `json:"searchLimit,omitempty" toml:"SearchLimit"`
	// NonDeferredTools lists tool names that are always visible regardless of threshold.
	NonDeferredTools []string `json:"nonDeferredTools,omitempty" toml:"NonDeferredTools"`
	// DeferredSources lists source labels whose tools are deferred by default (e.g. "mcp", "lua").
	DeferredSources []string `json:"deferredSources,omitempty" toml:"DeferredSources"`
}

// SessionCronConfig configures session-scoped scheduled prompts (cron_create,
// cron_delete, cron_list, schedule_wakeup and /loop). See docs/session-cron.md.
type SessionCronConfig struct {
	// Enabled turns the feature on. Default true; nil inherits the default.
	Enabled *bool `json:"enabled,omitempty" toml:"Enabled,omitempty"`
}

// SessionCronEnabled reports whether session cron is on: the config switch
// (default true) and the PANDO_DISABLE_SESSION_CRON environment variable, which
// wins when set to 1/true.
func SessionCronEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("PANDO_DISABLE_SESSION_CRON"))) {
	case "1", "true", "yes", "on":
		return false
	}
	cfg := Get()
	if cfg == nil || cfg.SessionCron.Enabled == nil {
		return true
	}
	return *cfg.SessionCron.Enabled
}

// AgentdConfig configures native agentd messaging (send_message, list_agents,
// read_inbox, reply_message, agentd_ask and the agentd task tools) and the
// in-process delivery of incoming messages. The tools exist when Pando is an
// agentd peer: started by agentd (AGENTD_TOKEN set by the daemon) or, with a
// daemon that serves external sessions, registered by Pando itself. See
// docs/agentd.md.
type AgentdConfig struct {
	// Enabled turns native agentd messaging on (tools, delivery, peer
	// registration). Default true; nil inherits the default.
	Enabled *bool `json:"enabled,omitempty" toml:"Enabled,omitempty"`
	// RegisterExternal registers a Pando started by hand (TUI, WebUI,
	// desktop, ACP from an editor) as an agentd peer named
	// pando@<project> when the daemon serves external sessions. Default true;
	// nil inherits the default. Sessions agentd started are peers anyway.
	RegisterExternal *bool `json:"registerExternal,omitempty" toml:"RegisterExternal,omitempty"`
}

// AgentdEnabled reports whether native agentd messaging is allowed: the config
// switch (default true) and the PANDO_DISABLE_AGENTD environment variable,
// which wins when set to 1/true. It does not check whether Pando runs inside
// an agentd session (see agentd.InSession).
func AgentdEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("PANDO_DISABLE_AGENTD"))) {
	case "1", "true", "yes", "on":
		return false
	}
	cfg := Get()
	if cfg == nil || cfg.Agentd.Enabled == nil {
		return true
	}
	return *cfg.Agentd.Enabled
}

// AgentdRegisterExternal reports whether a Pando started by hand may register
// itself as an agentd peer (agentd.registerExternal, default true). It does
// not include AgentdEnabled.
func AgentdRegisterExternal() bool {
	cfg := Get()
	if cfg == nil || cfg.Agentd.RegisterExternal == nil {
		return true
	}
	return *cfg.Agentd.RegisterExternal
}

// DefaultVoiceModel answers voice-profile requests when voice.model is unset.
const DefaultVoiceModel models.ModelID = "copilot.claude-haiku-5.5"

// VoiceConfig configures the "voice" chat request profile. See
// docs/voice-profile.md.
type VoiceConfig struct {
	// Model answers voice requests that do not name a model themselves.
	Model models.ModelID `json:"model,omitempty" toml:"Model,omitempty"`
}

// VoiceModel returns voice.model, or DefaultVoiceModel when it is unset.
func VoiceModel() models.ModelID {
	if cfg := Get(); cfg != nil {
		if id := models.NormalizeModelID(strings.TrimSpace(string(cfg.Voice.Model))); id != "" {
			return id
		}
	}
	return DefaultVoiceModel
}

// MCPGatewayConfig defines configuration for the MCP gateway subsystem.
type MCPGatewayConfig struct {
	Enabled            bool `json:"enabled,omitempty" toml:"Enabled"`
	FavoriteThreshold  int  `json:"favorite_threshold,omitempty" toml:"FavoriteThreshold"`
	MaxFavorites       int  `json:"max_favorites,omitempty" toml:"MaxFavorites"`
	FavoriteWindowDays int  `json:"favorite_window_days,omitempty" toml:"FavoriteWindowDays"`
	DecayDays          int  `json:"decay_days,omitempty" toml:"DecayDays"`
}

// InternalToolsConfig defines configuration for Pando's built-in tool integrations.
type InternalToolsConfig struct {
	// Fetch tool
	FetchEnabled   bool `json:"fetchEnabled,omitempty"`
	FetchMaxSizeMB int  `json:"fetchMaxSizeMB,omitempty"`

	// Google Custom Search

	// Brave Search
	BraveSearchEnabled bool   `json:"braveSearchEnabled,omitempty"`
	BraveAPIKey        string `json:"braveApiKey,omitempty"`

	// Perplexity AI Search
	PerplexitySearchEnabled bool   `json:"perplexitySearchEnabled,omitempty"`
	PerplexityAPIKey        string `json:"perplexityApiKey,omitempty"`

	// Exa AI Search
	ExaSearchEnabled bool   `json:"exaSearchEnabled,omitempty"`
	ExaAPIKey        string `json:"exaApiKey,omitempty"`

	// Sourcegraph code search (token optional — falls back to public API)
	SourcegraphEnabled bool   `json:"sourcegraphEnabled,omitempty"`
	SourcegraphToken   string `json:"sourcegraphToken,omitempty"`

	// Context7 library docs (no API key required)
	Context7Enabled bool `json:"context7Enabled,omitempty"`

	// Browser automation (chromedp)
	BrowserEnabled    bool   `json:"browserEnabled,omitempty" toml:"BrowserEnabled"`
	BrowserType       string `json:"browserType,omitempty" toml:"BrowserType"`
	BrowserExecutable string `json:"browserExecutable,omitempty" toml:"BrowserExecutable"`
	BrowserHeadless   bool   `json:"browserHeadless,omitempty" toml:"BrowserHeadless"`
	BrowserTimeout    int    `json:"browserTimeout,omitempty" toml:"BrowserTimeout"`
	// BrowserUserDataDir is an explicit profile directory for the managed
	// browser. Empty (the default) uses an isolated, persistent Pando-owned
	// profile (BrowserProfileDir). A directory that belongs to the user's own
	// browser profile is only honoured with BrowserUseSystemProfile.
	BrowserUserDataDir string `json:"browserUserDataDir,omitempty" toml:"BrowserUserDataDir"`
	// BrowserUseSystemProfile opts in to driving the user's real browser
	// profile (cookies, logins, extensions): the detected one, or the one
	// named by BrowserUserDataDir. Off by default.
	BrowserUseSystemProfile bool `json:"browserUseSystemProfile,omitempty" toml:"BrowserUseSystemProfile"`
	BrowserMaxSessions      int  `json:"browserMaxSessions,omitempty" toml:"BrowserMaxSessions"`

	// Desktop Controller (accessibility-tree based UI automation, internal/uiauto).
	// OFF by default: it can read and act on the user's whole desktop session.
	DesktopEnabled bool `json:"desktopEnabled,omitempty" toml:"DesktopEnabled"`
	// DesktopBackend selects the accessibility backend: "auto" (platform
	// default), "atspi", "uia", "ax", "cdp" or "null". Only "auto"/"null" are
	// meaningful until the P2-P6 platform backends land.
	DesktopBackend string `json:"desktopBackend,omitempty" toml:"DesktopBackend"`
	// DesktopAllowPhysicalInput lets the ActionResolver fall back to synthetic
	// mouse/keyboard input when a native accessibility action is unsupported
	// or fails. Defaults to true so mutating tools stay useful even against
	// apps with incomplete accessibility support.
	DesktopAllowPhysicalInput bool `json:"desktopAllowPhysicalInput,omitempty" toml:"DesktopAllowPhysicalInput"`
	// DesktopMaxNodes caps how many elements a single desktop_observe/
	// desktop_find response renders, to keep dense apps token-cheap.
	DesktopMaxNodes int `json:"desktopMaxNodes,omitempty" toml:"DesktopMaxNodes"`
	// DesktopDefaultDepth caps how many tree levels desktop_observe descends
	// when the caller does not specify one.
	DesktopDefaultDepth int `json:"desktopDefaultDepth,omitempty" toml:"DesktopDefaultDepth"`
	// DesktopActionTimeout is the default timeout, in seconds, for a single
	// desktop action (click/type/key/scroll/focus/wait).
	DesktopActionTimeout int `json:"desktopActionTimeout,omitempty" toml:"DesktopActionTimeout"`
	// DesktopSnapshotTTL is how long, in seconds, an observed snapshot (and
	// the qualified refs it produced) stays resolvable before STALE_REF.
	DesktopSnapshotTTL int `json:"desktopSnapshotTTL,omitempty" toml:"DesktopSnapshotTTL"`
	// DesktopScreenshotScale downsizes desktop_screenshot output (1.0 = full
	// resolution), on top of the shared imageopt pipeline.
	DesktopScreenshotScale float64 `json:"desktopScreenshotScale,omitempty" toml:"DesktopScreenshotScale"`
	// DesktopAllowedApps, when non-empty, restricts every desktop tool to
	// these app ids/names; anything else is POLICY_DENIED.
	DesktopAllowedApps []string `json:"desktopAllowedApps,omitempty" toml:"DesktopAllowedApps"`
	// DesktopDeniedApps blocks these app ids/names regardless of
	// DesktopAllowedApps.
	DesktopDeniedApps []string `json:"desktopDeniedApps,omitempty" toml:"DesktopDeniedApps"`

	// AskUserQuestion lets the agent ask the user selectable questions mid-task.
	// It is enabled by default; set this to true to remove the tool entirely.
	AskUserQuestionDisabled bool `json:"askUserQuestionDisabled,omitempty" toml:"AskUserQuestionDisabled"`

	// SetupModelSwitchEnabled lets the agent change the model of its own session
	// through the pando_setup tool. It is a positive flag on purpose — unlike the
	// "...Disabled" toggles above, this capability is OFF by default, so the zero
	// value has to mean disabled: switching model changes what the user is billed
	// and how the assistant behaves, and must be opted into explicitly.
	// Reading the active model stays available regardless of this flag.
	SetupModelSwitchEnabled bool `json:"setupModelSwitchEnabled,omitempty" toml:"SetupModelSwitchEnabled"`

	// SetupModelSwitchMaxPerRun caps how many times the model may be switched
	// within a single run, so a confused agent cannot spend the turn hopping
	// between models. 0 selects the built-in default.
	SetupModelSwitchMaxPerRun int `json:"setupModelSwitchMaxPerRun,omitempty" toml:"SetupModelSwitchMaxPerRun"`
}

// SetupModelSwitchEnabled reports whether the agent may change its session's
// model through pando_setup. Disabled whenever configuration is unavailable.
func SetupModelSwitchEnabled() bool {
	cfg := Get()
	if cfg == nil {
		return false
	}
	return cfg.InternalTools.SetupModelSwitchEnabled
}

// SetupModelSwitchMaxPerRun returns the configured cap on model switches per
// run, or fallback when it is unset.
func SetupModelSwitchMaxPerRun(fallback int) int {
	cfg := Get()
	if cfg == nil || cfg.InternalTools.SetupModelSwitchMaxPerRun <= 0 {
		return fallback
	}
	return cfg.InternalTools.SetupModelSwitchMaxPerRun
}

// LuaConfig defines configuration for the Lua scripting engine.
type LuaConfig struct {
	Enabled         bool   `json:"enabled,omitempty" toml:"Enabled"`
	ScriptPath      string `json:"script_path,omitempty" toml:"ScriptPath"`
	Timeout         string `json:"timeout,omitempty" toml:"Timeout"` // e.g. "5s"
	StrictMode      bool   `json:"strict_mode,omitempty" toml:"StrictMode"`
	HotReload       bool   `json:"hot_reload,omitempty" toml:"HotReload"`
	LogFilteredData bool   `json:"log_filtered_data,omitempty" toml:"LogFilteredData"`
}

// SnapshotsConfig defines configuration for the session snapshot system.
type SnapshotsConfig struct {
	Enabled         bool     `json:"enabled,omitempty"`
	MaxSnapshots    int      `json:"maxSnapshots,omitempty"`
	MaxFileSize     string   `json:"maxFileSize,omitempty"`     // e.g. "10MB"
	ExcludePatterns []string `json:"excludePatterns,omitempty"` // e.g. ["*.log", "node_modules/"]
	AutoCleanupDays int      `json:"autoCleanupDays,omitempty"`
}

// PersonaAutoSelectConfig configures automatic persona selection for the main session.
// When enabled, a lite model analyses each user prompt and prepends the most relevant
// persona's content before the message is sent to the main conversation model.
type PersonaAutoSelectConfig struct {
	// Enabled activates automatic persona selection. Default: false.
	Enabled bool `json:"enabled,omitempty"`
	// PersonaPath is the directory containing persona .md files.
	// When empty, falls back to mesnada.orchestrator.personaPath.
	PersonaPath string `json:"personaPath,omitempty"`
}

// TaskPatternConfig maps a regex pattern to a task type label.
type TaskPatternConfig struct {
	// Pattern is a regular expression matched against the user's first message (case-insensitive).
	Pattern string `toml:"pattern" json:"pattern"`
	// TaskType is the label returned when the pattern matches (e.g. "debug", "refactor").
	TaskType string `toml:"taskType" json:"taskType"`
}

// ContextTrimmerConfig controls the optional per-session tool-filtering LLM call.
// It is opt-in and additionally requires evaluator.enabled.
type ContextTrimmerConfig struct {
	// Enabled makes one cheap LLM call on the first message of a session to pick
	// the relevant tools. Default: false (it adds latency and cost per session).
	Enabled bool `toml:"enabled" json:"enabled"`
	// MinConfidence is the confidence below which the profile is ignored and all
	// tools are kept. Default: 0.7.
	MinConfidence float64 `toml:"minConfidence" json:"minConfidence,omitempty"`
}

// EvaluatorWeights are the relative weights of the reward components. The total
// reward is the weighted mean of the components available for a session, so
// weights only need to be proportional. All-zero means "unset": the legacy
// alphaWeight/betaWeight keys are then used for success/tokens and the
// remaining components take DefaultEvaluatorWeights (see ResolvedWeights).
type EvaluatorWeights struct {
	// Success weighs the (correction-derived) task success score.
	Success float64 `toml:"success" json:"success"`
	// Tokens weighs token efficiency against the recent-sessions baseline.
	Tokens float64 `toml:"tokens" json:"tokens"`
	// ToolErrors weighs the share of tool calls that did not return an error.
	ToolErrors float64 `toml:"toolErrors" json:"toolErrors"`
	// Cancels weighs the absence of cancelled runs.
	Cancels float64 `toml:"cancels" json:"cancels"`
	// Repetition weighs the absence of repeated identical tool calls.
	Repetition float64 `toml:"repetition" json:"repetition"`
	// Turns weighs the number of user turns needed to finish.
	Turns float64 `toml:"turns" json:"turns"`
	// EndState weighs whether the session did not end right after an error.
	EndState float64 `toml:"endState" json:"endState"`
	// Goal weighs the outcome of a /goal run in the session (completed,
	// blocked, stalled, failed, timeout). 0 uses the default weight even when
	// the other weights are set explicitly (configs written before this
	// component existed); a negative value disables the component.
	Goal float64 `toml:"goal" json:"goal"`
}

// IsZero reports whether no weight is set.
func (w EvaluatorWeights) IsZero() bool { return w == EvaluatorWeights{} }

// DefaultEvaluatorWeights are the weights used for the components a user has
// not configured explicitly.
func DefaultEvaluatorWeights() EvaluatorWeights {
	return EvaluatorWeights{
		Success:    0.5,
		Tokens:     0.15,
		ToolErrors: 0.1,
		Cancels:    0.05,
		Repetition: 0.05,
		Turns:      0.05,
		EndState:   0.1,
		Goal:       defaultGoalWeight,
	}
}

// defaultGoalWeight is the reward weight of a /goal outcome. It is high: an
// explicit completion or blocker is the strongest success signal there is.
const defaultGoalWeight = 0.5

// ResolvedWeights returns the effective reward weights. When Weights is unset
// the legacy AlphaWeight/BetaWeight keys become the success/tokens weights
// (defaults 0.8/0.2) and the other components use their defaults, so existing
// configs migrate without edits.
func (c EvaluatorConfig) ResolvedWeights() EvaluatorWeights {
	if !c.Weights.IsZero() {
		w := c.Weights
		if w.Goal == 0 {
			w.Goal = defaultGoalWeight
		}
		return w
	}
	w := DefaultEvaluatorWeights()
	w.Success, w.Tokens = 0.8, 0.2
	if c.AlphaWeight != 0 {
		w.Success = c.AlphaWeight
	}
	if c.BetaWeight != 0 {
		w.Tokens = c.BetaWeight
	}
	return w
}

// JudgeConfig gates and bounds the LLM judge (evaluator.judge.*). A zero value
// makes the evaluator fall back to the defaults documented per field.
type JudgeConfig struct {
	// HighReward: the judge runs only for sessions whose reward is >= this.
	// Default: 0.8.
	HighReward float64 `toml:"highReward" json:"highReward"`
	// LowReward: the judge also runs for sessions whose reward is <= this.
	// Rewards between the two bands are not decisive and skip the judge.
	// Default: 0.3.
	LowReward float64 `toml:"lowReward" json:"lowReward"`
	// MinTurns is the minimum number of user turns for a judge call. Default: 4.
	MinTurns int `toml:"minTurns" json:"minTurns"`
	// MaxTranscriptTokens caps the judge prompt (head + tail of the transcript,
	// middle elided). Default: 6000.
	MaxTranscriptTokens int `toml:"maxTranscriptTokens" json:"maxTranscriptTokens"`
	// DailyCalls is the max judge calls per local day. 0 = unlimited (the viper
	// default is 20).
	DailyCalls int `toml:"dailyCalls" json:"dailyCalls"`
	// DailyTokens is the max estimated judge tokens (prompt + completion) per
	// local day. 0 = unlimited (the viper default is 200000).
	DailyTokens int64 `toml:"dailyTokens" json:"dailyTokens"`
}

// IsZero reports whether no judge setting was provided.
func (j JudgeConfig) IsZero() bool { return j == JudgeConfig{} }

// EvaluatorConfig controls the self-improvement evaluation loop.
type EvaluatorConfig struct {
	// Enabled activates the evaluation loop. Default: false (opt-in).
	Enabled bool `toml:"enabled" json:"enabled"`
	// Model is the cheap/fast model used for LLM-as-Judge evaluation.
	Model models.ModelID `toml:"model" json:"model"`
	// Provider specifies which LLM provider to use for the judge model.
	Provider string `toml:"provider" json:"provider"`
	// AlphaWeight is the legacy weight of task success. Only used when Weights
	// is unset (then it becomes Weights.Success). Default: 0.8.
	AlphaWeight float64 `toml:"alphaWeight" json:"alphaWeight"`
	// BetaWeight is the legacy weight of token efficiency. Only used when Weights
	// is unset (then it becomes Weights.Tokens). Default: 0.2.
	BetaWeight float64 `toml:"betaWeight" json:"betaWeight"`
	// Weights are the per-component reward weights (see EvaluatorWeights).
	Weights EvaluatorWeights `toml:"weights" json:"weights"`
	// ExplorationC is the UCB1 exploration factor. Default: 1.41 (sqrt(2)).
	ExplorationC float64 `toml:"explorationC" json:"explorationC"`
	// MinSessionsForUCB is the min evaluated sessions before UCB activates. Default: 5.
	MinSessionsForUCB int `toml:"minSessionsForUCB" json:"minSessionsForUCB"`
	// CorrectionsPatterns are regex patterns that indicate user corrections.
	CorrectionsPatterns []string `toml:"correctionsPatterns" json:"correctionsPatterns"`
	// MaxTokensBaseline is the rolling window size for token efficiency. Default: 50.
	MaxTokensBaseline int `toml:"maxTokensBaseline" json:"maxTokensBaseline"`
	// MaxSkills is the max active skills in the library. Default: 100.
	MaxSkills int `toml:"maxSkills" json:"maxSkills"`
	// JudgePromptTemplate is optional path to a custom judge prompt template.
	JudgePromptTemplate string `toml:"judgePromptTemplate" json:"judgePromptTemplate"`
	// Async runs evaluation in background after session end. Default: true.
	Async bool `toml:"async" json:"async"`
	// IdleTimeout is how long a session must be idle (no new message) before the
	// idle sweeper evaluates it, as a Go duration string. Default: "30m".
	IdleTimeout string `toml:"idleTimeout" json:"idleTimeout,omitempty"`
	// BackfillLimit bounds how many unevaluated historical sessions the startup
	// backfill evaluates per run. Default: 50. Negative disables the backfill.
	BackfillLimit int `toml:"backfillLimit" json:"backfillLimit,omitempty"`
	// BackfillJudge runs the LLM judge during startup backfill. Default: false.
	BackfillJudge bool `toml:"backfillJudge" json:"backfillJudge,omitempty"`
	// IncludeSubagents also evaluates delegated (child) sessions. Default: false.
	IncludeSubagents bool `toml:"includeSubagents" json:"includeSubagents,omitempty"`
	// TaskPatterns maps regex patterns to task type labels for ClassifyTask.
	// Evaluated in order; first match wins. Falls back to "general" if none match.
	TaskPatterns []TaskPatternConfig `toml:"taskPatterns" json:"taskPatterns,omitempty"`
	// ContextTrimmer configures the opt-in pre-session tool filter. Default: off.
	ContextTrimmer ContextTrimmerConfig `toml:"contextTrimmer" json:"contextTrimmer"`
	// Judge gates and bounds the LLM judge (decisive sessions only, transcript
	// cap, daily budget).
	Judge JudgeConfig `toml:"judge" json:"judge"`
	// Templates configures prompt template variant selection.
	Templates TemplatesConfig `toml:"templates" json:"templates"`
	// NewSkillMinSessions is how many distinct judged sessions must yield the
	// same lesson (same task type, similar rule) before it is proposed as a new
	// SKILL.md for review. Default 3; negative disables the promotion.
	NewSkillMinSessions int `toml:"newSkillMinSessions" json:"newSkillMinSessions,omitempty"`
}

// TemplatesConfig configures the A/B selection of human-authored prompt
// template variants (.pando/prompts/variants/<section>/<variant>.md.tpl).
type TemplatesConfig struct {
	// Enabled is the kill switch for variant selection. Default: true; it is
	// inert unless a variants directory with variant files exists, and it also
	// requires evaluator.enabled.
	Enabled bool `toml:"enabled" json:"enabled"`
}

// ACPConfig defines the configuration for the ACP (Agent Client Protocol) stdio server.
// This controls how Pando behaves when launched as a subprocess by editors like VS Code, Zed, or JetBrains.
type ACPConfig struct {
	// Enabled controls whether the ACP server mode is available. Default: true.
	Enabled bool `toml:"enabled" json:"enabled,omitempty"`
	// MaxSessions limits the number of concurrent ACP sessions. Default: 10.
	MaxSessions int `toml:"max_sessions" json:"max_sessions,omitempty"`
	// IdleTimeout is the duration before an idle session is cleaned up. Default: "30m".
	IdleTimeout string `toml:"idle_timeout" json:"idle_timeout,omitempty"`
	// LogLevel controls logging verbosity for the ACP server. Default: "info".
	LogLevel string `toml:"log_level" json:"log_level,omitempty"`
	// AutoPermission enables automatic approval of tool permission requests.
	// Set to true for CI/batch environments. Default: false.
	AutoPermission bool `toml:"auto_permission" json:"auto_permission,omitempty"`
}

// ParseMaxFileSize parses the MaxFileSize string to bytes.
// Supports suffixes: KB, MB, GB (case-insensitive). Default is 10MB.
func (c *SnapshotsConfig) ParseMaxFileSize() int64 {
	const defaultSize int64 = 10 * 1024 * 1024 // 10MB
	if c.MaxFileSize == "" {
		return defaultSize
	}
	s := strings.ToUpper(strings.TrimSpace(c.MaxFileSize))
	multipliers := []struct {
		suffix string
		factor int64
	}{
		{"GB", 1024 * 1024 * 1024},
		{"MB", 1024 * 1024},
		{"KB", 1024},
	}
	for _, m := range multipliers {
		if strings.HasSuffix(s, m.suffix) {
			numStr := strings.TrimSuffix(s, m.suffix)
			n, err := strconv.ParseInt(strings.TrimSpace(numStr), 10, 64)
			if err != nil {
				return defaultSize
			}
			return n * m.factor
		}
	}
	// Plain bytes
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return defaultSize
	}
	return n
}

// ProjectsConfig controls the multi-project management feature.
type ProjectsConfig struct {
	// Enabled activates the Projects feature. Default: true.
	Enabled bool `json:"enabled,omitempty" toml:"Enabled"`
	// AutoRestore re-activates the last active project on startup. Default: false.
	AutoRestore bool `json:"autoRestore,omitempty" toml:"AutoRestore"`
	// MaxProjects limits how many projects can be registered. 0 means no limit. Default: 20.
	MaxProjects int `json:"maxProjects,omitempty" toml:"MaxProjects"`
	// MaxWebInstances limits how many background WebUI project children may run
	// at once. 0 means unlimited. Default: 6.
	MaxWebInstances int `json:"maxWebInstances,omitempty" toml:"MaxWebInstances"`
	// WebStartupTimeout bounds how long the project manager waits for a spawned
	// background WebUI child to pass the health+token handshake. Go duration
	// string. Default: "20s".
	WebStartupTimeout string `json:"webStartupTimeout,omitempty" toml:"WebStartupTimeout"`
}

// CronJob defines a scheduled prompt execution.
type CronJob struct {
	Name     string   `json:"name,omitempty" toml:"Name"`
	Schedule string   `json:"schedule,omitempty" toml:"Schedule"`
	Prompt   string   `json:"prompt,omitempty" toml:"Prompt"`
	Enabled  bool     `json:"enabled,omitempty" toml:"Enabled"`
	Engine   string   `json:"engine,omitempty" toml:"Engine"`
	Model    string   `json:"model,omitempty" toml:"Model"`
	WorkDir  string   `json:"workDir,omitempty" toml:"WorkDir"`
	Tags     []string `json:"tags,omitempty" toml:"Tags"`
	Timeout  string   `json:"timeout,omitempty" toml:"Timeout"`
}

// CronJobsConfig controls scheduled Mesnada runs.
type CronJobsConfig struct {
	Enabled bool      `json:"enabled,omitempty" toml:"Enabled"`
	Jobs    []CronJob `json:"jobs,omitempty" toml:"Jobs"`
}

// LLMCacheConfig controls whether LLM prompt caching is enabled.
// Currently has real effect only on Anthropic (removes CacheControl headers).
// OpenAI and Gemini use server-side automatic caching that cannot be disabled via API.
type LLMCacheConfig struct {
	Enabled bool `json:"enabled" toml:"Enabled"`
}

// ContainerConfig controls container runtime isolation for tool execution.
// When Runtime is empty or "host" behaviour is identical to the pre-container default.
type ContainerConfig struct {
	// Runtime selects the execution backend: host|docker|podman|embedded|auto.
	// Default "host" keeps existing behaviour unchanged.
	Runtime          string   `toml:"runtime" json:"runtime"`
	Image            string   `toml:"image" json:"image"`
	PullPolicy       string   `toml:"pull_policy" json:"pull_policy"` // always|never|if-not-present
	Socket           string   `toml:"socket" json:"socket"`           // override docker/podman socket path
	WorkDir          string   `toml:"work_dir" json:"work_dir"`       // working directory inside container
	Network          string   `toml:"network" json:"network"`         // default: "none"
	ReadOnly         bool     `toml:"read_only" json:"read_only"`     // mount root fs read-only
	User             string   `toml:"user" json:"user"`               // non-root user inside container
	CPULimit         string   `toml:"cpu_limit" json:"cpu_limit"`
	MemLimit         string   `toml:"mem_limit" json:"mem_limit"`
	PidsLimit        int64    `toml:"pids_limit" json:"pids_limit"`
	NoNewPrivileges  bool     `toml:"no_new_privileges" json:"no_new_privileges"`
	AllowEnv         []string `toml:"allow_env" json:"allow_env"`
	AllowMounts      []string `toml:"allow_mounts" json:"allow_mounts"`
	ExtraEnv         []string `toml:"extra_env" json:"extra_env"`
	ExtraMounts      []string `toml:"extra_mounts" json:"extra_mounts"`
	EmbeddedCacheDir string   `toml:"embedded_cache_dir" json:"embedded_cache_dir"`
	EmbeddedGCKeepN  int      `toml:"embedded_gc_keep_n" json:"embedded_gc_keep_n"`
}

// SandboxConfig controls the host command sandbox (internal/sandbox) that
// confines agent-driven child processes such as the bash tool's shell.
//
// The zero value means ON: workspace-write mode, network allowed, bash
// auto-approved while the sandbox is actually enforced. Every default-on
// switch is therefore modelled as a Disabled flag or a string where empty
// means the default, because booleans are omitempty (the
// Bash.OutputFilterDisabled precedent).
//
// Precedence, highest first: an enterprise overlay lock on a sandbox.* path,
// the PANDO_SANDBOX environment variable (applied by sandbox.Resolve), the
// project-local config file, the global config file, the defaults above.
//
// A project-local file (.pando.toml/.pando.json found for the working
// directory) may only TIGHTEN the global value, never loosen it: it cannot set
// Disabled, choose a looser Mode, open the network, re-enable auto-allow,
// allow auto-escalation, keep secrets in the child environment, or add
// WritableRoots/ReadOnlyRoots outside the workspace. Those project values are
// dropped at load time (see tightenSandboxConfig). UpdateSandbox therefore
// persists to the GLOBAL config file, so a UI toggle is never silently
// discarded on the next load.
type SandboxConfig struct {
	// Disabled turns the sandbox off entirely (the UI toggle). Zero value = on.
	Disabled bool `json:"disabled,omitempty" toml:"Disabled,omitempty"`
	// Mode is "" (== "workspace-write") | "read-only" | "strict" | "off".
	Mode string `json:"mode,omitempty" toml:"Mode,omitempty"`
	// Network is "" (== "allowed") | "restricted". read-only and strict
	// always restrict the network regardless of this value.
	Network string `json:"network,omitempty" toml:"Network,omitempty"`
	// AutoAllowBashDisabled keeps the bash permission prompt even while the
	// sandbox is enforced. Zero value = auto-allow on.
	AutoAllowBashDisabled bool `json:"autoAllowBashDisabled,omitempty" toml:"AutoAllowBashDisabled,omitempty"`
	// WritableRoots are extra writable directories (absolute, ~ or relative to
	// the workspace).
	WritableRoots []string `json:"writableRoots,omitempty" toml:"WritableRoots,omitempty"`
	// ReadOnlyRoots are extra readable directories used by the strict mode.
	ReadOnlyRoots []string `json:"readOnlyRoots,omitempty" toml:"ReadOnlyRoots,omitempty"`
	// DenyPaths are denied for both read and write (globs allowed).
	DenyPaths []string `json:"denyPaths,omitempty" toml:"DenyPaths,omitempty"`
	// CacheDirsDisabled drops the dependency-cache allowlist (Go build/module
	// cache, npm, pnpm, yarn, pip, cargo, bun, ~/.cache) from the writable
	// roots. Zero value = caches writable.
	CacheDirsDisabled bool `json:"cacheDirsDisabled,omitempty" toml:"CacheDirsDisabled,omitempty"`
	// UseBwrap is "" (== "auto") | "always" | "never" (Linux only).
	UseBwrap string `json:"useBwrap,omitempty" toml:"UseBwrap,omitempty"`
	// ExtendTo lists extra spawn sites to wrap besides the bash tool:
	// "acp-terminals", "skills", "mcp", "subagents". It is additive: the
	// default set (acp-terminals, skills) is always included.
	ExtendTo []string `json:"extendTo,omitempty" toml:"ExtendTo,omitempty"`
	// AllowAutoEscalation lets a sandbox-denied command be retried
	// unsandboxed without an explicit approval. Zero value = never.
	AllowAutoEscalation bool `json:"allowAutoEscalation,omitempty" toml:"AllowAutoEscalation,omitempty"`
	// Env controls how the child environment is scrubbed.
	Env SandboxEnvConfig `json:"env,omitempty" toml:"Env,omitempty"`
}

// SandboxEnvConfig controls environment scrubbing for sandboxed children.
type SandboxEnvConfig struct {
	// Inherit is "" (== "all") | "core" | "none".
	Inherit string `json:"inherit,omitempty" toml:"Inherit,omitempty"`
	// KeepSecrets disables the default removal of credential-looking
	// variables (*_API_KEY, *TOKEN*, *SECRET*, *PASSWORD*...).
	KeepSecrets bool `json:"keepSecrets,omitempty" toml:"KeepSecrets,omitempty"`
	// Exclude lists extra variable names (globs, case-insensitive) to drop.
	Exclude []string `json:"exclude,omitempty" toml:"Exclude,omitempty"`
	// Keep lists variable names (globs, case-insensitive) always passed
	// through, even when they look like secrets. Exclude still wins.
	Keep []string `json:"keep,omitempty" toml:"Keep,omitempty"`
}

// ProviderAccount defines a named provider configuration (account).
// It allows multiple accounts of the same provider type (e.g., two Anthropic API keys).
// The ID field is a unique slug used to identify the account (e.g., "anthropic-work").
type ProviderAccount struct {
	ID          string               `json:"id" toml:"id"`
	DisplayName string               `json:"displayName,omitempty" toml:"displayName,omitempty"`
	Type        models.ModelProvider `json:"type" toml:"type"`
	// APIKey is the credential, or an "env:NAME" reference to an environment
	// variable that holds it (see ResolveSecretRef). The reference, not the
	// resolved value, is what is stored and returned.
	APIKey  string `json:"apiKey,omitempty" toml:"apiKey,omitempty"`
	BaseURL string `json:"baseUrl,omitempty" toml:"baseUrl,omitempty"`
	// ExtraHeaders are sent on every request; each value may be an "env:NAME" reference.
	ExtraHeaders map[string]string `json:"extraHeaders,omitempty" toml:"extraHeaders,omitempty"`
	Disabled     bool              `json:"disabled,omitempty" toml:"disabled,omitempty"`
	// PassthroughModels lists model ids (exact, or a path.Match pattern such as
	// "gateway/*") the account serves without the catalogue knowing them. A
	// gateway resolves such ids itself, so Pando must neither reject them as
	// unsupported nor guess their reasoning controls. See passthrough.go.
	PassthroughModels []string `json:"passthroughModels,omitempty" toml:"passthroughModels,omitempty"`
	// OpenAIResponsesAPI forces the OpenAI Responses API on (true) or off
	// (false) for this account; nil keeps the automatic choice per model.
	OpenAIResponsesAPI *bool `json:"openaiResponsesApi,omitempty" toml:"openaiResponsesApi,omitempty"`
	// OpenAIVerbosity sets the Responses API text verbosity ("low", "medium",
	// "high", or "off" to omit it); empty keeps the provider default.
	OpenAIVerbosity string `json:"openaiVerbosity,omitempty" toml:"openaiVerbosity,omitempty"`
	// AnthropicContextManagement enables Anthropic server-side context editing
	// (clear_tool_uses) for this account. Off by default; ignored on Bedrock and
	// on models that do not support it.
	AnthropicContextManagement *AnthropicContextManagementConfig `json:"anthropicContextManagement,omitempty" toml:"anthropicContextManagement,omitempty"`
	// AnthropicCacheTTL1h makes the tools and system prompt-cache breakpoints use
	// the 1 hour TTL; the per-turn message-tail breakpoints keep the 5 minute TTL.
	// Off by default (5 minute TTL).
	AnthropicCacheTTL1h bool `json:"anthropicCacheTtl1h,omitempty" toml:"anthropicCacheTtl1h,omitempty"`
}

// AnthropicContextManagementConfig tunes Anthropic context editing. Zero
// values select the provider defaults (trigger at 70% of the context window,
// keep the 5 most recent tool uses, default exclusion list).
type AnthropicContextManagementConfig struct {
	Enabled            bool     `json:"enabled" toml:"enabled"`
	TriggerFraction    float64  `json:"triggerFraction,omitempty" toml:"triggerFraction,omitempty"`
	KeepToolUses       int      `json:"keepToolUses,omitempty" toml:"keepToolUses,omitempty"`
	ClearAtLeastTokens int      `json:"clearAtLeastTokens,omitempty" toml:"clearAtLeastTokens,omitempty"`
	ExcludeTools       []string `json:"excludeTools,omitempty" toml:"excludeTools,omitempty"`
}

// Config is the main configuration structure for the application.
type Config struct {
	// loading is set while Load builds this value and nil once it is in effect.
	loading *loadState

	Data       Data                 `json:"data"`
	WorkingDir string               `json:"wd,omitempty"`
	AgeKeys    string               `json:"ageKeys,omitempty" toml:"AgeKeys"`
	MCPServers map[string]MCPServer `json:"mcpServers,omitempty" toml:"MCPServers"`
	// ProviderAccounts is the new multi-account provider configuration.
	// It supersedes the Providers map. On load, if empty and Providers is non-empty,
	// the old map is automatically migrated to this list.
	ProviderAccounts []ProviderAccount `json:"providerAccounts,omitempty" toml:"providerAccounts,omitempty"`
	// Providers is the legacy single-account provider map. Kept for backward compatibility.
	// New code should use ProviderAccounts instead.
	Providers map[models.ModelProvider]Provider `json:"providers,omitempty"`
	LSP       map[string]LSPConfig              `json:"lsp,omitempty"`
	// LSPAutoActivate enables on-demand activation of language servers: when a
	// file is edited or opened, the matching server from the built-in presets
	// (or user config) is started automatically if its binary is found on PATH.
	// Defaults to true. Set to false to only run servers with Autostart=true.
	LSPAutoActivate bool `json:"lspAutoActivate,omitempty" toml:"LSPAutoActivate"`
	// LSPActivateOn narrows which events may trigger that activation:
	//   "edits"     (default) only files Pando edits with the edit/write/patch
	//               tools, plus an explicit diagnostics call for a file;
	//   "reads"     also files read or opened (view tool, TUI file tree);
	//   "workspace" additionally watches the whole workspace for external edits;
	//   "off"       nothing is activated on demand.
	// The default keeps a session that never edits a file from starting any
	// language server.
	LSPActivateOn string `json:"lspActivateOn,omitempty" toml:"LSPActivateOn"`
	// LSPAutoInstall lets Pando install a missing npm-distributed language
	// server with bun or npm into its own staging directory. Defaults to true.
	// Servers that ship through a language toolchain (gopls, rust-analyzer,
	// clangd, ...) are never installed automatically.
	LSPAutoInstall bool `json:"lspAutoInstall,omitempty" toml:"LSPAutoInstall"`
	// LSPRunner selects the JavaScript package manager used to install and run
	// npm-distributed language servers:
	//   "auto" (default) bun when present, otherwise npm/npx;
	//   "bun"            only bun, never npm;
	//   "npm"            only npm/npx, even when bun is installed;
	//   "off"            never use bun or npm, so npm-distributed servers are
	//                    only used when their binary is already on PATH.
	LSPRunner string `json:"lspRunner,omitempty" toml:"LSPRunner"`
	// LSPStartupTimeout is how long a tool waits for a lazily started language
	// server to become ready. Duration string, defaults to "20s".
	LSPStartupTimeout string `json:"lspStartupTimeout,omitempty" toml:"LSPStartupTimeout"`
	// LSPInstallTimeout replaces LSPStartupTimeout while a server is being
	// installed, since a cold install is far slower than a cold start.
	// Duration string, defaults to "120s".
	LSPInstallTimeout string `json:"lspInstallTimeout,omitempty" toml:"LSPInstallTimeout"`
	// WatchExclude lists extra directories the workspace file watchers (code
	// index, LSP) must not watch and the full code index (code_index_project)
	// must not walk: plain directory names or doublestar globs relative to the
	// workspace root, e.g. "mobile-app/www/svg" or "**/generated". Added on top
	// of the built-in defaults and .gitignore.
	WatchExclude []string            `json:"watchExclude,omitempty" toml:"WatchExclude"`
	Agents       map[AgentName]Agent `json:"agents,omitempty"`
	Debug        bool                `json:"debug,omitempty"`
	LogFile      string              `json:"logFile,omitempty"`
	DebugLSP     bool                `json:"debugLSP,omitempty"`
	ContextPaths []string            `json:"contextPaths,omitempty"`
	// NestedContextFiles loads AGENTS.md-style instruction files found in
	// subdirectories between a touched file and the project root, once per
	// session, as a note on the view/edit/write/patch result (nil = on).
	NestedContextFiles *bool `json:"nestedContextFiles,omitempty" toml:"NestedContextFiles,omitempty"`
	// EditTools selects which file-editing tools are advertised to the model:
	// "auto" (default, per model family), "both", "edit" or "patch".
	EditTools     string              `json:"editTools,omitempty" toml:"EditTools,omitempty"`
	Skills        SkillsConfig        `json:"skills,omitempty"`
	SkillsCatalog SkillsCatalogConfig `json:"skillsCatalog,omitempty"`
	TUI           TUIConfig           `json:"tui"`
	Desktop       DesktopConfig       `json:"desktop,omitempty" toml:"Desktop"`
	Permissions   PermissionsConfig   `json:"permissions,omitempty"`
	Goal          GoalConfig          `json:"goal,omitempty" toml:"Goal"`
	Mesnada       MesnadaConfig       `json:"mesnada,omitempty"`
	Shell         ShellConfig         `json:"shell,omitempty"`
	Bash          BashConfig          `json:"bash,omitempty"`
	AutoCompact   bool                `json:"autoCompact,omitempty"`
	// ContextStrategy is the global default for agents.<name>.contextStrategy:
	// compact (default), recall or hybrid.
	ContextStrategy string `json:"contextStrategy,omitempty"`
	// CompactProfile selects the compact profile for small/local models
	// (short system prompt, core tools only): "auto" (default: on when the
	// context window is <= 32K tokens), "on" or "off". See compact_profile.go.
	CompactProfile string `json:"compactProfile,omitempty"`
	// ContextBudgetTokens is the global default for
	// agents.<name>.contextBudgetTokens: absolute working-context cap in tokens
	// (nil = DefaultContextBudgetTokens, 0 = no cap).
	ContextBudgetTokens *int64 `json:"contextBudgetTokens,omitempty"`
	// ToolResultClearing is the global default for
	// agents.<name>.toolResultClearing (nil = on).
	ToolResultClearing *bool `json:"toolResultClearing,omitempty"`
	// NativeServerTools is the global default for agents.<name>.nativeServerTools:
	// provider-executed web search/fetch (default off, see native_server_tools.go).
	NativeServerTools *NativeServerTools `json:"nativeServerTools,omitempty" toml:"NativeServerTools,omitempty"`
	// SessionCron gates the session-scoped scheduler (cron_create & co, /loop).
	SessionCron SessionCronConfig `json:"sessionCron,omitempty" toml:"SessionCron"`
	// Agentd gates native agentd messaging and in-process delivery.
	Agentd AgentdConfig `json:"agentd,omitempty" toml:"Agentd"`
	// Voice configures the "voice" chat request profile.
	Voice        VoiceConfig        `json:"voice,omitempty" toml:"Voice"`
	Remembrances RemembrancesConfig `json:"remembrances,omitempty"`
	// SessionSearch configures session_history's semantic leg (see session_search.go).
	SessionSearch     SessionSearchConfig     `json:"sessionSearch,omitempty" toml:"SessionSearch"`
	Server            APIServerConfig         `json:"server,omitempty"`
	Lua               LuaConfig               `json:"lua,omitempty"`
	MCPGateway        MCPGatewayConfig        `json:"mcpGateway,omitempty"`
	ToolDiscovery     ToolDiscoveryConfig     `json:"toolDiscovery,omitempty" toml:"ToolDiscovery"`
	InternalTools     InternalToolsConfig     `json:"internalTools,omitempty"`
	Snapshots         SnapshotsConfig         `json:"snapshots,omitempty"`
	Evaluator         EvaluatorConfig         `json:"evaluator,omitempty" toml:"evaluator"`
	CLIAssist         CLIAssistConfig         `json:"cliAssist,omitempty" toml:"cliAssist"`
	PersonaAutoSelect PersonaAutoSelectConfig `json:"personaAutoSelect,omitempty"`
	// ModelAutoMode routes each user prompt to a configured model (see model_auto_mode.go).
	ModelAutoMode ModelAutoModeConfig `json:"modelAutoMode" mapstructure:"modelAutoMode" toml:"ModelAutoMode"`

	// Modes holds the user's choice among the operating modes an extension
	// offers (see extension.ModeProvider). It is user-owned and never managed.
	Modes ModesConfig `json:"modes" mapstructure:"modes" toml:"Modes"`
	// DecisionModel is the shared decision provider (see decision_model.go).
	DecisionModel     DecisionModelConfig     `json:"decisionModel" mapstructure:"decisionModel" toml:"DecisionModel"`
	ACP               ACPConfig               `json:"acp,omitempty" toml:"acp"`
	OpenLit           OpenLitConfig           `json:"openlit,omitempty" toml:"OpenLit"`
	Projects          ProjectsConfig          `json:"projects,omitempty" toml:"Projects"`
	CronJobs          CronJobsConfig          `json:"cronJobs,omitempty" toml:"CronJobs"`
	LLMCache          LLMCacheConfig          `json:"llmCache,omitempty" toml:"LLMCache"`
	Container         ContainerConfig         `json:"container,omitempty" toml:"Container"`
	Sandbox           SandboxConfig           `json:"sandbox,omitempty" toml:"Sandbox"`
	MCPServer         MCPServerConfig         `json:"mcpServer,omitempty" toml:"MCPServer"`
	Ponytail          PonytailConfig          `json:"ponytail,omitempty" toml:"Ponytail"`
	Persona           PersonaConfig           `json:"persona,omitempty" toml:"Persona"`
	Caveman           CavemanConfig           `json:"caveman,omitempty" toml:"Caveman"`
	TokenOptimization TokenOptimizationConfig `json:"tokenOptimization,omitempty" toml:"TokenOptimization"`
	ModelsDev         ModelsDevConfig         `json:"modelsDev,omitempty" toml:"ModelsDev"`
	Image             ImageConfig             `json:"image,omitempty" toml:"Image"`
	AGUI              AGUIConfig              `json:"agui,omitempty" toml:"AGUI"`
	Extensions        ExtensionsConfig        `json:"extensions,omitempty" toml:"Extensions"`
	Design            DesignConfig            `json:"design,omitempty" toml:"Design"`
	Telemetry         TelemetryConfig         `json:"telemetry,omitempty" toml:"Telemetry"`
}

// DesignConfig controls the always-on Design Studio (internal/design): where
// design artifacts are written and how the designer/critic loop is bounded.
//
// Artifacts deliberately live in the user's working tree rather than under
// .pando/, so they are reviewable and committable like any other source file.
type DesignConfig struct {
	// OutputDir is the project-relative directory holding design artifacts,
	// one sub-directory per artifact. Default: "designer".
	OutputDir string `json:"outputDir,omitempty" toml:"OutputDir"`
	// SystemDir is the sub-directory of OutputDir holding the design system:
	// tokens.json, the system.css generated from it, and DESIGN.md, the
	// written contract. Default: "_system".
	SystemDir string `json:"systemDir,omitempty" toml:"SystemDir"`
	// DefaultKind is the artifact kind used when a caller does not specify one.
	// Supported in v1: "web", "deck". Default: "web".
	DefaultKind string `json:"defaultKind,omitempty" toml:"DefaultKind"`
	// Critique bounds the designer/critic loop.
	Critique DesignCritiqueConfig `json:"critique,omitempty" toml:"Critique"`
}

// DesignCritiqueConfig bounds the critic loop. Both roles run on the model
// selected as coder; only the persona differs.
type DesignCritiqueConfig struct {
	// Enabled turns the critic pass on. Default: true.
	Enabled bool `json:"enabled" toml:"Enabled"`
	// MaxRounds caps designer/critic iterations per brief. Default: 3.
	MaxRounds int `json:"maxRounds,omitempty" toml:"MaxRounds"`
	// Threshold is the score (0-10) at or above which the loop stops early.
	// Default: 8.
	Threshold float64 `json:"threshold,omitempty" toml:"Threshold"`
	// Policy is how hard the gate is: "strict" also refuses to pass while any
	// error-level finding remains, "standard" gates on the score alone, "none"
	// keeps scoring and reporting but never blocks. A skill may override it
	// through its od.critique.policy frontmatter. Default: "standard".
	Policy string `json:"policy,omitempty" toml:"Policy"`
}

// AGUIConfig controls the AG-UI protocol adapter (internal/agui), the endpoint
// CopilotKit and other Generative-UI frontends talk to. It is an isolated
// side-car surface: it runs its own agent instances and its own permission
// service, so enabling it changes nothing for the TUI, Web-UI or ACP.
//
// It is disabled by default because it exposes a code-executing agent to a
// browser origin.
type AGUIConfig struct {
	// Enabled turns the adapter on. Default: false.
	Enabled bool `json:"enabled,omitempty" toml:"Enabled"`
	// Path is the route prefix the adapter mounts on. Default: "/api/v1/agui".
	Path string `json:"path,omitempty" toml:"Path"`
	// Port serves the adapter on its own listener when > 0, instead of mounting
	// it on the main API server. A dedicated listener is the recommended shape
	// for anything a browser reaches: nothing else of the API is exposed on it.
	// Default: 0 (mounted).
	Port int `json:"port,omitempty" toml:"Port"`
	// Host binds that dedicated listener. Default: "localhost". Setting it to
	// 0.0.0.0 exposes a code-executing agent to the network, so it must be an
	// explicit choice.
	Host string `json:"host,omitempty" toml:"Host"`
	// Agents lists the built-in agent names exposed to clients (and reported by
	// the /info endpoint). Default: ["coder"].
	Agents []string `json:"agents,omitempty" toml:"Agents"`
	// AllowedOrigins is the CORS allow-list. Empty means no cross-origin browser
	// access; "*" is accepted but strongly discouraged for this surface.
	AllowedOrigins []string `json:"allowedOrigins,omitempty" toml:"AllowedOrigins"`
	// RequireToken enforces the API bearer token on AG-UI requests.
	// Default: true.
	RequireToken bool `json:"requireToken,omitempty" toml:"RequireToken"`
	// FrontendTools allows RunAgentInput.tools to be proxied to the browser.
	// Default: true.
	FrontendTools bool `json:"frontendTools,omitempty" toml:"FrontendTools"`
	// AgentPoolSize caps how many agent instances the adapter keeps alive (one
	// per distinct agent + frontend-toolset combination). Default: 4.
	AgentPoolSize int `json:"agentPoolSize,omitempty" toml:"AgentPoolSize"`
	// AgentPoolTTL evicts idle pooled agents. Duration string. Default: "30m".
	AgentPoolTTL string `json:"agentPoolTtl,omitempty" toml:"AgentPoolTTL"`
	// DisconnectGrace bounds how long a run stays parked after its streaming
	// client disconnects before it is torn down (PANDO-US-0017): a dropped
	// connection or a closed tab does not cancel an in-flight turn outright,
	// it parks the run so a reattach (GET {path}/threads/{id}/stream, or a
	// POST carrying no new user message) within this window resumes it with
	// no work lost. Duration string. Default: "2m". Independent of the
	// suspended-run reaper (the frontend-tool/permission wait timeout, see
	// internal/agui's suspendGrace), which this setting does not affect.
	DisconnectGrace string `json:"disconnectGrace,omitempty" toml:"DisconnectGrace"`
	// MaxConcurrentRuns caps how many runs the adapter admits at once
	// (PANDO-US-0021): a run over the cap is rejected with 503 and
	// Retry-After instead of starting. A run holds its slot for its whole
	// lifetime, including while suspended waiting on a client -- a parked
	// run still occupies a slot. Default: 0 (unlimited, today's behaviour).
	MaxConcurrentRuns int `json:"maxConcurrentRuns,omitempty" toml:"MaxConcurrentRuns"`
	// ShutdownGrace bounds how long the adapter waits for in-flight runs to
	// finish on shutdown before cancelling whatever is left (PANDO-US-0022).
	// Duration string. Default: "30s". An explicit "0s" reproduces the
	// pre-PANDO-US-0022 behaviour of cancelling every run immediately.
	ShutdownGrace string `json:"shutdownGrace,omitempty" toml:"ShutdownGrace"`
	// AutoApprove approves tool permissions inside AG-UI runs without asking.
	// It only affects the adapter's own permission service, never the desktop
	// surfaces. Default: false.
	AutoApprove bool `json:"autoApprove,omitempty" toml:"AutoApprove"`
	// HumanInTheLoop surfaces permission prompts and agent questions to the
	// connected web client as AG-UI tool calls, so a browser user can approve or
	// answer them. When disabled (and AutoApprove is off) such prompts are
	// denied and questions cancelled, since no other surface can see them.
	// Default: true.
	HumanInTheLoop bool `json:"humanInTheLoop,omitempty" toml:"HumanInTheLoop"`
	// Persona names a persona injected into the system prompt of every run this
	// adapter serves. It is applied as a per-session persona override, so it
	// never mutates the process-wide active persona: a `pando agui-serve`
	// process can run a different persona than the TUI or desktop sharing the
	// same configuration. The name must exist among the loaded personas
	// (built-ins plus the configured persona path). Default: "" (no override —
	// the process-wide active persona applies as usual).
	Persona string `json:"persona,omitempty" toml:"Persona"`
	// SystemPrompt replaces the Base agent's built-in system prompt (and the
	// project context file injection) for every run this adapter serves, as a
	// per-session override. Persona, profile Prompt and skills are still
	// added after it. A profile's own SystemPrompt takes precedence. Max
	// MaxAGUISystemPromptBytes bytes. Default: "" (built-in prompt).
	SystemPrompt string `json:"systemPrompt,omitempty" toml:"SystemPrompt"`
	// Tools is an adapter-wide glob allow-list (path.Match semantics, matched
	// against each tool's Info().Name) applied to every AG-UI agent's tool
	// set, after it is built. It is subtractive only: a tool is kept when its
	// name matches at least one glob, nothing is force-included. Empty (the
	// default) means no restriction — today's behaviour, the full coder tool
	// set including bash/edit/write. A non-empty list also drops the deferred
	// `tool_search` tool unconditionally, since its remote executor can reach
	// any tool in the shared discovery registry regardless of this list.
	// Default: [] (no restriction).
	Tools []string `json:"tools,omitempty" toml:"Tools"`
	// Mesnada controls whether mesnada_* delegation tools (spawn/wait/list/
	// cancel/get-output/note/await/swarm) are exposed to AG-UI agents,
	// independent of Tools: an explicit false drops every mesnada_* tool even
	// when Tools is empty. A pointer, like TUI.NerdFonts elsewhere in this
	// file, so a config file that predates this field (nil, key absent)
	// resolves to the documented default instead of the zero value: see
	// agui.ConfigFromApp. Default: true (mesnada tools exposed).
	Mesnada *bool `json:"mesnada,omitempty" toml:"Mesnada"`
	// Profiles declares named, restricted AG-UI agent profiles keyed by
	// route name (e.g. "backlog-assistant"), so one `agui-serve` process can
	// serve several distinct assistants instead of one process per profile.
	// A profile name must not collide with a KnownAgentNames entry. See
	// AGUIProfile. Default: none (every request resolves against
	// KnownAgentNames exactly as before this field existed).
	Profiles map[string]AGUIProfile `json:"profiles,omitempty" toml:"Profiles"`
}

// AGUIProfile declares one named, restricted AG-UI agent profile: a Base
// built-in agent plus the overrides that let one `agui-serve` process serve
// several distinct assistants without running one process per profile. See
// AGUIConfig.Profiles.
//
// This is where PANDO-US-0012 absorbs the adapter-wide Tools/Mesnada knobs
// as per-profile fields: an adapter-wide [AGUI] Tools/Mesnada value remains
// valid and is what a profile declaring none of its own inherits, while an
// explicit profile value overrides it. Persona/Prompt/Model resolve the same
// way against their own adapter-wide counterparts; see internal/agui for the
// resolution logic (this struct is config schema only, no adapter
// behaviour).
type AGUIProfile struct {
	// Base is the built-in agent this profile inherits its model/token
	// configuration from. Required; must satisfy IsKnownAgent. It is never
	// the profile's own route name: config validation refuses a profile
	// whose name collides with a KnownAgentNames entry, so the two
	// namespaces the adapter resolves a route against never overlap.
	Base AgentName `json:"base" toml:"Base"`
	// Model overrides the Base agent's configured model for runs served
	// under this profile. Empty means inherit the Base agent's own model.
	Model models.ModelID `json:"model,omitempty" toml:"Model"`
	// Persona overrides the adapter-wide [AGUI] Persona for runs served
	// under this profile. Empty means fall back to the adapter-wide value.
	Persona string `json:"persona,omitempty" toml:"Persona"`
	// Prompt is extra system-prompt text injected for runs served under
	// this profile, on top of any resolved Persona content. Empty means
	// none.
	Prompt string `json:"prompt,omitempty" toml:"Prompt"`
	// SystemPrompt replaces the Base agent's built-in system prompt (and the
	// project context file injection) for runs served under this profile;
	// persona, Prompt and skills are still added after it. Empty falls back to
	// the adapter-wide [AGUI] SystemPrompt, then to the built-in prompt. Max
	// MaxAGUISystemPromptBytes bytes.
	SystemPrompt string `json:"systemPrompt,omitempty" toml:"SystemPrompt"`
	// Tools is this profile's glob allow-list (see AGUIConfig.Tools for the
	// matching semantics). A pointer, like Mesnada below, so the config API
	// can tell "key absent" (nil: inherit the adapter-wide [AGUI] Tools)
	// from "key present but empty" (non-nil, len 0: this profile explicitly
	// has no allow-list of its own and does NOT fall back to the
	// adapter-wide one -- full/unrestricted-by-Tools access regardless of
	// what [AGUI] Tools says). A plain []string cannot make that
	// distinction survive a decode/encode round-trip: both a nil and an
	// empty slice serialize identically with `omitempty`, and identically
	// again without it (confirmed empirically against go-toml/v2 and
	// viper/mapstructure), so only a pointer preserves it either way.
	Tools *[]string `json:"tools,omitempty" toml:"Tools"`
	// DenyTools is a glob deny-list applied on top of Tools: a tool matching
	// a DenyTools glob is dropped even when Tools would otherwise allow it.
	// There is no adapter-wide DenyTools to fall back to, so nil and an
	// explicit empty list both mean "no deny-list"; it is a pointer only
	// for round-trip symmetry with Tools.
	DenyTools *[]string `json:"denyTools,omitempty" toml:"DenyTools"`
	// Mesnada overrides the adapter-wide [AGUI] Mesnada switch for this
	// profile. nil means inherit the adapter-wide value (itself defaulting
	// to true -- see AGUIConfig.Mesnada above).
	Mesnada *bool `json:"mesnada,omitempty" toml:"Mesnada"`
}

// ImageConfig controls the image normalization pipeline applied before images
// (user attachments and tool-result images such as screenshots) are sent to LLM
// providers. Resizing to the model's vision long-side limit and recompressing
// saves upload bandwidth and latency without losing detail the model could use.
type ImageConfig struct {
	// AutoResize enables the resize/recompress pipeline. Default: true.
	AutoResize bool `json:"autoResize" toml:"AutoResize"`
	// MaxWidth / MaxHeight are optional pixel caps applied in addition to the
	// model's own long-side limit. Defaults: 2000 x 2000.
	MaxWidth  int `json:"maxWidth,omitempty" toml:"MaxWidth"`
	MaxHeight int `json:"maxHeight,omitempty" toml:"MaxHeight"`
	// MaxBase64Bytes caps the base64-encoded payload size per image. Default: 5 MB.
	MaxBase64Bytes int `json:"maxBase64Bytes,omitempty" toml:"MaxBase64Bytes"`
	// Quality is the JPEG quality used when recompressing (1-100). Default: 85.
	Quality int `json:"quality,omitempty" toml:"Quality"`
	// UseFilesAPI uploads images once and references them by file_id in
	// subsequent turns (Anthropic/OpenAI Files API), avoiding re-sending base64
	// in multi-turn conversations. Default: false.
	UseFilesAPI bool `json:"useFilesAPI,omitempty" toml:"UseFilesAPI"`
}

// ModelsDevConfig controls the models.dev metadata catalog
// (https://models.dev), which supplies per-token pricing, context limits and
// capability flags for models whose provider does not report them. The catalog
// is downloaded once per instance and cached on disk; when it is unavailable
// Pando keeps its previous behaviour (no cost shown for those models).
type ModelsDevConfig struct {
	// Enabled defaults to true. Set to false to never contact models.dev.
	Enabled bool `json:"enabled" toml:"Enabled"`
}

// TokenOptimizationConfig groups the context/token-reduction knobs that span the
// file-read tools, the code index and the savings analytics (see the lean-ctx
// context-intelligence plan). The existing RTK shell-output toggle stays on
// Bash.OutputFilterDisabled and is only *surfaced* (not moved) by the Token
// Optimization settings section. Only ReadModeDefault and ReadDedupDisabled are
// wired today (Phases 1 & 2); the remaining fields back later phases.
type TokenOptimizationConfig struct {
	// ReadModeDefault is the default `view` read fidelity applied when a tool call
	// does not specify a `mode`. One of: "full" (default — byte-identical to the
	// legacy behavior), "auto", "signatures", "map". The env var
	// PANDO_READ_MODE_DEFAULT overrides this.
	ReadModeDefault string `json:"readModeDefault,omitempty" toml:"ReadModeDefault"`
	// ReadDedupDisabled turns off content-hash F-references for unchanged re-reads.
	// Default false (dedup ON — additive and safe).
	ReadDedupDisabled bool `json:"readDedupDisabled,omitempty" toml:"ReadDedupDisabled"`
	// ReadModeLearning enables the optional adaptive (Beta-posterior) escalation
	// layer of the Phase-3 auto-mode bounce tracker. The bounce tracker itself is
	// always active for `auto` reads (deterministic); this only turns on the extra
	// learning escalation. Default false (deterministic).
	ReadModeLearning bool `json:"readModeLearning,omitempty" toml:"ReadModeLearning"`
	// BuildCodeGraph enables code property-graph edge extraction during indexing
	// (Phase 4). Default true.
	BuildCodeGraph bool `json:"buildCodeGraph,omitempty" toml:"BuildCodeGraph"`
	// RelatedFilesHint appends a token-bounded [related: …] footer to reads/search
	// results (Phase 4). Default false.
	RelatedFilesHint bool `json:"relatedFilesHint,omitempty" toml:"RelatedFilesHint"`
	// SavingsLedgerDisabled turns off the append-only token-savings ledger
	// (Phase 5). Default false (ledger ON).
	SavingsLedgerDisabled bool `json:"savingsLedgerDisabled,omitempty" toml:"SavingsLedgerDisabled"`
}

// ResolveReadModeDefault returns the effective default `view` read mode, honoring
// the PANDO_READ_MODE_DEFAULT env override first, then
// TokenOptimization.ReadModeDefault. Unknown/empty values resolve to "full" so the
// tool stays byte-identical to its legacy behavior unless explicitly opted in.
func (c *Config) ResolveReadModeDefault() string {
	raw := ""
	if v, ok := os.LookupEnv("PANDO_READ_MODE_DEFAULT"); ok && strings.TrimSpace(v) != "" {
		raw = v
	} else if c != nil {
		raw = c.TokenOptimization.ReadModeDefault
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "auto":
		return "auto"
	case "signatures":
		return "signatures"
	case "map":
		return "map"
	default:
		return "full"
	}
}

// ReadDedupEnabled reports whether unchanged-re-read deduplication (Phase 2) is
// active. It is on by default and disabled only by explicit config.
func (c *Config) ReadDedupEnabled() bool {
	if c == nil {
		return true
	}
	return !c.TokenOptimization.ReadDedupDisabled
}

// SavingsLedgerEnabled reports whether the Phase-5 token-savings ledger is active.
// It is on by default and disabled only by explicit config.
func (c *Config) SavingsLedgerEnabled() bool {
	if c == nil {
		return true
	}
	return !c.TokenOptimization.SavingsLedgerDisabled
}

// ReadModeLearningEnabled reports whether the optional adaptive (Beta-posterior)
// escalation of the Phase-3 auto-mode bounce tracker is enabled. The bounce
// tracker itself is always active for `auto` reads (deterministic); this flag
// only turns on the extra learning escalation. Off by default.
func (c *Config) ReadModeLearningEnabled() bool {
	if c == nil {
		return false
	}
	return c.TokenOptimization.ReadModeLearning
}

// BuildCodeGraphEnabled reports whether code property-graph edge extraction
// (Phase 4) runs during indexing. On by default; disabled only by explicit
// config so impact/related tools have data unless the user opts out.
func (c *Config) BuildCodeGraphEnabled() bool {
	if c == nil {
		return true
	}
	return c.TokenOptimization.BuildCodeGraph
}

// KBWikiLinksEnabled reports whether the KB [[wiki link]] graph is active. On by
// default: indexing links is cheap and purely additive, and a knowledge base that
// never writes the syntax simply has an empty graph.
func (c *Config) KBWikiLinksEnabled() bool {
	if c == nil {
		return true
	}
	return c.Remembrances.KBWikiLinks
}

// RelatedFilesHintEnabled reports whether a token-bounded [related: …] footer is
// appended to reads/search results (Phase 4). Off by default.
func (c *Config) RelatedFilesHintEnabled() bool {
	if c == nil {
		return false
	}
	return c.TokenOptimization.RelatedFilesHint
}

// PonytailConfig configures the "lazy senior developer" ponytail mode.
type PonytailConfig struct {
	// DefaultMode is the ponytail intensity applied to new sessions that have not
	// explicitly chosen one via /ponytail. Valid values: "lite", "full", "ultra",
	// or "off"/empty (disabled, the default). The env var
	// PANDO_PONYTAIL_DEFAULT_MODE overrides this.
	DefaultMode string `json:"defaultMode,omitempty" toml:"DefaultMode"`
}

// PonytailDefaultMode resolves the configured default ponytail intensity,
// honoring the PANDO_PONYTAIL_DEFAULT_MODE env override first, then the
// Ponytail.DefaultMode config field. Returns "" (off) when unset/invalid.
func (c *Config) PonytailDefaultMode() string {
	raw := ""
	if v, ok := os.LookupEnv("PANDO_PONYTAIL_DEFAULT_MODE"); ok && strings.TrimSpace(v) != "" {
		raw = v
	} else if c != nil {
		raw = c.Ponytail.DefaultMode
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "lite":
		return "lite"
	case "full":
		return "full"
	case "ultra":
		return "ultra"
	default:
		return ""
	}
}

// ProjectsWebStartupWait returns the effective startup timeout for project
// WebUI children. Unset or unparsable values fall back to 20s.
func (c *Config) ProjectsWebStartupWait() time.Duration {
	const fallback = 20 * time.Second
	if c == nil {
		return fallback
	}
	raw := strings.TrimSpace(c.Projects.WebStartupTimeout)
	if raw == "" {
		return fallback
	}
	wait, err := time.ParseDuration(raw)
	if err != nil || wait <= 0 {
		return fallback
	}
	return wait
}

// CavemanConfig configures the caveman output-brevity mode.
// ExtensionsConfig controls the compiled-in extension registry (pkg/extension).
//
// Extensions are Go packages linked into the binary; this section only decides
// which of the registered ones are loaded and how they are configured. An
// extension the binary does not contain cannot be enabled from here.
type ExtensionsConfig struct {
	// Disabled lists extension IDs that must never load, whatever Entries says.
	// It is the stronger switch and also turns off extensions that would load
	// by default.
	Disabled []string `json:"disabled,omitempty" toml:"Disabled"`
	// Entries holds per-extension configuration keyed by extension ID:
	//
	//	[Extensions.Entries."memory.sink.corp"]
	//	Enabled = true
	//	[Extensions.Entries."memory.sink.corp".Config]
	//	Endpoint = "https://remembrances.corp.internal"
	//
	// The field is a raw tree rather than map[string]ExtensionEntry on purpose:
	// Viper uses "." as its key delimiter, so it turns a dotted map key into
	// nested maps ("memory" -> "sink" -> "corp") before the configuration is
	// decoded. Read it through ExtensionEntries, which puts those segments back
	// together.
	Entries map[string]any `json:"entries,omitempty" toml:"Entries"`
	// Memory gates the memory capability (MemorySink / remembrance search
	// wrapping). It is separate from Entries because it is not an extension's
	// own configuration: it is core's permission for *any* sink to see
	// remembrance writes at all.
	Memory ExtensionsMemoryConfig `json:"memory,omitempty" toml:"Memory"`
}

// ExtensionsMemoryConfig is the opt-in gate for the memory capability.
//
// The capability lets an extension ship memories and knowledge-base documents
// — project content — off the machine, so the gate is closed by default and
// stays closed until an operator opens it twice: once with Enabled, and once
// per scope in Scopes. An empty Scopes list emits nothing however true Enabled
// is; there is no "everything" wildcard on purpose, because the one thing an
// operator must never do by accident is share a scope they did not think
// about.
//
// Putting this section in the *project* configuration is what makes the
// opt-in per project.
type ExtensionsMemoryConfig struct {
	// Enabled turns the capability on. Default false.
	Enabled bool `json:"enabled,omitempty" toml:"Enabled"`
	// Scopes lists the memory scope prefixes whose writes may reach a sink,
	// for example ["project/", "user/"]. A write whose scope matches no prefix
	// is never published. Documents with no scope match the "" prefix, which
	// must therefore be listed explicitly to be shared.
	Scopes []string `json:"scopes,omitempty" toml:"Scopes"`
	// Paths optionally narrows further, to writes whose document path starts
	// with one of these prefixes. Empty means no path restriction.
	Paths []string `json:"paths,omitempty" toml:"Paths"`
	// Origins optionally restricts which subsystems' writes are published
	// (see extension.MemoryOrigin: tool, api, sync, watcher, gc). Empty means
	// every origin except "remote", which is never published because pushing
	// back what a remote store sent is how sync loops start.
	Origins []string `json:"origins,omitempty" toml:"Origins"`
	// DryRun marks every published event as a dry run. Sinks must then do
	// everything except send, and log what they would have sent. This is the
	// audit mode: turn it on first, read the log, then turn it off.
	DryRun bool `json:"dryRun,omitempty" toml:"DryRun"`
	// Mode is "async" (default) or "sync". Async publishes through a bounded
	// queue and drops events when sinks cannot keep up; sync blocks the write
	// path until every sink has been called, which a compliance build may need
	// and an interactive one will feel.
	Mode string `json:"mode,omitempty" toml:"Mode"`
	// QueueSize is the async queue depth. Default 256, minimum 1.
	QueueSize int `json:"queueSize,omitempty" toml:"QueueSize"`
	// TimeoutMs bounds one sink call. Default 5000. A slow corporate endpoint
	// must not stall the agent loop.
	TimeoutMs int `json:"timeoutMs,omitempty" toml:"TimeoutMs"`
	// WrapSearch enables RemembranceSearchWrapper, so remembrance searches
	// also consult whatever store a wrapper adds. Reads are a smaller exposure
	// than writes but still leak the query, so it is its own switch.
	WrapSearch bool `json:"wrapSearch,omitempty" toml:"WrapSearch"`
}

// MemoryQueueSize returns the effective async queue depth.
func (m ExtensionsMemoryConfig) MemoryQueueSize() int {
	if m.QueueSize <= 0 {
		return 256
	}
	return m.QueueSize
}

// MemoryTimeout returns the effective per-sink call timeout.
func (m ExtensionsMemoryConfig) MemoryTimeout() time.Duration {
	if m.TimeoutMs <= 0 {
		return 5 * time.Second
	}
	return time.Duration(m.TimeoutMs) * time.Millisecond
}

// Synchronous reports whether sinks are called on the write path.
func (m ExtensionsMemoryConfig) Synchronous() bool {
	return strings.EqualFold(strings.TrimSpace(m.Mode), "sync")
}

// ExtensionEntry is the per-extension configuration inside ExtensionsConfig.
type ExtensionEntry struct {
	Enabled bool           `json:"enabled,omitempty" toml:"Enabled"`
	Config  map[string]any `json:"config,omitempty" toml:"Config"`
}

// ExtensionEntries flattens the raw Entries tree back into entries keyed by
// full extension ID.
//
// A node is an entry when it carries "enabled" or "config"; every other key is
// treated as a further ID segment, so both "a.b" and a longer "a.b.c" can be
// configured at the same time. Keys are matched case-insensitively because
// Viper lowercases them.
func (e ExtensionsConfig) ExtensionEntries() map[string]ExtensionEntry {
	out := make(map[string]ExtensionEntry)
	flattenExtensionEntries("", e.Entries, out)
	return out
}

func flattenExtensionEntries(prefix string, node map[string]any, out map[string]ExtensionEntry) {
	if len(node) == 0 {
		return
	}

	var entry ExtensionEntry
	isEntry := false
	for key, value := range node {
		switch strings.ToLower(key) {
		case "enabled":
			if b, ok := value.(bool); ok {
				entry.Enabled = b
				isEntry = true
			}
		case "config":
			if m, ok := toStringMap(value); ok {
				entry.Config = m
				isEntry = true
			}
		default:
			child, ok := toStringMap(value)
			if !ok {
				continue
			}
			next := key
			if prefix != "" {
				next = prefix + "." + key
			}
			flattenExtensionEntries(next, child, out)
		}
	}

	if isEntry && prefix != "" {
		out[prefix] = entry
	}
}

// toStringMap coerces the map shapes a config file can produce (TOML and JSON
// both decode into map[string]any, but a nested Viper value can arrive as
// map[any]any) into map[string]any.
func toStringMap(v any) (map[string]any, bool) {
	switch m := v.(type) {
	case map[string]any:
		return m, true
	case map[any]any:
		out := make(map[string]any, len(m))
		for k, val := range m {
			ks, ok := k.(string)
			if !ok {
				return nil, false
			}
			out[ks] = val
		}
		return out, true
	}
	return nil, false
}

type CavemanConfig struct {
	// DefaultMode is the output-brevity level applied to new sessions that have
	// not explicitly chosen one via /caveman. Valid values: "lite", "full",
	// "ultra", or "off"/empty (disabled, the default).
	DefaultMode string `json:"defaultMode,omitempty" toml:"DefaultMode"`
}

// CavemanDefaultMode resolves the configured default output-brevity level from
// the Caveman.DefaultMode config field. Returns "" (off) when unset or invalid.
func (c *Config) CavemanDefaultMode() string {
	if c == nil {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(c.Caveman.DefaultMode)) {
	case "lite":
		return "lite"
	case "full":
		return "full"
	case "ultra":
		return "ultra"
	default:
		return ""
	}
}

// Application constants
const (
	// defaultDesignOutputDir is the project-relative directory holding design
	// artifacts. "designer" (not "design") avoids colliding with the bundled
	// design-system examples shipped in design/.
	defaultDesignOutputDir = "designer"
	defaultDesignSystemDir = "_system"
	defaultLogLevel        = "info"

	MaxTokensFallbackDefault = 4096
)

// AutoBudgetByRole returns the automatic max output token budget for the given agent role.
// Used when MaxTokens is 0 (auto mode).
func AutoBudgetByRole(name AgentName) int64 {
	switch name {
	case AgentTitle:
		return 80
	case AgentPersonaSelector:
		return 64
	case AgentCLIAssist:
		return 256
	case AgentContextEnricher:
		return 256
	case AgentTask:
		return 2048
	case AgentSummarizer:
		return 4096
	case AgentFetch:
		return 4096
	case AgentCoder:
		return 8192
	default:
		return 4096
	}
}

// AgentExposesContextControls reports whether the token-budget and context
// management knobs (MaxTokens, AutoCompact, AutoCompactThreshold,
// ContextWindowOverride) are worth showing to the user for the given agent.
//
// Only the coder agent drives the long-running agent loop where the context
// window actually fills up and auto-compaction matters. The remaining built-in
// agents (title, summarizer, task, cli-assist, persona-selector,
// context-enricher) are short, single-purpose calls whose output budget is
// already resolved automatically by ResolveAgentMaxTokens / AutoBudgetByRole,
// so exposing the knobs only confused users into tuning values that have no
// visible effect. The fields keep working when set by hand in the TOML config;
// they are simply hidden from the TUI and web-UI.
func AgentExposesContextControls(name AgentName) bool {
	return name == AgentCoder
}

// FetchPromptAgent returns the agent whose model answers the fetch tool's
// prompt parameter: the fetch agent when it has a model, else the summarizer.
// ok is false when neither has one.
func FetchPromptAgent(c *Config) (AgentName, bool) {
	if c == nil {
		return "", false
	}
	for _, name := range []AgentName{AgentFetch, AgentSummarizer} {
		if strings.TrimSpace(string(c.Agents[name].Model)) != "" {
			return name, true
		}
	}
	return "", false
}

// IsUtilityRole reports whether the agent is a small single-purpose helper
// call (title, persona selector, cli-assist, context enricher, summarizer, task).
func IsUtilityRole(name AgentName) bool {
	switch name {
	case AgentTitle, AgentPersonaSelector, AgentCLIAssist, AgentContextEnricher, AgentSummarizer, AgentTask, AgentFetch:
		return true
	}
	return false
}

// alwaysThinkingUtilityFloor is the minimum automatic output budget of a
// utility role on a model that reasons on every request: the reasoning shares
// max_tokens with the reply, and the budgets of AutoBudgetByRole assume
// thinking is off. Summarizer, task and fetch write long outputs and get more room.
func alwaysThinkingUtilityFloor(name AgentName) int64 {
	switch name {
	case AgentSummarizer, AgentTask, AgentFetch:
		return 16_000
	}
	return 4096
}

// roleCeilingTokens returns the hard upper guardrail for output tokens per agent role.
func roleCeilingTokens(name AgentName) int64 {
	switch name {
	case AgentTitle, AgentPersonaSelector:
		return 128
	case AgentCLIAssist:
		return 512
	case AgentContextEnricher:
		return 512
	case AgentTask:
		return 4096
	case AgentSummarizer, AgentFetch:
		return 8192
	case AgentCoder:
		return coderMaxOutputTokensCeiling
	default:
		return 16384
	}
}

const (
	// CoderAutoMaxTokensCap bounds the automatic coder budget when the model
	// reports a larger output limit. A coder turn regularly writes whole files
	// or plans in a single tool call; 8192 tokens cut those calls mid-JSON and
	// the turn ended on max_tokens with nothing executed.
	CoderAutoMaxTokensCap = 32_000
	// coderMaxOutputTokensCeiling is the hard guardrail for the coder,
	// including manual MaxTokens overrides.
	coderMaxOutputTokensCeiling = 64_000
)

// coderAutoBudget returns the automatic coder budget for the model: its
// reported output limit up to CoderAutoMaxTokensCap, never more than a quarter
// of the context window, and never below the role default.
func coderAutoBudget(model models.Model) int64 {
	budget := AutoBudgetByRole(AgentCoder)
	if model.DefaultMaxTokens <= budget {
		return budget
	}
	upgraded := min(model.DefaultMaxTokens, CoderAutoMaxTokensCap)
	if model.ContextWindow > 0 {
		upgraded = min(upgraded, model.ContextWindow/4)
	}
	return max(upgraded, budget)
}

// ResolveAgentMaxTokens returns the effective max output tokens for the given agent.
// If agentCfg.MaxTokens > 0 it is used as a manual override; otherwise the automatic
// budget for the agent role is selected. The result is clamped to the model's reported
// output capability and to a role-based context guardrail.
func ResolveAgentMaxTokens(name AgentName, agentCfg Agent, model models.Model) int64 {
	budget := agentCfg.MaxTokens
	if budget <= 0 {
		budget = AutoBudgetByRole(name)
		if name == AgentCoder {
			budget = coderAutoBudget(model)
		}
		// Utility roles on always-thinking models: the reply shares max_tokens
		// with the reasoning, so lift the thinking-off budget (and its ceiling).
		if IsUtilityRole(name) && models.AnthropicThinkingAlwaysOn(model.APIModel) {
			// The floor deliberately exceeds the thinking-off role ceilings.
			return clampToModelOutput(max(budget, alwaysThinkingUtilityFloor(name)), model)
		}
	}
	if model.DefaultMaxTokens > 0 && budget > model.DefaultMaxTokens {
		budget = model.DefaultMaxTokens
	}
	if ceiling := roleCeilingTokens(name); ceiling > 0 && budget > ceiling {
		budget = ceiling
	}
	return budget
}

func clampToModelOutput(budget int64, model models.Model) int64 {
	if model.DefaultMaxTokens > 0 && budget > model.DefaultMaxTokens {
		return model.DefaultMaxTokens
	}
	return budget
}

var defaultContextPaths = []string{
	".github/copilot-instructions.md",
	".cursorrules",
	".cursor/rules/",
	"AGENTS.md",
	"PANDO.md",
	"CLAUDE.md",
	"CLAUDE.local.md",
	"pando.md",
	"pando.local.md",
	"Pando.md",
	"Pando.local.md",
	"PANDO.local.md",
}

var prioritizedProjectContextPathGroups = [][]string{
	{"AGENTS.md"},
	{"PANDO.md", "Pando.md", "pando.md"},
	{"CLAUDE.md"},
}

// PrioritizedProjectContextNames returns the exclusive project context file
// names in priority order (AGENTS.md > PANDO.md variants > CLAUDE.md).
func PrioritizedProjectContextNames() []string {
	var out []string
	for _, group := range prioritizedProjectContextPathGroups {
		out = append(out, group...)
	}
	return out
}

// DefaultContextPaths returns a copy of the built-in context paths.
func DefaultContextPaths() []string {
	return append([]string(nil), defaultContextPaths...)
}

// DetectPreferredProjectContextPath returns the highest-priority project
// context file that already exists in the working directory.
func DetectPreferredProjectContextPath(workDir string) (string, bool) {
	for _, group := range prioritizedProjectContextPathGroups {
		for _, candidate := range group {
			fullPath := filepath.Join(workDir, candidate)
			info, err := os.Stat(fullPath)
			if err != nil {
				continue
			}
			if info.IsDir() {
				continue
			}
			return candidate, true
		}
	}

	return "", false
}

// ResolveProjectInitializationContextPath returns the preferred existing
// project context file, or the default file to create if none exists yet.
func ResolveProjectInitializationContextPath(workDir string) string {
	if path, ok := DetectPreferredProjectContextPath(workDir); ok {
		return path
	}
	return prioritizedProjectContextPathGroups[0][0]
}

// IsPrioritizedProjectContextPath reports whether the path belongs to the
// exclusive project context file family where only one file should be used.
func IsPrioritizedProjectContextPath(path string) bool {
	base := filepath.Base(path)
	for _, group := range prioritizedProjectContextPathGroups {
		for _, candidate := range group {
			if base == candidate {
				return true
			}
		}
	}
	return false
}

// EffectiveContextPaths returns the configured context paths plus the preferred
// project memory file (AGENTS.md > PANDO.md > CLAUDE.md) when it exists.
// The preferred project memory file is always prepended unless it is already
// present in the configured paths.
func EffectiveContextPaths(workDir string, configured []string) []string {
	result := append([]string(nil), configured...)

	preferred, ok := DetectPreferredProjectContextPath(workDir)
	if !ok {
		return result
	}

	for _, path := range result {
		if strings.EqualFold(filepath.Base(path), preferred) {
			return result
		}
	}

	return append([]string{preferred}, result...)
}

// Global configuration instance
// current is the configuration in effect. It is replaced as a whole when a load
// succeeds, so a reader sees all of the previous one or all of the new one.
// Load builds the next one in a value of its own and passes it on explicitly:
// a function that takes a cfg parameter may be given one that is not finished.
var current atomic.Pointer[Config]

// loadMu lets one load run at a time; viper's state is shared by all of them.
var loadMu sync.Mutex

// globalConfigFile is the global file of the last load that read one.
var globalConfigFile atomic.Pointer[string]

var ageKeysOverride string

// slogLevel is the live level threshold for the default slog handlers Load
// installs (all 3 branches: LogFile, PANDO_DEV_DEBUG, and the default
// pubsub-writer one). It is passed as the handler's slog.Leveler instead of
// a plain slog.Level constant so UpdateDebug can change the effective log
// level of the running process without rebuilding the handler.
var slogLevel = new(slog.LevelVar)

// SetAgeKeysOverride sets the runtime override for the named AGE keypair.
func SetAgeKeysOverride(name string) {
	ageKeysOverride = strings.TrimSpace(name)
}

// AgeKeysOverride returns the runtime override for the named AGE keypair.
func AgeKeysOverride() string {
	return ageKeysOverride
}

// Load initializes the configuration from environment variables and config files.
// If debug is true, debug mode is enabled and log level is set to debug.
// If logFile is provided, all logs are written to the specified file.
// It returns an error if configuration loading fails.
func Load(workingDir string, debug bool, logFile ...string) (*Config, error) {
	if c := current.Load(); c != nil {
		return c, nil
	}
	c, err := loadAndPublish(func() (*Config, string, bool) {
		return current.Load(), workingDir, debug
	}, logFile...)
	return c, err
}

// loadAndPublish builds a configuration and puts it in effect, with its locks.
// prepare runs once the turn is ours; the configuration it returns, if any, is
// kept instead of loading. A load that fails changes nothing that is in effect.
func loadAndPublish(prepare func() (*Config, string, bool), logFile ...string) (*Config, error) {
	loadMu.Lock()
	unlock := sync.OnceFunc(loadMu.Unlock)
	defer unlock() // a panic in a load must not stop the next one

	existing, workingDir, debug := prepare()
	if existing != nil {
		return existing, nil
	}
	next, announce, err := build(workingDir, debug, logFile...)
	if err != nil {
		viper.Reset() // the next load starts again
		return next, err
	}
	state := next.loading
	next.loading = nil
	overlayMu.Lock()
	lockedKeys, lastOverlayKeys, authoritative = state.locked, state.changed, state.authoritative
	loadedConfig.Store(state.saved)
	current.Store(next)
	overlayMu.Unlock()
	unlock() // a subscriber may ask for another load

	announce()
	return next, nil
}

// build reads every layer into a new configuration. announce publishes what
// changed and must run once the configuration is in effect.
func build(workingDir string, debug bool, logFile ...string) (cfg *Config, announce func(), err error) {
	cfg = &Config{
		WorkingDir: workingDir,
		MCPServers: make(map[string]MCPServer),
		Providers:  make(map[models.ModelProvider]Provider),
		LSP:        make(map[string]LSPConfig),
		loading:    &loadState{},
	}

	// A registered product may import a legacy user-level layout before the
	// user config is read (pkg/product). No-op for plain Pando.
	product.Adopt("")

	configureViper()
	setDefaults(debug)

	// Read global config
	if err := readGlobalConfig(); err != nil {
		return cfg, nil, err
	}
	globalFile := viper.ConfigFileUsed()
	globalConfigFile.Store(&globalFile)

	// Telemetry is a global-only setting (see updateGlobalCfgFile): snapshot
	// it here, before mergeLocalConfig and applyOverlayProviders layer
	// project-local or overlay values into this same viper instance, so
	// neither can enable remote logging, change the debug id, or change the
	// level. The snapshot is re-applied to cfg further down, after the main
	// unmarshal.
	var globalTelemetry TelemetryConfig
	if err := viper.UnmarshalKey("telemetry", &globalTelemetry); err != nil {
		return cfg, nil, fmt.Errorf("failed to read telemetry config: %w", err)
	}

	// Sandbox: a project-local config may only tighten the global section.
	// Snapshot the global value before mergeLocalConfig layers the project
	// file on top; the rule is applied after the main unmarshal.
	var globalSandbox SandboxConfig
	if err := viper.UnmarshalKey("sandbox", &globalSandbox); err != nil {
		logging.Warn("Ignoring malformed global sandbox config", "error", err)
		globalSandbox = SandboxConfig{}
	}

	// MCP server permissions: a project-local config may only tighten them.
	globalMCPPerm := globalMCPPermissions()

	globalDataDirectory := strings.TrimSpace(viper.GetString("data.directory"))

	// Nothing is written in the project before this.
	trustKnownProjects(cfg)
	if err := checkProjectLinks(workingDir, globalDataDirectory); err != nil {
		return nil, nil, err
	}

	// Load and merge local config
	mergeLocalConfig(cfg, workingDir)
	if dir := strings.TrimSpace(viper.GetString("data.directory")); dir != globalDataDirectory {
		if err := checkProjectLinks(workingDir, dir); err != nil {
			return nil, nil, err
		}
	}

	setProviderDefaults()

	// Merge any configuration overlays on top of the files, before the decode,
	// so overlaid values go through exactly the same unmarshal, migration and
	// decryption path as file-sourced ones.
	overlayChanged, overlayLocksChanged := applyOverlayProviders(cfg)

	// Values that apply to this process only (command-line overrides) are the
	// top layer: they win over files and overlays, except where an overlay
	// locked the key. Recording them is what keeps a reload from throwing them
	// away halfway through a run.
	if len(logFile) > 0 && logFile[0] != "" {
		SetRuntimeOverride("logFile", logFile[0])
	}
	applyRuntimeOverrides(cfg)

	// Apply configuration to the struct
	if err := unmarshalLoaded(cfg); err != nil {
		return cfg, nil, fmt.Errorf("failed to unmarshal config: %w", err)
	}
	migrateProvidersToAccounts(cfg)
	if err := decryptSensitiveConfigFields(cfg, cfg); err != nil {
		return cfg, nil, fmt.Errorf("failed to decrypt sensitive config fields: %w", err)
	}
	// Keep providers backed only by the environment next to explicit accounts.
	mergeEnvProvidersIntoAccounts(cfg)
	// If providerAccounts (new format) is in use, override the legacy Providers
	// map so that local project accounts take precedence over profile-level
	// legacy providers. This prevents the profile's legacy keys from bleeding
	// into the active config when the new format is configured.
	syncProvidersFromAccounts(cfg)

	// Restore WorkingDir after unmarshal: it's a runtime parameter, not a config file setting,
	// so viper.Unmarshal would reset it to empty string if not present in the config file.
	cfg.WorkingDir = workingDir
	// The --age-keys flag is a command-line override and therefore local
	// editing, so a lock beats it exactly as it beats a runtime override.
	// Applying it here rather than through applyRuntimeOverrides is a
	// historical accident, so the same rule has to be spelled out again.
	if ageKeysOverride != "" && isKeyLockedFor(cfg, "ageKeys") {
		logging.Warn("Command-line AGE keypair override ignored, the key is managed by an extension",
			"key", "ageKeys")
	} else if ageKeysOverride != "" {
		cfg.AgeKeys = ageKeysOverride
	}

	// Re-pin telemetry to the global-only snapshot taken before
	// mergeLocalConfig/applyOverlayProviders ran: neither a project-local
	// config nor an overlay provider is allowed to change it — UNLESS an
	// overlay explicitly LOCKED a telemetry.* path (an Enterprise/host
	// policy), in which case that overlay is authoritative for that one
	// field, exactly as a lock makes it authoritative for every other
	// configuration path (see overlay.go's doc: "locking... is what makes
	// an overlay authoritative rather than merely a default"). Without this,
	// an overlay that locks telemetry.enabled=true to enforce an
	// organization-wide diagnostics policy would have that value silently
	// discarded by the blanket re-pin below, since cfg.Telemetry already
	// reflects whatever applyOverlayProviders merged into viper (before the
	// unmarshal above) at this point — captured here as overlayTelemetry
	// before the snapshot overwrites everything else.
	overlayTelemetry := cfg.Telemetry
	cfg.Telemetry = globalTelemetry
	if isKeyLockedFor(cfg, "telemetry.enabled") {
		cfg.Telemetry.Enabled = overlayTelemetry.Enabled
	}
	if isKeyLockedFor(cfg, "telemetry.minLevel") {
		cfg.Telemetry.MinLevel = overlayTelemetry.MinLevel
	}
	if isKeyLockedFor(cfg, "telemetry.debugId") {
		cfg.Telemetry.DebugID = overlayTelemetry.DebugID
	}

	cfg.Sandbox = applySandboxProjectRule(cfg, globalSandbox, readProjectSandboxConfig(workingDir), cfg.Sandbox, workingDir)
	cfg.MCPServer.Permissions = applyMCPPermissionsProjectRule(cfg, globalMCPPerm, cfg.MCPServer.Permissions)

	// Saving any setting used to write an empty directory into a file that had
	// none, and nothing starts without one.
	if strings.TrimSpace(cfg.Data.Directory) == "" {
		cfg.Data.Directory = globalDataDirectory
		if globalDataDirectory == "" {
			cfg.Data.Directory = defaultDataDirectory()
		}
		logging.Warn("The config file has an empty data directory", "using", cfg.Data.Directory)
	}

	checkProjectFolders(cfg)
	rememberLoaded(cfg) // applyDefaultValues may save the file
	applyDefaultValues(cfg)

	// Move (or drop) the obsolete <workdir>/.pando/pando.db database before any
	// SQLite connection is opened, so db.Connect never initializes an empty
	// database next to a legacy one.
	legacyDatabase, err := MigrateLegacyProjectDatabase(cfg.WorkingDir, cfg.Data.Directory)
	if err != nil {
		return cfg, nil, fmt.Errorf("failed to migrate legacy project database: %w", err)
	}

	// Apply logFile from CLI argument if provided
	if len(logFile) > 0 && logFile[0] != "" {
		cfg.LogFile = logFile[0]
		// If log file is specified, enable debug mode automatically
		cfg.Debug = true
	}

	defaultLevel := slog.LevelInfo
	if cfg.Debug {
		defaultLevel = slog.LevelDebug
	}
	// slogLevel is shared (by pointer) with whichever handler branch below
	// gets built, so UpdateDebug can change the live level afterwards
	// without rebuilding the handler or calling slog.SetDefault again.
	slogLevel.Set(defaultLevel)

	if cfg.LogFile != "" {
		// Log to the specified file
		loggingFile := cfg.LogFile
		loggingDir := filepath.Dir(loggingFile)
		messagesPath := filepath.Join(loggingDir, "messages")

		// Create parent directory if needed
		if err := os.MkdirAll(loggingDir, 0o755); err != nil {
			return cfg, nil, fmt.Errorf("failed to create log directory: %w", err)
		}

		if _, err := os.Stat(messagesPath); os.IsNotExist(err) {
			if err := os.MkdirAll(messagesPath, 0o756); err != nil {
				return cfg, nil, fmt.Errorf("failed to create messages directory: %w", err)
			}
		}
		logging.MessageDir = messagesPath

		sloggingFileWriter, err := os.OpenFile(loggingFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o666)
		if err != nil {
			return cfg, nil, fmt.Errorf("failed to open log file: %w", err)
		}
		logger := slog.New(logging.NewTeeHandler(slog.NewTextHandler(sloggingFileWriter, &slog.HandlerOptions{
			Level: slogLevel,
		})))
		slog.SetDefault(logger)
	} else if os.Getenv("PANDO_DEV_DEBUG") == "true" {
		loggingFile := fmt.Sprintf("%s/%s", cfg.Data.Directory, "debug.log")
		messagesPath := fmt.Sprintf("%s/%s", cfg.Data.Directory, "messages")

		// if file does not exist create it
		if _, err := os.Stat(loggingFile); os.IsNotExist(err) {
			if err := os.MkdirAll(cfg.Data.Directory, 0o755); err != nil {
				return cfg, nil, fmt.Errorf("failed to create directory: %w", err)
			}
			if _, err := os.Create(loggingFile); err != nil {
				return cfg, nil, fmt.Errorf("failed to create log file: %w", err)
			}
		}

		if _, err := os.Stat(messagesPath); os.IsNotExist(err) {
			if err := os.MkdirAll(messagesPath, 0o756); err != nil {
				return cfg, nil, fmt.Errorf("failed to create directory: %w", err)
			}
		}
		logging.MessageDir = messagesPath

		sloggingFileWriter, err := os.OpenFile(loggingFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o666)
		if err != nil {
			return cfg, nil, fmt.Errorf("failed to open log file: %w", err)
		}
		logger := slog.New(logging.NewTeeHandler(slog.NewTextHandler(sloggingFileWriter, &slog.HandlerOptions{
			Level: slogLevel,
		})))
		slog.SetDefault(logger)
	} else {
		// Configure logger
		logger := slog.New(logging.NewTeeHandler(slog.NewTextHandler(logging.NewWriter(), &slog.HandlerOptions{
			Level: slogLevel,
		})))
		slog.SetDefault(logger)
	}

	switch {
	case legacyDatabase.Migrated:
		logging.Info("Migrated legacy project database",
			"from", filepath.Join(cfg.WorkingDir, pandoDirName(), databaseFileName),
			"to", filepath.Join(cfg.Data.Directory, databaseFileName),
		)
	case legacyDatabase.Cleaned:
		logging.Info("Removed obsolete project database",
			"path", filepath.Join(cfg.WorkingDir, pandoDirName(), databaseFileName),
			"current", filepath.Join(cfg.Data.Directory, databaseFileName),
		)
	}

	// Validate configuration
	if err := validate(cfg); err != nil {
		return cfg, nil, fmt.Errorf("config validation failed: %w", err)
	}

	rememberLoaded(cfg)

	if cfg.Agents == nil {
		cfg.Agents = make(map[AgentName]Agent)
	}

	// The catalog is consulted from the model registry, which cannot import
	// this package; push the switch down instead.
	modelsdev.SetDisabled(!cfg.ModelsDev.Enabled)

	// Announce the overlay only once the load has actually succeeded, so no
	// subscriber ever acts on a configuration that was rolled back by an error
	// further down.
	return cfg, func() {
		publishOverlayApplied(overlayChanged, overlayLocksChanged)
		noteStartupChanges(overlayChanged)
	}, nil
}

func readGlobalConfig() error {
	if err := readConfig(viper.ReadInConfig()); err != nil {
		return err
	}

	if viper.ConfigFileUsed() != "" {
		return nil
	}

	legacyConfigPath, err := resolveLegacyGlobalConfigPath()
	if err != nil {
		return err
	}
	if legacyConfigPath == "" {
		return nil
	}

	viper.SetConfigFile(legacyConfigPath)
	if err := readLegacyGlobalConfig(legacyConfigPath); err != nil {
		return err
	}

	return nil
}

func readLegacyGlobalConfig(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("failed to read config file: %w", err)
	}

	type parser struct {
		name  string
		parse func([]byte) error
	}

	parsers := []parser{
		{
			name: "yaml",
			parse: func(raw []byte) error {
				loader := viper.New()
				loader.SetConfigType("yaml")
				if err := loader.ReadConfig(bytes.NewReader(raw)); err != nil {
					return err
				}
				return viper.MergeConfigMap(loader.AllSettings())
			},
		},
		{
			name: "toml",
			parse: func(raw []byte) error {
				loader := viper.New()
				loader.SetConfigType("toml")
				if err := loader.ReadConfig(bytes.NewReader(raw)); err != nil {
					return err
				}
				return viper.MergeConfigMap(loader.AllSettings())
			},
		},
		{
			name: "json",
			parse: func(raw []byte) error {
				loader := viper.New()
				loader.SetConfigType("json")
				if err := loader.ReadConfig(bytes.NewReader(raw)); err != nil {
					return err
				}
				return viper.MergeConfigMap(loader.AllSettings())
			},
		},
	}

	// Try parser based on extension first for speed and clearer behavior.
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(path), "."))
	ordered := make([]parser, 0, len(parsers))
	for _, p := range parsers {
		if p.name == ext {
			ordered = append(ordered, p)
			break
		}
	}
	for _, p := range parsers {
		if p.name != ext {
			ordered = append(ordered, p)
		}
	}

	var parseErrs []string
	for _, p := range ordered {
		if err := p.parse(data); err != nil {
			parseErrs = append(parseErrs, fmt.Sprintf("%s: %v", p.name, err))
			continue
		}

		viper.SetConfigFile(path)
		return nil
	}

	// Include a direct yaml unmarshal hint in case all viper attempts fail.
	var yamlCheck map[string]any
	if err := yaml.Unmarshal(data, &yamlCheck); err == nil {
		return fmt.Errorf("failed to load config %s with viper parsers", path)
	}

	return fmt.Errorf("failed to parse legacy config file %s: %s", path, strings.Join(parseErrs, "; "))
}

// configureViper sets up viper's configuration paths and environment variables.
// By not setting SetConfigType, Viper auto-detects the format from the file
// extension, supporting both .json and .toml (and other formats).
func configureViper() {
	viper.SetConfigName(fmt.Sprintf(".%s", appName()))
	viper.AddConfigPath("$HOME")
	viper.AddConfigPath(fmt.Sprintf("$XDG_CONFIG_HOME/%s", appName()))
	viper.AddConfigPath(fmt.Sprintf("$HOME/.config/%s", appName()))
	viper.SetEnvPrefix(product.EnvPrefix())
	// PANDO_SANDBOX is a mode override read by sandbox.Resolve, not a
	// document for the "sandbox" section. Left to AutomaticEnv it would
	// shadow every sandbox.* key from the files (viper treats a set parent
	// env var as hiding the nested keys), so viper must never see it.
	viper.SetEnvKeyReplacer(strings.NewReplacer(SandboxEnvVar, sandboxEnvVarHiddenFromViper))
	viper.AutomaticEnv()
}

// parseEnvBool interprets a permissive set of truthy/falsy env values. Unknown
// values fall back to strconv.ParseBool; on error the result is false.
func parseEnvBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	b, _ := strconv.ParseBool(strings.TrimSpace(v))
	return b
}

// setDefaults configures default values for configuration options.
func setDefaults(debug bool) {
	// OpenLit observability defaults
	viper.SetDefault("openlit.enabled", false)
	viper.SetDefault("openlit.endpoint", "http://localhost:4318")
	viper.SetDefault("openlit.serviceName", "pando")
	viper.SetDefault("openlit.insecure", true)

	viper.SetDefault("data.directory", defaultDataDirectory())
	viper.SetDefault("contextPaths", defaultContextPaths)
	viper.SetDefault("skills.enabled", true)
	viper.SetDefault("skillsCatalog.enabled", true)
	viper.SetDefault("llmCache.enabled", true) // LLM prompt caching enabled by default
	viper.SetDefault("lspAutoActivate", true)  // lazily start language servers on demand
	viper.SetDefault("lspActivateOn", LSPActivateEdits)
	viper.SetDefault("lspAutoInstall", true)
	viper.SetDefault("lspRunner", LSPRunnerAuto)
	viper.SetDefault("lspStartupTimeout", defaultLSPStartupTimeout)
	viper.SetDefault("lspInstallTimeout", defaultLSPInstallTimeout)
	viper.SetDefault("modelsDev.enabled", true) // model pricing/capability catalog from models.dev

	// Telemetry (opt-in remote logs to Better Stack) defaults: off, info level.
	viper.SetDefault("telemetry.enabled", false)
	viper.SetDefault("telemetry.minLevel", "info")

	// Image normalization defaults (OpenCode-style). Resize/recompress on by
	// default so oversized attachments and screenshots don't bloat the payload.
	viper.SetDefault("image.autoResize", true)
	viper.SetDefault("image.maxWidth", 2000)
	viper.SetDefault("image.maxHeight", 2000)
	viper.SetDefault("image.maxBase64Bytes", 5242880) // 5 MB base64 payload
	viper.SetDefault("image.quality", 85)
	viper.SetDefault("image.useFilesAPI", false)
	// AG-UI adapter defaults. Off by default: it is a network surface that
	// exposes a code-executing agent to browser origins.
	viper.SetDefault("agui.enabled", false)
	viper.SetDefault("agui.path", "/api/v1/agui")
	viper.SetDefault("agui.port", 0)
	viper.SetDefault("agui.host", "localhost")
	viper.SetDefault("agui.agents", []string{string(AgentCoder)})
	viper.SetDefault("agui.requireToken", true)
	viper.SetDefault("agui.frontendTools", true)
	viper.SetDefault("agui.agentPoolSize", 4)
	viper.SetDefault("agui.agentPoolTtl", "30m")
	viper.SetDefault("agui.autoApprove", false)
	viper.SetDefault("agui.humanInTheLoop", true)

	viper.SetDefault("skillsCatalog.baseUrl", "https://skills.sh")
	viper.SetDefault("skillsCatalog.autoUpdate", false)
	viper.SetDefault("skillsCatalog.defaultScope", "global")
	viper.SetDefault("tui.theme", "pando")
	viper.SetDefault("permissions.autoApproveTools", false)
	viper.SetDefault("goal.maxIterations", int64(20))
	viper.SetDefault("goal.maxDuration", "1h")
	viper.SetDefault("goal.stallIterations", 3)
	viper.SetDefault("goal.autoApprove", true)
	viper.SetDefault("goal.dangerousPatterns", []string{})
	viper.SetDefault("mesnada.enabled", false)
	viper.SetDefault("mesnada.server.host", "127.0.0.1")
	viper.SetDefault("mesnada.server.port", 9767)
	viper.SetDefault("mesnada.orchestrator.maxParallel", defaultOrchestratorMaxParallel)
	viper.SetDefault("mesnada.orchestrator.maxPerEngine", 0)
	viper.SetDefault("mesnada.orchestrator.claimTtl", defaultOrchestratorClaimTTL)
	viper.SetDefault("mesnada.orchestrator.dispatchInterval", defaultOrchestratorDispatchInterval)
	viper.SetDefault("mesnada.orchestrator.defaultEngine", "pando")
	viper.SetDefault("mesnada.orchestrator.defaultModel", "gpt-5.4")
	viper.SetDefault("mesnada.tui.enabled", true)
	viper.SetDefault("mesnada.tui.webui", true)

	// Mesnada delegation (conclusion capture + resurrection) defaults.
	// Default-OFF to preserve today's fire-and-forget semantics. Caps are set so
	// that user-provided non-zero values win at unmarshal time.
	viper.SetDefault("mesnada.delegation.enabled", false)
	viper.SetDefault("mesnada.delegation.injectIntoLiveLoop", false)
	viper.SetDefault("mesnada.delegation.resurrectIdleLoop", false)
	viper.SetDefault("mesnada.delegation.synthesizeFallback", false)
	viper.SetDefault("mesnada.delegation.maxResurrections", defaultDelegationMaxResurrections)
	viper.SetDefault("mesnada.delegation.maxDepth", defaultDelegationMaxDepth)
	viper.SetDefault("mesnada.delegation.maxConcurrent", defaultDelegationMaxConcurrent)
	viper.SetDefault("mesnada.delegation.resurrectionTimeout", defaultDelegationResurrectionTimeout)
	viper.SetDefault("mesnada.delegation.reuseWarmInstances", false)
	viper.SetDefault("mesnada.delegation.autoStartWarmInstance", true)
	viper.SetDefault("mesnada.delegation.warmInstanceIdleTimeout", "0")
	viper.SetDefault("mesnada.delegation.warmQueueDepth", 0)
	viper.SetDefault("mesnada.delegation.allowExternalWarmTargets", false)
	viper.SetDefault("mesnada.delegation.acceptDelegations", false)
	// Integrity gate + anti-thrash breaker. Both are ON by default via inverted
	// "…Disabled" booleans, whose zero value is the safe behaviour.
	viper.SetDefault("mesnada.delegation.conclusionGateDisabled", false)
	viper.SetDefault("mesnada.delegation.breakerDisabled", false)
	viper.SetDefault("mesnada.delegation.maxTaskRetries", defaultDelegationMaxTaskRetries)
	viper.SetDefault("mesnada.delegation.rateLimitCooldown", defaultDelegationRateLimitCooldown)
	viper.SetDefault("mesnada.delegation.recentSuccessWindow", defaultDelegationRecentSuccessWindow)
	// Durable delegation event log: ON by default, same inverted-boolean rule.
	viper.SetDefault("mesnada.delegation.eventLogDisabled", false)
	viper.SetDefault("mesnada.delegation.eventLogMaxEntries", defaultDelegationEventLogMaxEntries)
	// Blackboard GC bounds: on by default with the documented limits.
	viper.SetDefault("mesnada.delegation.blackboardMaxEntriesPerSwarm", defaultDelegationBlackboardMaxEntries)
	viper.SetDefault("mesnada.delegation.blackboardTtl", defaultDelegationBlackboardTTL)

	// Token Optimization (lean-ctx context-intelligence) defaults.
	// ReadModeDefault stays "full" so `view` is byte-identical to its legacy
	// behavior unless the user opts into compressed reads. Dedup is on (additive).
	viper.SetDefault("tokenOptimization.readModeDefault", "full")
	viper.SetDefault("tokenOptimization.readDedupDisabled", false)
	viper.SetDefault("tokenOptimization.readModeLearning", false)
	viper.SetDefault("tokenOptimization.buildCodeGraph", true)
	viper.SetDefault("tokenOptimization.relatedFilesHint", false)
	viper.SetDefault("tokenOptimization.savingsLedgerDisabled", false)

	// API Server (WebUI backend) defaults
	viper.SetDefault("server.enabled", false)
	viper.SetDefault("server.host", "localhost")
	viper.SetDefault("server.port", 8765)
	viper.SetDefault("server.requireAuth", true)
	viper.SetDefault("autoCompact", true)

	// Lua scripting engine defaults
	viper.SetDefault("lua.enabled", false)
	viper.SetDefault("lua.timeout", "5s")
	viper.SetDefault("lua.strict_mode", false)

	// Snapshots defaults
	viper.SetDefault("design.outputDir", defaultDesignOutputDir)
	viper.SetDefault("design.systemDir", defaultDesignSystemDir)
	viper.SetDefault("design.defaultKind", "web")
	viper.SetDefault("design.critique.enabled", true)
	viper.SetDefault("design.critique.maxRounds", 3)
	viper.SetDefault("design.critique.threshold", 8.0)
	viper.SetDefault("design.critique.policy", "standard")

	viper.SetDefault("modelAutoMode.enabled", false)
	viper.SetDefault("modelAutoMode.defaultAuto", true)
	viper.SetDefault("decisionModel.router.provider", string(DecisionProviderOllama))
	viper.SetDefault("decisionModel.timeoutMs", 0)
	viper.SetDefault("modelAutoMode.threshold", defaultModelAutoThreshold)
	viper.SetDefault("modelAutoMode.minConfidence", 0.0)
	viper.SetDefault("modelAutoMode.historyPrompts", 0)
	viper.SetDefault("snapshots.enabled", false)
	viper.SetDefault("snapshots.maxSnapshots", 100)
	viper.SetDefault("snapshots.maxFileSize", "10MB")
	viper.SetDefault("snapshots.excludePatterns", []string{"node_modules/", ".git/", "vendor/", "*.log", "*.tmp"})
	viper.SetDefault("snapshots.autoCleanupDays", 30)

	// Evaluator (self-improvement loop) defaults
	viper.SetDefault("evaluator.enabled", false)
	viper.SetDefault("evaluator.alphaWeight", 0.8)
	viper.SetDefault("evaluator.betaWeight", 0.2)
	viper.SetDefault("evaluator.explorationC", 1.41)
	viper.SetDefault("evaluator.minSessionsForUCB", 5)
	viper.SetDefault("evaluator.maxTokensBaseline", 50)
	viper.SetDefault("evaluator.maxSkills", 100)
	viper.SetDefault("evaluator.async", true)
	viper.SetDefault("evaluator.idleTimeout", "30m")
	viper.SetDefault("evaluator.backfillLimit", 50)
	viper.SetDefault("evaluator.backfillJudge", false)
	viper.SetDefault("evaluator.includeSubagents", false)
	viper.SetDefault("evaluator.judge.highReward", 0.8)
	viper.SetDefault("evaluator.judge.lowReward", 0.3)
	viper.SetDefault("evaluator.judge.minTurns", 4)
	viper.SetDefault("evaluator.judge.maxTranscriptTokens", 6000)
	viper.SetDefault("evaluator.judge.dailyCalls", 20)
	viper.SetDefault("evaluator.judge.dailyTokens", 200000)
	viper.SetDefault("evaluator.templates.enabled", true)
	viper.SetDefault("evaluator.contextTrimmer.enabled", false)
	viper.SetDefault("evaluator.contextTrimmer.minConfidence", 0.7)
	viper.SetDefault("evaluator.correctionsPatterns", DefaultCorrectionsPatterns())

	// ACP (Agent Client Protocol) stdio server defaults
	viper.SetDefault("acp.enabled", true)
	viper.SetDefault("acp.max_sessions", 10)
	viper.SetDefault("acp.idle_timeout", "30m")
	viper.SetDefault("acp.log_level", "info")
	viper.SetDefault("acp.auto_permission", false)

	// MCP Gateway defaults
	viper.SetDefault("mcpGateway.enabled", false)
	viper.SetDefault("mcpGateway.favorite_threshold", 5)
	viper.SetDefault("mcpGateway.max_favorites", 15)
	viper.SetDefault("mcpGateway.favorite_window_days", 30)
	viper.SetDefault("mcpGateway.decay_days", 14)

	// Remembrances defaults
	viper.SetDefault("remembrances.enabled", false)
	viper.SetDefault("remembrances.kb_watch", true)
	viper.SetDefault("remembrances.kb_auto_import", true)
	viper.SetDefault("remembrances.kb_convert_documents", true)
	viper.SetDefault("remembrances.kb_wiki_links", true)
	viper.SetDefault("remembrances.auto_index_sessions", true)
	viper.SetDefault("remembrances.document_embedding_provider", "ollama")
	viper.SetDefault("remembrances.document_embedding_model", "nomic-embed-text")
	viper.SetDefault("remembrances.code_embedding_provider", "ollama")
	viper.SetDefault("remembrances.code_embedding_model", "nomic-embed-text")
	viper.SetDefault("remembrances.use_same_model", false)
	viper.SetDefault("remembrances.chunk_size", 800)
	viper.SetDefault("remembrances.chunk_overlap", 100)
	viper.SetDefault("remembrances.index_workers", 4)
	viper.SetDefault("remembrances.context_enrichment_enabled", false)
	viper.SetDefault("remembrances.context_enrichment_kb_results", 3)
	viper.SetDefault("remembrances.context_enrichment_code_results", 5)
	viper.SetDefault("remembrances.context_enrichment_code_project", "")
	viper.SetDefault("remembrances.context_enrichment_min_score", 0.45)
	viper.SetDefault("remembrances.context_enrichment_decision_filter_enabled", false)
	viper.SetDefault("remembrances.context_enrichment_decision_filter_threshold", DefaultDecisionFilterThreshold)
	viper.SetDefault("remembrances.context_enrichment_decision_filter_max_candidates", DefaultDecisionFilterMaxCandidates)
	viper.SetDefault("remembrances.context_enrichment_decision_filter_max_candidate_chars", DefaultDecisionFilterMaxCandidateChars)
	viper.SetDefault("remembrances.context_enrichment_decision_filter_allow_hosted", false)
	viper.SetDefault("remembrances.memory_context_decision_filter_enabled", false)
	viper.SetDefault("remembrances.memory_enabled", false)
	viper.SetDefault("remembrances.memory_context_enrichment_enabled", false)
	viper.SetDefault("remembrances.memory_context_max_items", 10)
	viper.SetDefault("remembrances.memory_context_max_chars", 2000)
	viper.SetDefault("remembrances.memory_default_ttl_days", 0)
	viper.SetDefault("remembrances.memory_gc_interval", "1h")
	viper.SetDefault("remembrances.memory_auto_capture", false)

	// Tool discovery defaults (must match the ToolDiscoveryConfig doc comments).
	viper.SetDefault("toolDiscovery.enabled", true)
	viper.SetDefault("toolDiscovery.mode", "auto")
	viper.SetDefault("toolDiscovery.maxDirectTools", 64)
	viper.SetDefault("toolDiscovery.searchLimit", 8)

	// Projects defaults.
	viper.SetDefault("projects.enabled", true)
	viper.SetDefault("projects.autoRestore", false)
	viper.SetDefault("projects.maxProjects", 20)
	viper.SetDefault("projects.maxWebInstances", 6)
	viper.SetDefault("projects.webStartupTimeout", "20s")

	// Internal Tools defaults
	viper.SetDefault("internalTools.fetchEnabled", true)
	viper.SetDefault("internalTools.fetchMaxSizeMB", 10)
	viper.SetDefault("internalTools.braveSearchEnabled", true)
	viper.SetDefault("internalTools.perplexitySearchEnabled", true)
	viper.SetDefault("internalTools.context7Enabled", true)
	viper.SetDefault("internalTools.browserType", "chrome")
	viper.SetDefault("internalTools.browserHeadless", true)
	viper.SetDefault("internalTools.browserTimeout", 30)
	viper.SetDefault("internalTools.browserMaxSessions", 3)
	viper.SetDefault("internalTools.desktopBackend", "auto")
	viper.SetDefault("internalTools.desktopAllowPhysicalInput", true)
	viper.SetDefault("internalTools.desktopMaxNodes", 500)
	viper.SetDefault("internalTools.desktopDefaultDepth", 3)
	viper.SetDefault("internalTools.desktopActionTimeout", 10)
	viper.SetDefault("internalTools.desktopSnapshotTTL", 60)
	viper.SetDefault("internalTools.desktopScreenshotScale", 1.0)

	// Set default shell from environment or fallback to /bin/bash
	shellPath := os.Getenv("SHELL")
	if shellPath == "" {
		shellPath = "/bin/bash"
	}
	viper.SetDefault("shell.path", shellPath)
	viper.SetDefault("shell.args", []string{"-l"})

	if debug {
		viper.SetDefault("debug", true)
		viper.Set("log.level", "debug")
	} else {
		viper.SetDefault("debug", false)
		viper.SetDefault("log.level", defaultLogLevel)
	}
}

// setProviderDefaults configures LLM provider defaults based on provider provided by
// environment variables and configuration file.
func setProviderDefaults() {
	// Set all API keys we can find in the environment
	// Note: Viper does not default if the json apiKey is ""
	if apiKey := os.Getenv("ANTHROPIC_API_KEY"); apiKey != "" {
		viper.SetDefault("providers.anthropic.apiKey", apiKey)
	}
	if apiKey := os.Getenv("OPENAI_API_KEY"); apiKey != "" {
		viper.SetDefault("providers.openai.apiKey", apiKey)
	}
	if apiKey := os.Getenv("GEMINI_API_KEY"); apiKey != "" {
		viper.SetDefault("providers.gemini.apiKey", apiKey)
	}
	if apiKey := os.Getenv("GROQ_API_KEY"); apiKey != "" {
		viper.SetDefault("providers.groq.apiKey", apiKey)
	}
	if apiKey := os.Getenv("OPENROUTER_API_KEY"); apiKey != "" {
		viper.SetDefault("providers.openrouter.apiKey", apiKey)
	}
	if apiKey := os.Getenv("XAI_API_KEY"); apiKey != "" {
		viper.SetDefault("providers.xai.apiKey", apiKey)
	}
	if apiKey := os.Getenv("AZURE_OPENAI_ENDPOINT"); apiKey != "" {
		// api-key may be empty when using Entra ID credentials – that's okay
		viper.SetDefault("providers.azure.apiKey", os.Getenv("AZURE_OPENAI_API_KEY"))
	}
	if baseURL := strings.TrimSpace(os.Getenv("OLLAMA_BASE_URL")); baseURL != "" {
		viper.SetDefault("providers.ollama.baseURL", models.ResolveOllamaBaseURL(baseURL))
	}
	if apiKey := strings.TrimSpace(os.Getenv("OLLAMA_API_KEY")); apiKey != "" {
		viper.SetDefault("providers.ollama.apiKey", apiKey)
	}
	if baseURL := strings.TrimSpace(os.Getenv("LLAMACPP_BASE_URL")); baseURL != "" {
		viper.SetDefault("providers.llama-cpp.baseURL", models.ResolveLlamaCppBaseURL(baseURL))
	}
	if hasCopilotCredentials() {
		viper.SetDefault("providers.copilot.disabled", false)
	}

	// Internal Tools API keys from environment
	if apiKey := os.Getenv("PANDO_BRAVE_API_KEY"); apiKey != "" {
		viper.SetDefault("internalTools.braveApiKey", apiKey)
	} else if apiKey := os.Getenv("BRAVE_API_KEY"); apiKey != "" {
		viper.SetDefault("internalTools.braveApiKey", apiKey)
	}
	if apiKey := os.Getenv("PANDO_PERPLEXITY_API_KEY"); apiKey != "" {
		viper.SetDefault("internalTools.perplexityApiKey", apiKey)
	} else if apiKey := os.Getenv("PERPLEXITY_API_KEY"); apiKey != "" {
		viper.SetDefault("internalTools.perplexityApiKey", apiKey)
	}
	if apiKey := os.Getenv("PANDO_EXA_API_KEY"); apiKey != "" {
		viper.SetDefault("internalTools.exaApiKey", apiKey)
	} else if apiKey := os.Getenv("EXA_API_KEY"); apiKey != "" {
		viper.SetDefault("internalTools.exaApiKey", apiKey)
	}

	// Mesnada delegation env overrides (PANDO_DELEGATION_*). Nested viper keys are
	// not auto-bound from env (no key replacer is configured), so map them
	// explicitly following the established os.Getenv -> SetDefault pattern.
	if v := os.Getenv("PANDO_DELEGATION_ENABLED"); v != "" {
		viper.SetDefault("mesnada.delegation.enabled", parseEnvBool(v))
	}
	if v := os.Getenv("PANDO_DELEGATION_INJECT_INTO_LIVE_LOOP"); v != "" {
		viper.SetDefault("mesnada.delegation.injectIntoLiveLoop", parseEnvBool(v))
	}
	if v := os.Getenv("PANDO_DELEGATION_RESURRECT_IDLE_LOOP"); v != "" {
		viper.SetDefault("mesnada.delegation.resurrectIdleLoop", parseEnvBool(v))
	}
	if v := os.Getenv("PANDO_DELEGATION_SYNTHESIZE_FALLBACK"); v != "" {
		viper.SetDefault("mesnada.delegation.synthesizeFallback", parseEnvBool(v))
	}
	if v := os.Getenv("PANDO_DELEGATION_MAX_RESURRECTIONS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			viper.SetDefault("mesnada.delegation.maxResurrections", n)
		}
	}
	if v := os.Getenv("PANDO_DELEGATION_MAX_DEPTH"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			viper.SetDefault("mesnada.delegation.maxDepth", n)
		}
	}
	if v := os.Getenv("PANDO_DELEGATION_MAX_CONCURRENT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			viper.SetDefault("mesnada.delegation.maxConcurrent", n)
		}
	}
	if v := os.Getenv("PANDO_DELEGATION_RESURRECTION_TIMEOUT"); v != "" {
		viper.SetDefault("mesnada.delegation.resurrectionTimeout", v)
	}
	if v := os.Getenv("PANDO_DELEGATION_REUSE_WARM_INSTANCES"); v != "" {
		viper.SetDefault("mesnada.delegation.reuseWarmInstances", parseEnvBool(v))
	}
	if v := os.Getenv("PANDO_DELEGATION_AUTO_START_WARM_INSTANCE"); v != "" {
		viper.SetDefault("mesnada.delegation.autoStartWarmInstance", parseEnvBool(v))
	}
	if v := os.Getenv("PANDO_DELEGATION_WARM_INSTANCE_IDLE_TIMEOUT"); v != "" {
		viper.SetDefault("mesnada.delegation.warmInstanceIdleTimeout", v)
	}
	if v := os.Getenv("PANDO_DELEGATION_ALLOW_EXTERNAL_WARM_TARGETS"); v != "" {
		viper.SetDefault("mesnada.delegation.allowExternalWarmTargets", parseEnvBool(v))
	}
	if v := os.Getenv("PANDO_DELEGATION_ACCEPT_DELEGATIONS"); v != "" {
		viper.SetDefault("mesnada.delegation.acceptDelegations", parseEnvBool(v))
	}

	// Agent models are deliberately NOT defaulted here. Hardcoded per-provider
	// model IDs went stale as providers retired models (Copilot agents ended up
	// pinned to a gpt-4o that no longer exists), and they silently overrode the
	// coder model the user actually picked. Models are now resolved from the live
	// registry: the coder agent gets the best model of the first configured
	// provider (see setDefaultModelForAgent), and every other agent inherits the
	// coder model, which is also what propagateCoderModel applies when the user
	// switches it.
}

// hasAWSCredentials checks if AWS credentials are available in the environment.
func hasAWSCredentials() bool {
	// Bedrock API key (bearer token), read by the AWS SDK itself.
	if os.Getenv("AWS_BEARER_TOKEN_BEDROCK") != "" {
		return true
	}
	// Check for explicit AWS credentials
	if os.Getenv("AWS_ACCESS_KEY_ID") != "" && os.Getenv("AWS_SECRET_ACCESS_KEY") != "" {
		return true
	}

	// Check for AWS profile
	if os.Getenv("AWS_PROFILE") != "" || os.Getenv("AWS_DEFAULT_PROFILE") != "" {
		return true
	}

	// Check for AWS region
	if os.Getenv("AWS_REGION") != "" || os.Getenv("AWS_DEFAULT_REGION") != "" {
		return true
	}

	// Check if running on EC2 with instance profile
	if os.Getenv("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI") != "" ||
		os.Getenv("AWS_CONTAINER_CREDENTIALS_FULL_URI") != "" {
		return true
	}

	return false
}

// hasVertexAICredentials checks if VertexAI credentials are available in the environment.
func hasVertexAICredentials() bool {
	// Check for explicit VertexAI parameters
	// The location defaults to "global" (required by Gemini 3), so a project
	// alone is enough.
	return os.Getenv("VERTEXAI_PROJECT") != "" || os.Getenv("GOOGLE_CLOUD_PROJECT") != ""
}

func hasCopilotCredentials() bool {
	// Check for explicit Copilot parameters
	if token, _ := auth.LoadGitHubOAuthToken(); token != "" {
		return true
	}
	return false
}

// readConfig handles the result of reading a configuration file.
func readConfig(err error) error {
	if err == nil {
		return nil
	}

	// It's okay if the config file doesn't exist
	if _, ok := err.(viper.ConfigFileNotFoundError); ok {
		return nil
	}

	return fmt.Errorf("failed to read config: %w", err)
}

// mergeLocalConfig loads and merges configuration from the local (project)
// scope. The file is looked up in workingDir and, when absent there, in the
// parent directories up to the filesystem root (see FindLocalConfigFile), so a
// single config at the top of a workspace can serve several projects.
// Supports both JSON and TOML formats via Viper auto-detection.
func mergeLocalConfig(cfg *Config, workingDir string) {
	trustMu.Lock()
	untrusted = nil
	trustMu.Unlock()
	configFile := FindLocalConfigFile(workingDir)
	if configFile == "" {
		return
	}

	local := viper.New()
	local.SetConfigFile(configFile)

	// Merge local config if it exists
	if err := local.ReadInConfig(); err == nil {
		// Viper's map merge overwrites slices wholesale instead of appending, so a
		// project that defines providerAccounts would otherwise hide the global
		// (profile) accounts entirely. Capture both scopes before the merge and
		// re-merge them by ID so global accounts remain visible and selectable
		// alongside project-scoped ones. Persistence is unaffected because
		// updateCfgFile rewrites whichever file is being edited from its own
		// on-disk contents, not from this merged in-memory view.
		settings := filterProjectSettings(cfg, configFile, local.AllSettings())
		globalAccounts := toProviderAccountMaps(viper.Get("providerAccounts"))
		localAccounts := toProviderAccountMaps(settings["provideraccounts"])

		viper.MergeConfigMap(settings)

		if merged := mergeProviderAccountMaps(globalAccounts, localAccounts); merged != nil {
			viper.Set("providerAccounts", merged)
		}
	}
}

// toProviderAccountMaps coerces a raw viper value (a list of provider accounts as
// parsed from a config file) into a slice of generic maps. Returns nil when the
// value is absent or not a list.
func toProviderAccountMaps(v any) []map[string]any {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// providerAccountMapID extracts the account ID from a raw account map,
// tolerating the key-casing differences that can arise between config formats.
func providerAccountMapID(m map[string]any) string {
	for k, v := range m {
		if strings.EqualFold(k, "id") {
			if s, ok := v.(string); ok {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

// mergeProviderAccountMaps merges provider accounts from the global and local
// (project) scopes by ID. Local accounts take precedence and are listed first;
// global accounts whose ID is not redefined locally are appended so they stay
// visible and usable. Returns nil when neither scope defines any accounts, so
// the caller can leave viper untouched.
func mergeProviderAccountMaps(global, local []map[string]any) []map[string]any {
	if len(global) == 0 && len(local) == 0 {
		return nil
	}
	merged := make([]map[string]any, 0, len(global)+len(local))
	seen := make(map[string]bool, len(local))
	for _, m := range local {
		merged = append(merged, m)
		if id := providerAccountMapID(m); id != "" {
			seen[id] = true
		}
	}
	for _, m := range global {
		if id := providerAccountMapID(m); id != "" && seen[id] {
			continue
		}
		merged = append(merged, m)
	}
	return merged
}

func resolveLegacyGlobalConfigPath() (string, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get home directory: %w", err)
	}

	searchDirs := make([]string, 0, 2)
	xdgConfigHome := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME"))
	if xdgConfigHome != "" {
		searchDirs = append(searchDirs, filepath.Join(xdgConfigHome, appName()))
	}
	homeConfigDir := filepath.Join(homeDir, ".config", appName())
	if len(searchDirs) == 0 || searchDirs[len(searchDirs)-1] != homeConfigDir {
		searchDirs = append(searchDirs, homeConfigDir)
	}

	extensions := []string{"yaml", "yml", "toml", "json"}
	for _, dir := range searchDirs {
		for _, extension := range extensions {
			candidate := filepath.Join(dir, fmt.Sprintf("config.%s", extension))
			if _, err := os.Stat(candidate); err == nil {
				return candidate, nil
			} else if err != nil && !os.IsNotExist(err) {
				return "", fmt.Errorf("failed to stat config file: %w", err)
			}
		}
	}

	return "", nil
}

// applyDefaultValues sets default values for configuration fields that need processing.
func applyDefaultValues(cfg *Config) {
	// Set default MCP type if not specified
	for k, v := range cfg.MCPServers {
		if v.Type == "" {
			v.Type = MCPStdio
			cfg.MCPServers[k] = v
		}
	}

	normalizeInternalToolsDefaults(cfg)
	normalizeRemembrancesDefaults(cfg)
	normalizeMesnadaDelegationDefaults(cfg)
	normalizeMesnadaOrchestratorDefaults(cfg)
	normalizeTelemetryDefaults(cfg)
	migrateLegacyDecisionModel(cfg)
	normalizeModelAutoModeDefaults(cfg)
	refreshConfiguredDynamicModels(cfg)
	ensureAgentDefaults(cfg)
	// Load must never write the user's config file: seed in memory only.
	ensureEvaluatorDefaultModel(cfg, false)

	// Set CLIAssist defaults
	if cfg.CLIAssist.Timeout == 0 {
		cfg.CLIAssist.Timeout = 30
	}
}

// Default sizing knobs for the built-in tools. They are also declared as
// viper defaults, but a viper default only applies while the key is ABSENT
// from the config file -- and the config is rewritten from the whole struct
// on every edit (toml.Marshal in the persist path, with no omitempty on the
// TOML tags), so a knob that was zero in memory gets stamped into the file
// as an explicit 0 and shadows its default from then on. Re-applying them
// here keeps config.Get() honest for every consumer, including the TUI and
// the REST API, which display the raw config rather than the clamped value
// internal/uiauto.NewManager computes for itself.
const (
	defaultFetchMaxSizeMB         = 10
	defaultBrowserTimeoutSeconds  = 30
	defaultBrowserMaxSessions     = 3
	defaultDesktopMaxNodes        = 500
	defaultDesktopDepth           = 3
	defaultDesktopActionTimeoutS  = 10
	defaultDesktopSnapshotTTLSecs = 60
	defaultDesktopScreenshotScale = 1.0
	defaultDesktopBackend         = "auto"
)

// normalizeInternalToolsDefaults replaces non-positive sizing knobs with the
// documented defaults. A zero here is never a meaningful setting: it is
// either "never written" or "stamped by a config rewrite", and taking it
// literally means a 0-node observe budget, a 0-second timeout or (for
// BrowserMaxSessions, which is read straight from the config) a browser
// tool that refuses every session with "max browser sessions (0) reached".
func normalizeInternalToolsDefaults(cfg *Config) {
	it := cfg.InternalTools

	if it.FetchMaxSizeMB <= 0 {
		it.FetchMaxSizeMB = defaultFetchMaxSizeMB
	}
	if it.BrowserTimeout <= 0 {
		it.BrowserTimeout = defaultBrowserTimeoutSeconds
	}
	if it.BrowserMaxSessions <= 0 {
		it.BrowserMaxSessions = defaultBrowserMaxSessions
	}

	if strings.TrimSpace(it.DesktopBackend) == "" {
		it.DesktopBackend = defaultDesktopBackend
	}
	if it.DesktopMaxNodes <= 0 {
		it.DesktopMaxNodes = defaultDesktopMaxNodes
	}
	if it.DesktopDefaultDepth <= 0 {
		it.DesktopDefaultDepth = defaultDesktopDepth
	}
	if it.DesktopActionTimeout <= 0 {
		it.DesktopActionTimeout = defaultDesktopActionTimeoutS
	}
	if it.DesktopSnapshotTTL <= 0 {
		it.DesktopSnapshotTTL = defaultDesktopSnapshotTTLSecs
	}
	if it.DesktopScreenshotScale <= 0 {
		it.DesktopScreenshotScale = defaultDesktopScreenshotScale
	}

	cfg.InternalTools = it
}

func normalizeRemembrancesDefaults(cfg *Config) {
	rem := cfg.Remembrances
	rem.KBPath = strings.TrimSpace(rem.KBPath)

	if strings.TrimSpace(rem.DocumentEmbeddingProvider) == "" {
		rem.DocumentEmbeddingProvider = "ollama"
	}
	if strings.TrimSpace(rem.DocumentEmbeddingModel) == "" {
		rem.DocumentEmbeddingModel = "nomic-embed-text"
	}

	if rem.UseSameModel {
		// When UseSameModel is explicitly set, propagate doc settings to code.
		rem.CodeEmbeddingProvider = rem.DocumentEmbeddingProvider
		rem.CodeEmbeddingModel = rem.DocumentEmbeddingModel
		rem.CodeEmbeddingBaseURL = rem.DocumentEmbeddingBaseURL
		rem.CodeEmbeddingAPIKey = rem.DocumentEmbeddingAPIKey
	} else {
		// Keep independent code embedding settings; apply defaults only when empty.
		if strings.TrimSpace(rem.CodeEmbeddingProvider) == "" {
			rem.CodeEmbeddingProvider = rem.DocumentEmbeddingProvider
		}
		if strings.TrimSpace(rem.CodeEmbeddingModel) == "" {
			rem.CodeEmbeddingModel = rem.DocumentEmbeddingModel
		}
	}

	// Relevance filter knobs: viper defaults do not reach this struct, so the
	// documented defaults are applied here and the settings payload shows them.
	if rem.ContextEnrichmentDecisionFilterThreshold <= 0 {
		rem.ContextEnrichmentDecisionFilterThreshold = DefaultDecisionFilterThreshold
	}
	if rem.ContextEnrichmentDecisionFilterMaxCandidates <= 0 {
		rem.ContextEnrichmentDecisionFilterMaxCandidates = DefaultDecisionFilterMaxCandidates
	}
	if rem.ContextEnrichmentDecisionFilterMaxCandidateChars <= 0 {
		rem.ContextEnrichmentDecisionFilterMaxCandidateChars = DefaultDecisionFilterMaxCandidateChars
	}

	cfg.Remembrances = rem
}

// normalizeMesnadaDelegationDefaults restores the documented delegation caps and
// timeout when viper.Unmarshal returned their zero value. This works around
// viper's nested-default shadowing: when a config file sets any sibling key under
// [Mesnada] (e.g. Enabled) without a [Mesnada.Delegation] table, the
// mesnada.delegation.* defaults are dropped during unmarshal and the int/string
// caps come back as 0/"". A zero value here therefore means "user did not set
// it" — if the user had provided a [Mesnada.Delegation] table, unmarshal would
// have read their explicit values correctly. Documented consequence: an explicit
// cap of 0 is treated as "use the default" rather than "unlimited"; use a large
// value for effectively-unlimited. The default-OFF booleans need no fallback:
// shadowing yields false, which is already their default. AutoStartWarmInstance
// is the exception and is restored below.
func normalizeMesnadaDelegationDefaults(cfg *Config) {
	d := &cfg.Mesnada.Delegation
	// AutoStartWarmInstance is the only delegation boolean whose documented
	// default is true, so the shadowing above silently turns "the user said
	// nothing" into an explicit false, and warm routing degrades to reuse-only
	// (delegations cold-spawn a CLI instead of starting the project's instance).
	// viper's key lookup does not suffer the shadowing that Unmarshal does: it
	// consults the config file first and the registered default second, so an
	// explicit false in a [Mesnada.Delegation] table still wins here.
	if d.MaxResurrections == 0 {
		d.MaxResurrections = defaultDelegationMaxResurrections
	}
	if d.MaxDepth == 0 {
		d.MaxDepth = defaultDelegationMaxDepth
	}
	if d.MaxConcurrent == 0 {
		d.MaxConcurrent = defaultDelegationMaxConcurrent
	}
	if strings.TrimSpace(d.ResurrectionTimeout) == "" {
		d.ResurrectionTimeout = defaultDelegationResurrectionTimeout
	}
	// WarmInstanceIdleTimeout has no "documented non-zero default" — its default
	// is disabled. Normalize a blank (e.g. dropped by viper shadowing) to the
	// explicit "0" so GET responses round-trip a stable, parseable value.
	if strings.TrimSpace(d.WarmInstanceIdleTimeout) == "" {
		d.WarmInstanceIdleTimeout = "0"
	}
	// Breaker knobs follow the same "zero means the user said nothing" rule as
	// the caps above. Their boolean switches are inverted (…Disabled) precisely so
	// shadowing yields false = ACTIVE and needs no fallback here.
	if d.MaxTaskRetries == 0 {
		d.MaxTaskRetries = defaultDelegationMaxTaskRetries
	}
	if strings.TrimSpace(d.RateLimitCooldown) == "" {
		d.RateLimitCooldown = defaultDelegationRateLimitCooldown
	}
	if strings.TrimSpace(d.RecentSuccessWindow) == "" {
		d.RecentSuccessWindow = defaultDelegationRecentSuccessWindow
	}
	// The event log follows the caps rule for its retention bound; its switch is
	// inverted so shadowing yields false = log ACTIVE.
	if d.EventLogMaxEntries == 0 {
		d.EventLogMaxEntries = defaultDelegationEventLogMaxEntries
	}
	// Blackboard GC bounds follow the same "zero means unset" rule so a shadowed
	// 0 restores the default instead of silently disabling garbage collection.
	if d.BlackboardMaxEntriesPerSwarm == 0 {
		d.BlackboardMaxEntriesPerSwarm = defaultDelegationBlackboardMaxEntries
	}
	if strings.TrimSpace(d.BlackboardTTL) == "" {
		d.BlackboardTTL = defaultDelegationBlackboardTTL
	}
}

// normalizeMesnadaOrchestratorDefaults restores the documented dispatcher
// defaults dropped by the same viper nested-default shadowing described above:
// a config file with any [Mesnada] key but no [Mesnada.Orchestrator] table makes
// MaxParallel unmarshal as 0. That mattered little while MaxParallel was
// advertised but never enforced; now that it is a real concurrency cap, a
// shadowed 0 would silently mean "unlimited" and the setting the UI shows would
// be a lie. As with the delegation caps, an explicit 0 is therefore read as "use
// the default" — configure a large value for effectively unlimited.
func normalizeMesnadaOrchestratorDefaults(cfg *Config) {
	o := &cfg.Mesnada.Orchestrator
	if o.MaxParallel == 0 {
		o.MaxParallel = defaultOrchestratorMaxParallel
	}
	if strings.TrimSpace(o.ClaimTTL) == "" {
		o.ClaimTTL = defaultOrchestratorClaimTTL
	}
	if strings.TrimSpace(o.DispatchInterval) == "" {
		o.DispatchInterval = defaultOrchestratorDispatchInterval
	}
	// MaxPerEngine has no documented non-zero default: 0 genuinely means "no
	// per-engine cap", so it is left alone.
	o.DisabledEngines = NormalizeMesnadaDisabledEngines(o.DisabledEngines)
}

// MaxAGUISystemPromptBytes caps [AGUI] SystemPrompt and
// [AGUI.Profiles.<name>] SystemPrompt (32 KiB): the text is sent with every
// model request, so an unbounded value would silently burn context.
const MaxAGUISystemPromptBytes = 32 * 1024

// aguiProfileKnownKeys is the set of AGUIProfile field keys, lowercased to
// match viper's case-insensitive key normalization (confirmed empirically:
// viper lowercases both map keys and their nested keys on decode). It is
// what lets validateAGUIProfiles refuse an unrecognized key inside an
// [AGUI.Profiles.<name>] block instead of silently dropping it, unlike a
// stray top-level agent entry (pruned above in Validate): a typoed profile
// key (e.g. "Persnoa") would otherwise silently produce an unrestricted
// profile instead of the one the operator wrote.
var aguiProfileKnownKeys = map[string]bool{
	"base":         true,
	"model":        true,
	"persona":      true,
	"prompt":       true,
	"systemprompt": true,
	"tools":        true,
	"denytools":    true,
	"mesnada":      true,
}

// validateAGUIProfiles enforces the PANDO-US-0012 schema rules for
// [AGUI.Profiles.<name>] blocks:
//   - a profile's Base must be a known built-in agent (see IsKnownAgent);
//   - a profile name must not collide with a KnownAgentNames entry, since
//     the adapter resolves one route-name namespace against both profiles
//     and built-in agents (internal/agui.Runtime.resolveAgent) and a
//     collision would make one of the two unreachable;
//   - an unrecognized key inside a profile block is a hard error rather
//     than the silent pruning a stray top-level agent entry gets.
//
// The key check reads viper's raw settings tree directly (rather than
// relying on cfg.AGUI.Profiles, which only reflects known fields after
// decode) because that is the only place an unknown key is still visible:
// viper/mapstructure decoding into AGUIProfile silently discards it.
func validateAGUIProfiles(c *Config) error {
	if len(c.AGUI.SystemPrompt) > MaxAGUISystemPromptBytes {
		return fmt.Errorf("agui: SystemPrompt is %d bytes, max %d", len(c.AGUI.SystemPrompt), MaxAGUISystemPromptBytes)
	}
	for name, prof := range c.AGUI.Profiles {
		if IsKnownAgent(AgentName(name)) {
			return fmt.Errorf("agui profile %q: name collides with a built-in agent name", name)
		}
		if !IsKnownAgent(prof.Base) {
			return fmt.Errorf("agui profile %q: unknown base agent %q", name, prof.Base)
		}
		if len(prof.SystemPrompt) > MaxAGUISystemPromptBytes {
			return fmt.Errorf("agui profile %q: SystemPrompt is %d bytes, max %d", name, len(prof.SystemPrompt), MaxAGUISystemPromptBytes)
		}
	}

	raw, ok := viper.Get("agui.profiles").(map[string]interface{})
	if !ok {
		return nil
	}
	for name, entry := range raw {
		block, ok := entry.(map[string]interface{})
		if !ok {
			continue
		}
		for key := range block {
			if !aguiProfileKnownKeys[strings.ToLower(key)] {
				return fmt.Errorf("agui profile %q: unknown key %q", name, key)
			}
		}
	}
	return nil
}

// It validates model IDs and providers, ensuring they are supported.
func validateAgent(cfg *Config, name AgentName, agent Agent) error {
	// Check if model exists
	// TODO:	If a copilot model is specified, but model is not found,
	// 		 	it might be new model. The https://api.githubcopilot.com/models
	// 		 	endpoint should be queried to validate if the model is supported.
	model, modelExists := models.SupportedModels()[agent.Model]
	if !modelExists {
		// A model an account declares as passthrough is valid without a
		// catalogue entry (CORE-15): register a minimal one so every later
		// lookup finds it.
		if m, ok := registerPassthroughModel(cfg, agent.Model); ok {
			model, modelExists = m, true
		}
	}
	if !modelExists {
		// Before discarding the user's selection, try to resolve a non-canonical or
		// legacy model ID (e.g. a bare "gpt-5.4-mini" saved by an older web-UI) to its
		// registered canonical form ("copilot.gpt-5.4-mini"). This keeps the configured
		// model instead of silently reverting it to a provider default on every reload.
		if resolved, ok := models.ResolveModelID(agent.Model); ok {
			logging.Info("resolved non-canonical agent model to registered ID",
				"agent", name,
				"configured_model", agent.Model,
				"resolved_model", resolved)
			agent.Model = resolved
			cfg.Agents[name] = agent
			model, modelExists = models.SupportedModels()[resolved]
		}
	}
	if !modelExists {
		logging.Warn("unsupported model configured, reverting to default",
			"agent", name,
			"configured_model", agent.Model)

		// Set default model based on available providers
		if setDefaultModelForAgent(cfg, name) {
			logging.Info("set default model for agent", "agent", name, "model", cfg.Agents[name].Model)
		} else {
			logging.Warn("no valid provider available for agent, model selection required",
				"agent", name)
		}
		return nil
	}

	// Check if provider for the model is configured
	provider := model.Provider
	providerCfg, providerExists := cfg.Providers[provider]

	if !providerExists {
		if provider == models.ProviderCopilot && hasCopilotCredentials() {
			cfg.Providers[provider] = Provider{}
			logging.Info("added Copilot provider from saved login session")
		} else {
			// Provider not configured, check if we have environment variables
			apiKey := getProviderAPIKey(provider)
			if apiKey == "" {
				logging.Warn("provider not configured for model, reverting to default",
					"agent", name,
					"model", agent.Model,
					"provider", provider)

				// Set default model based on available providers
				if setDefaultModelForAgent(cfg, name) {
					logging.Info("set default model for agent", "agent", name, "model", cfg.Agents[name].Model)
				} else {
					logging.Warn("no valid provider available for agent, model selection required",
						"agent", name)
				}
			} else {
				// Add provider with API key from environment
				cfg.Providers[provider] = Provider{
					APIKey: apiKey,
				}
				logging.Info("added provider from environment", "provider", provider)
			}
		}
	} else if providerCfg.Disabled || (providerRequiresAPIKey(provider) && providerCfg.APIKey == "" && !providerCfg.Disabled) || (provider == models.ProviderCopilot && !hasCopilotCredentials()) {
		// Provider is disabled or has no API key
		logging.Warn("provider is disabled or has no API key, reverting to default",
			"agent", name,
			"model", agent.Model,
			"provider", provider)

		// Set default model based on available providers
		if setDefaultModelForAgent(cfg, name) {
			logging.Info("set default model for agent", "agent", name, "model", cfg.Agents[name].Model)
		} else {
			// No usable provider is configured yet (fresh install / initial state
			// before the user sets up any provider). Don't abort config load: warn
			// and leave the agent without a model — the model is selected later from
			// the TUI/Web UI setup, exactly like the provider-missing branch above.
			// Returning an error here would make Pando fail to start with no
			// providers configured.
			logging.Warn("no valid provider available for agent, model selection required",
				"agent", name)
		}
	}

	// MaxTokens = 0 means Auto mode: budget is resolved at runtime by ResolveAgentMaxTokens.
	// Manual overrides (MaxTokens > 0) are accepted as-is; no clamping here.

	// A passthrough model's reasoning controls belong to whoever resolves it
	// (the gateway), so there is nothing here to default, repair or clear.
	if isPassthroughModel(cfg, agent.Model) {
		return nil
	}

	// Validate reasoning effort for models that support reasoning
	if model.CanReason && provider == models.ProviderOpenAI || provider == models.ProviderLocal {
		if agent.ReasoningEffort == "" {
			// Set default reasoning effort for models that support it
			logging.Info("setting default reasoning effort for model that supports reasoning",
				"agent", name,
				"model", agent.Model)

			// Update the agent with default reasoning effort
			updatedAgent := cfg.Agents[name]
			updatedAgent.ReasoningEffort = "medium"
			cfg.Agents[name] = updatedAgent
		} else {
			// Check if reasoning effort is valid (low, medium, high)
			effort := strings.ToLower(agent.ReasoningEffort)
			if effort != "low" && effort != "medium" && effort != "high" {
				logging.Warn("invalid reasoning effort, setting to medium",
					"agent", name,
					"model", agent.Model,
					"reasoning_effort", agent.ReasoningEffort)

				// Update the agent with valid reasoning effort
				updatedAgent := cfg.Agents[name]
				updatedAgent.ReasoningEffort = "medium"
				cfg.Agents[name] = updatedAgent
			}
		}
	} else if !model.CanReason && agent.ReasoningEffort != "" {
		// Model doesn't support reasoning but reasoning effort is set
		logging.Warn("model doesn't support reasoning but reasoning effort is set, ignoring",
			"agent", name,
			"model", agent.Model,
			"reasoning_effort", agent.ReasoningEffort)

		// Update the agent to remove reasoning effort
		updatedAgent := cfg.Agents[name]
		updatedAgent.ReasoningEffort = ""
		cfg.Agents[name] = updatedAgent
	}

	// Validate thinking mode for Anthropic models that support reasoning
	if model.CanReason && provider == models.ProviderAnthropic {
		switch agent.ThinkingMode {
		case ThinkingDisabled, ThinkingLow, ThinkingMedium, ThinkingHigh:
			// valid, keep as-is
		case "":
			// Set default thinking mode to medium for Anthropic reasoning models
			logging.Info("setting default thinking mode for anthropic reasoning model",
				"agent", name,
				"model", agent.Model)
			updatedAgent := cfg.Agents[name]
			updatedAgent.ThinkingMode = ThinkingMedium
			cfg.Agents[name] = updatedAgent
		default:
			logging.Warn("invalid thinking mode, setting to medium",
				"agent", name,
				"model", agent.Model,
				"thinking_mode", agent.ThinkingMode)
			updatedAgent := cfg.Agents[name]
			updatedAgent.ThinkingMode = ThinkingMedium
			cfg.Agents[name] = updatedAgent
		}
	} else if provider != models.ProviderAnthropic && agent.ThinkingMode != "" {
		// Non-Anthropic model has thinking mode set, clear it
		updatedAgent := cfg.Agents[name]
		updatedAgent.ThinkingMode = ""
		cfg.Agents[name] = updatedAgent
	}

	return nil
}

// validate checks if the configuration is valid and applies defaults where needed.
func validate(cfg *Config) error {
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	logModelAutoModeValidation(cfg)

	if err := validateCronJobs(cfg.CronJobs); err != nil {
		return err
	}

	// Telemetry is deliberately NOT validated here: normalizeTelemetryDefaults
	// (called from applyDefaultValues, earlier in Load, before Validate runs)
	// already repairs/defaults cfg.Telemetry so it is always well-formed by
	// this point — see its doc. A bad telemetry.* value in the config file
	// must never fail Load (code review finding): validateTelemetryConfig is
	// still used, strictly, by the interactive Settings write paths instead.

	// Drop any stray/legacy agent entries whose name is not a recognized built-in
	// agent (e.g. a malformed "cliassist" key sitting next to the canonical
	// "cli-assist"). These would otherwise surface as phantom duplicate agents in
	// the TUI and web-UI settings.
	for name := range cfg.Agents {
		if !IsKnownAgent(name) {
			logging.Warn("removing unknown agent entry from config", "agent", name)
			delete(cfg.Agents, name)
		}
	}

	// UseDecisionModel is only meaningful for the persona-selector agent; drop
	// it elsewhere instead of failing the load.
	for name, agent := range cfg.Agents {
		if agent.UseDecisionModel && name != AgentPersonaSelector {
			logging.Warn("ignoring useDecisionModel on agent that does not support it", "agent", name)
			agent.UseDecisionModel = false
			cfg.Agents[name] = agent
		}
	}

	// Validate agent models
	for name, agent := range cfg.Agents {
		if err := validateAgent(cfg, name, agent); err != nil {
			return err
		}
	}

	if err := validateAGUIProfiles(cfg); err != nil {
		return err
	}

	// Validate providers
	for provider, providerCfg := range cfg.Providers {
		if provider == models.ProviderCopilot {
			if providerCfg.Disabled {
				continue
			}
			if hasCopilotCredentials() {
				continue
			}
		}
		if providerRequiresAPIKey(provider) && providerCfg.APIKey == "" && !providerCfg.Disabled {
			logging.Warn("provider has no API key, marking as disabled", "provider", provider)
			providerCfg.Disabled = true
			cfg.Providers[provider] = providerCfg
		}
	}

	// Validate new-style provider accounts
	for i, acc := range cfg.ProviderAccounts {
		if acc.Disabled {
			continue
		}
		if acc.Type == models.ProviderCopilot && hasCopilotCredentials() {
			continue
		}
		if IsSecretRef(acc.APIKey) {
			// Resolved at use; an unset variable is warned about there, and
			// disabling here would be written back to the file on a save.
			continue
		}
		if providerAccountRequiresAPIKey(acc.Type) && strings.TrimSpace(acc.APIKey) == "" {
			logging.Warn("provider account has no API key, marking as disabled", "account", acc.ID, "type", acc.Type)
			cfg.ProviderAccounts[i].Disabled = true
		}
	}

	// Validate LSP configurations
	for language, lspConfig := range cfg.LSP {
		if lspConfig.Command == "" && !lspConfig.Disabled {
			logging.Warn("LSP configuration has no command, marking as disabled", "language", language)
			lspConfig.Disabled = true
			cfg.LSP[language] = lspConfig
		}
	}

	// Validate evaluator configuration.
	//
	// On a fresh install with no provider configured yet, no coder model can be
	// resolved, so ensureEvaluatorDefaultModel cannot seed an evaluator model.
	// The generated default config enables the evaluator, so aborting here would
	// make Pando fail to start in that initial state. Instead, degrade gracefully:
	// disable the evaluator in memory (the config file keeps Enabled = true). Once
	// a provider and coder model are configured, ensureEvaluatorDefaultModel seeds
	// the evaluator model, and it becomes active again on the next
	// load.
	if cfg.Evaluator.Enabled && strings.TrimSpace(string(cfg.Evaluator.Model)) == "" {
		logging.Warn("evaluator enabled but no model available; disabling evaluator until a model is configured")
		cfg.Evaluator.Enabled = false
	}

	if cfg.Goal.MaxIterations <= 0 {
		cfg.Goal.MaxIterations = 20
	}
	if strings.TrimSpace(cfg.Goal.MaxDuration) == "" {
		cfg.Goal.MaxDuration = "1h"
	}
	if cfg.Goal.StallIterations <= 0 {
		cfg.Goal.StallIterations = 3
	}
	if cfg.Goal.MaxIterations <= 0 {
		return fmt.Errorf("goal.maxIterations must be greater than zero")
	}
	if cfg.Goal.StallIterations <= 0 {
		return fmt.Errorf("goal.stallIterations must be greater than zero")
	}
	maxDuration, err := time.ParseDuration(strings.TrimSpace(cfg.Goal.MaxDuration))
	if err != nil {
		return fmt.Errorf("goal.maxDuration must be a valid duration: %w", err)
	}
	if maxDuration <= 0 {
		return fmt.Errorf("goal.maxDuration must be greater than zero")
	}

	return nil
}

// Validate checks the configuration in effect.
func Validate() error {
	return validate(Get())
}

// migrateProvidersToAccounts migrates the legacy Providers map to the new
// ProviderAccounts slice if ProviderAccounts is empty and Providers has entries.
// The migration is applied in memory only; it is persisted the next time
// the config is saved via updateCfgFile.
func migrateProvidersToAccounts(c *Config) {
	if len(c.ProviderAccounts) > 0 {
		return // already using new format
	}
	if len(c.Providers) == 0 {
		return // nothing to migrate
	}

	providerNames := make([]string, 0, len(c.Providers))
	for name := range c.Providers {
		providerNames = append(providerNames, string(name))
	}
	sort.Strings(providerNames)

	for _, name := range providerNames {
		p := c.Providers[models.ModelProvider(name)]
		if !providerEntryHasCredentials(models.ModelProvider(name), p) {
			// A credential-less section (typically the commented-out example left
			// uncommented by an older config template) is not a real account: it
			// would surface a provider the user never configured, with models that
			// can never answer. Drop it from the legacy migration.
			logging.Debug("skipping credential-less provider during account migration", "provider", name)
			delete(c.Providers, models.ModelProvider(name))
			continue
		}
		c.ProviderAccounts = append(c.ProviderAccounts, ProviderAccount{
			ID:          name,
			DisplayName: capitalizeFirst(name),
			Type:        models.ModelProvider(name),
			APIKey:      p.APIKey,
			BaseURL:     p.BaseURL,
			Disabled:    p.Disabled,
		})
	}
	logging.Info("migrated legacy providers to provider accounts", "count", len(c.ProviderAccounts))
}

// providerEntryHasCredentials reports whether a legacy [Providers.x] entry is
// backed by usable credentials: an explicit API key, an API key in the
// environment, or a stored OAuth session (Claude / Copilot). Providers that
// need no key at all (Ollama, llama.cpp, local, ...) always qualify, as do
// entries explicitly disabled by the user, which must be preserved so the
// opt-out survives.
func providerEntryHasCredentials(provider models.ModelProvider, p Provider) bool {
	if p.Disabled {
		return true
	}
	if !providerRequiresAPIKey(provider) {
		return true
	}
	if strings.TrimSpace(p.APIKey) != "" {
		return true
	}
	if strings.TrimSpace(getProviderAPIKey(provider)) != "" {
		return true
	}
	switch provider {
	case models.ProviderCopilot:
		return hasCopilotCredentials()
	case models.ProviderBedrock:
		return hasAWSCredentials()
	case models.ProviderVertexAI:
		return hasVertexAICredentials()
	}
	return false
}

// syncProvidersFromAccounts rebuilds the legacy cfg.Providers map entries for
// any provider type that has a corresponding ProviderAccount. This ensures that
// local providerAccounts take precedence over profile-level legacy providers:
// only the first account per provider type is used (same semantics as
// ResolveProviderAccountForType).
func syncProvidersFromAccounts(c *Config) {
	if len(c.ProviderAccounts) == 0 {
		return
	}
	if c.Providers == nil {
		c.Providers = make(map[models.ModelProvider]Provider)
	}
	seen := make(map[models.ModelProvider]bool)
	for _, acc := range c.ProviderAccounts {
		if seen[acc.Type] {
			continue
		}
		seen[acc.Type] = true
		c.Providers[acc.Type] = Provider{
			APIKey:   ResolveSecretRef(acc.APIKey),
			BaseURL:  acc.BaseURL,
			Disabled: acc.Disabled,
		}
	}
}

func capitalizeFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// GetProviderAccounts returns all configured provider accounts.
func GetProviderAccounts() []ProviderAccount {
	cfg := Get()
	if cfg == nil {
		return nil
	}
	migrateProvidersToAccounts(cfg)
	result := make([]ProviderAccount, len(cfg.ProviderAccounts))
	copy(result, cfg.ProviderAccounts)
	return result
}

// GetProviderAccount returns the provider account with the given ID.
func GetProviderAccount(id string) (*ProviderAccount, bool) {
	cfg := Get()
	if cfg == nil {
		return nil, false
	}
	for i := range cfg.ProviderAccounts {
		if cfg.ProviderAccounts[i].ID == id {
			acc := cfg.ProviderAccounts[i]
			return &acc, true
		}
	}
	return nil, false
}

// AddProviderAccount adds a new provider account and persists the change.
func AddProviderAccount(account ProviderAccount) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	if account.ID == "" {
		return fmt.Errorf("provider account ID is required")
	}
	if account.Type == "" {
		return fmt.Errorf("provider account type is required")
	}
	for _, existing := range cfg.ProviderAccounts {
		if existing.ID == account.ID {
			return fmt.Errorf("provider account with ID %q already exists", account.ID)
		}
	}
	if account.Type == models.ProviderCopilot {
		// Copilot authenticates through GitHub OAuth only; it never stores an API key.
		account.APIKey = ""
	}
	cfg.ProviderAccounts = append(cfg.ProviderAccounts, account)
	if err := updateCfgFile(cfg, func(c *Config) {
		c.ProviderAccounts = append(c.ProviderAccounts, account)
	}); err != nil {
		cfg.ProviderAccounts = cfg.ProviderAccounts[:len(cfg.ProviderAccounts)-1]
		return err
	}
	// Provider accounts are the host's link to a paying account, so a fleet
	// manager needs to know when the set of them moves. The event carries the
	// identity of the account only; credentials never leave this package.
	extevents.ProviderAccountAdded(account.ID, string(account.Type), account.Disabled)
	return nil
}

// UpdateProviderAccount updates an existing provider account by ID.
// If the APIKey in updated is empty, the existing key is preserved.
func UpdateProviderAccount(id string, updated ProviderAccount) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	idx := -1
	for i := range cfg.ProviderAccounts {
		if cfg.ProviderAccounts[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("provider account %q not found", id)
	}
	if updated.Type == models.ProviderCopilot {
		// Copilot authenticates through GitHub OAuth only; it never stores an API key.
		updated.APIKey = ""
	} else if strings.TrimSpace(updated.APIKey) == "" {
		updated.APIKey = cfg.ProviderAccounts[idx].APIKey
	}
	updated.ID = id
	old := cfg.ProviderAccounts[idx]
	cfg.ProviderAccounts[idx] = updated
	if err := updateCfgFile(cfg, func(c *Config) {
		for i := range c.ProviderAccounts {
			if c.ProviderAccounts[i].ID == id {
				c.ProviderAccounts[i] = updated
				return
			}
		}
	}); err != nil {
		cfg.ProviderAccounts[idx] = old
		return err
	}
	extevents.ProviderAccountUpdated(id, string(updated.Type), updated.Disabled)
	return nil
}

// DeleteProviderAccount removes the provider account with the given ID.
func DeleteProviderAccount(id string) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	idx := -1
	for i := range cfg.ProviderAccounts {
		if cfg.ProviderAccounts[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("provider account %q not found", id)
	}
	removed := cfg.ProviderAccounts[idx]
	cfg.ProviderAccounts = append(cfg.ProviderAccounts[:idx], cfg.ProviderAccounts[idx+1:]...)
	if err := updateCfgFile(cfg, func(c *Config) {
		for i := range c.ProviderAccounts {
			if c.ProviderAccounts[i].ID == id {
				c.ProviderAccounts = append(c.ProviderAccounts[:i], c.ProviderAccounts[i+1:]...)
				return
			}
		}
	}); err != nil {
		newSlice := make([]ProviderAccount, len(cfg.ProviderAccounts)+1)
		copy(newSlice[:idx], cfg.ProviderAccounts[:idx])
		newSlice[idx] = removed
		copy(newSlice[idx+1:], cfg.ProviderAccounts[idx:])
		cfg.ProviderAccounts = newSlice
		return err
	}
	extevents.ProviderAccountRemoved(removed.ID, string(removed.Type))
	return nil
}

// SetProviderAccountDisabled enables or disables the provider account with the given ID.
func SetProviderAccountDisabled(id string, disabled bool) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	for i := range cfg.ProviderAccounts {
		if cfg.ProviderAccounts[i].ID == id {
			old := cfg.ProviderAccounts[i]
			cfg.ProviderAccounts[i].Disabled = disabled
			if err := updateCfgFile(cfg, func(c *Config) {
				for j := range c.ProviderAccounts {
					if c.ProviderAccounts[j].ID == id {
						c.ProviderAccounts[j].Disabled = disabled
						return
					}
				}
			}); err != nil {
				cfg.ProviderAccounts[i] = old
				return err
			}
			extevents.ProviderAccountUpdated(id, string(cfg.ProviderAccounts[i].Type), disabled)
			return nil
		}
	}
	return fmt.Errorf("provider account %q not found", id)
}

// providerAccountRequiresAPIKey returns true if the given provider type requires an API key.
func providerAccountRequiresAPIKey(providerType models.ModelProvider) bool {
	switch providerType {
	// An openai-compatible endpoint is identified by its base URL and is
	// very often an unauthenticated gateway on a private network.
	case models.ProviderCopilot, models.ProviderOllama, models.ProviderLlamaCpp, models.ProviderOpenAICompatible:
		return false
	default:
		return true
	}
}

// ResolveProviderAccountByID returns the ProviderAccount with the given ID.
// Returns an error if the config is not loaded or no account with that ID exists.
func ResolveProviderAccountByID(id string) (*ProviderAccount, error) {
	cfg := Get()
	if cfg == nil {
		return nil, fmt.Errorf("config not loaded")
	}
	if id == "" {
		return nil, fmt.Errorf("account ID is empty")
	}
	for i := range cfg.ProviderAccounts {
		if cfg.ProviderAccounts[i].ID == id {
			acc := cfg.ProviderAccounts[i].Resolved()
			return &acc, nil
		}
	}
	return nil, fmt.Errorf("provider account %q not found", id)
}

// ResolveProviderAccountForType returns the first non-disabled ProviderAccount of the given
// provider type. It checks ProviderAccounts (new format) first so that locally configured
// accounts take precedence over profile-level legacy providers. Falls back to the legacy
// Providers map for backward compatibility.
func ResolveProviderAccountForType(providerType models.ModelProvider) (*ProviderAccount, error) {
	cfg := Get()
	if cfg == nil {
		return nil, fmt.Errorf("config not loaded")
	}
	// Check ProviderAccounts (new format) first — local config takes priority.
	for i := range cfg.ProviderAccounts {
		acc := cfg.ProviderAccounts[i]
		if acc.Type == providerType && !acc.Disabled {
			acc = acc.Resolved()
			return &acc, nil
		}
	}
	// Fall back to legacy Providers map for backward compatibility.
	if p, ok := cfg.Providers[providerType]; ok && !p.Disabled {
		return &ProviderAccount{
			ID:       string(providerType),
			Type:     providerType,
			APIKey:   p.APIKey,
			BaseURL:  p.BaseURL,
			Disabled: p.Disabled,
		}, nil
	}
	return nil, fmt.Errorf("no configured account for provider %s", providerType)
}

// AccountsForProviderType returns all non-disabled accounts of the given provider type.
func AccountsForProviderType(providerType models.ModelProvider) []ProviderAccount {
	cfg := Get()
	if cfg == nil {
		return nil
	}
	var result []ProviderAccount
	for _, acc := range cfg.ProviderAccounts {
		if acc.Type == providerType && !acc.Disabled {
			result = append(result, acc.Resolved())
		}
	}
	return result
}

// getProviderAPIKey gets the API key for a provider from environment variables
func getProviderAPIKey(provider models.ModelProvider) string {
	switch provider {
	case models.ProviderAnthropic:
		return os.Getenv("ANTHROPIC_API_KEY")
	case models.ProviderOpenAI:
		return os.Getenv("OPENAI_API_KEY")
	case models.ProviderGemini:
		return os.Getenv("GEMINI_API_KEY")
	case models.ProviderGROQ:
		return os.Getenv("GROQ_API_KEY")
	case models.ProviderAzure:
		return os.Getenv("AZURE_OPENAI_API_KEY")
	case models.ProviderOpenRouter:
		return os.Getenv("OPENROUTER_API_KEY")
	case models.ProviderOllama:
		return os.Getenv("OLLAMA_API_KEY")
	case models.ProviderBedrock:
		if hasAWSCredentials() {
			return "aws-credentials-available"
		}
	case models.ProviderVertexAI:
		if hasVertexAICredentials() {
			return "vertex-ai-credentials-available"
		}
	}
	return ""
}

// setDefaultModelForAgent sets a default model for an agent based on available providers.
// MaxTokens is left at 0 so ResolveAgentMaxTokens picks the automatic budget at runtime.
// setDefaultModelForAgent seeds a model for an agent that has none.
//
// Only the coder agent resolves a model of its own, and it does so against the
// live model registry instead of a hardcoded ID, so a provider retiring a model
// can no longer leave an agent pinned to something that does not exist. Every
// other agent inherits the coder model; when the coder has no model yet the
// agent is simply left empty and the user picks one from the TUI/Web UI.
func setDefaultModelForAgent(cfg *Config, agent AgentName) bool {
	if cfg == nil {
		return false
	}
	if cfg.Agents == nil {
		cfg.Agents = make(map[AgentName]Agent)
	}

	if agent == AgentFetch {
		// The fetch agent follows the summarizer (the small one-shot model)
		// rather than the coder. Seeded in memory only, so a later summarizer
		// change is picked up again on the next load.
		if m := cfg.Agents[AgentSummarizer].Model; strings.TrimSpace(string(m)) != "" {
			if _, ok := models.SupportedModels()[m]; ok {
				cfg.Agents[agent] = agentInheritingModel(cfg.Agents[agent], m)
				return true
			}
		}
	}
	if agent != AgentCoder {
		coderModel := cfg.Agents[AgentCoder].Model
		if strings.TrimSpace(string(coderModel)) == "" {
			return false
		}
		if _, ok := models.SupportedModels()[coderModel]; !ok {
			return false
		}
		cfg.Agents[agent] = agentInheritingModel(cfg.Agents[agent], coderModel)
		return true
	}

	model, ok := defaultCoderModel(cfg)
	if !ok {
		return false
	}
	cfg.Agents[AgentCoder] = agentInheritingModel(cfg.Agents[AgentCoder], model.ID)
	return true
}

// agentInheritingModel returns base with modelID applied, keeping the manual
// MaxTokens override and dropping controls the new model may not accept
// (reasoning effort / thinking mode are re-validated by validateAgent).
func agentInheritingModel(base Agent, modelID models.ModelID) Agent {
	// Keep every other knob (AutoCompact, threshold, context window override):
	// a model change must not reset the user's context management settings.
	base.Model = modelID
	return base
}

// ResolveAutoCompact returns the effective auto-compaction switch for an
// agent. The coder always auto-compacts: without it a long session only ends
// in a context-overflow error. Other agents use their own value when it is
// explicitly set, otherwise the global AutoCompact.
func ResolveAutoCompact(name AgentName, global bool, a Agent) bool {
	if name == AgentCoder {
		return true
	}
	if a.AutoCompact != nil {
		return *a.AutoCompact
	}
	return global
}

// defaultCoderModel picks the strongest usable model for the first provider that
// has credentials, following the documented provider preference order. It reads
// the live registry (static catalog + dynamically discovered provider models),
// so it stays correct as providers add and retire models.
func defaultCoderModel(cfg *Config) (models.Model, bool) {
	for _, provider := range defaultProviderPreference() {
		if !providerUsableForDefaults(cfg, provider) {
			continue
		}
		if model, ok := bestModelForProvider(provider); ok {
			return model, true
		}
	}
	return models.Model{}, false
}

// defaultProviderPreference is the order in which a provider is considered when
// no model has been selected yet.
func defaultProviderPreference() []models.ModelProvider {
	return []models.ModelProvider{
		models.ProviderCopilot,
		models.ProviderAnthropic,
		models.ProviderOpenAI,
		models.ProviderGemini,
		models.ProviderGROQ,
		models.ProviderOpenRouter,
		models.ProviderXAI,
		models.ProviderBedrock,
		models.ProviderAzure,
		models.ProviderVertexAI,
		models.ProviderOllama,
		models.ProviderLlamaCpp,
	}
}

// providerUsableForDefaults reports whether a provider can serve a default model:
// it must not be disabled and must have credentials (config, environment or a
// stored OAuth session), or need none at all.
func providerUsableForDefaults(cfg *Config, provider models.ModelProvider) bool {
	if cfg == nil {
		return false
	}
	providerCfg, configured := cfg.Providers[provider]
	if configured && providerCfg.Disabled {
		return false
	}
	switch provider {
	case models.ProviderCopilot:
		return hasCopilotCredentials()
	case models.ProviderAnthropic:
		return strings.TrimSpace(providerCfg.APIKey) != "" ||
			strings.TrimSpace(getProviderAPIKey(provider)) != ""
	case models.ProviderBedrock:
		return hasAWSCredentials()
	case models.ProviderVertexAI:
		return hasVertexAICredentials()
	case models.ProviderOllama, models.ProviderLlamaCpp, models.ProviderLocal:
		// Local runtimes need no key, but they must be configured explicitly:
		// otherwise every fresh install would default to a server that is not there.
		return configured
	}
	if !configured && strings.TrimSpace(getProviderAPIKey(provider)) == "" {
		return false
	}
	return strings.TrimSpace(providerCfg.APIKey) != "" || strings.TrimSpace(getProviderAPIKey(provider)) != ""
}

// nonChatModelMarkers are substrings of model IDs that never belong to a coding
// agent (embeddings, audio, image and ranking endpoints some providers list
// alongside their chat models).
var nonChatModelMarkers = []string{
	"embed", "embedding", "rerank", "moderation", "whisper", "tts-", "-tts",
	"dall-e", "image-", "-image", "transcribe", "speech", "guard",
}

// smallModelMarkers mark the cheap/fast variants of a family. They are valid
// models, only not the best pick for the coder agent when a flagship exists.
var smallModelMarkers = []string{"mini", "nano", "small", "lite", "flash", "haiku", "instant", "tiny"}

// bestModelForProvider returns the model of a provider best suited to be the
// default coder model: a real chat model, preferring flagship variants, then the
// largest context window, then the more capable (more expensive) one. Ordering
// is fully deterministic so the same catalog always yields the same default.
func bestModelForProvider(provider models.ModelProvider) (models.Model, bool) {
	candidates := make([]models.Model, 0, 16)
	for _, model := range models.SupportedModels() {
		if model.Provider != provider {
			continue
		}
		if isNonChatModel(model) {
			continue
		}
		candidates = append(candidates, model)
	}
	if len(candidates) == 0 {
		return models.Model{}, false
	}

	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if aSmall, bSmall := isSmallModel(a), isSmallModel(b); aSmall != bSmall {
			return !aSmall
		}
		if a.ContextWindow != b.ContextWindow {
			return a.ContextWindow > b.ContextWindow
		}
		if a.CostPer1MOut != b.CostPer1MOut {
			return a.CostPer1MOut > b.CostPer1MOut
		}
		return a.ID < b.ID
	})
	return candidates[0], true
}

func isNonChatModel(model models.Model) bool {
	id := strings.ToLower(string(model.ID) + " " + model.APIModel + " " + model.Name)
	for _, marker := range nonChatModelMarkers {
		if strings.Contains(id, marker) {
			return true
		}
	}
	return false
}

func isSmallModel(model models.Model) bool {
	// Match whole name tokens so "gemini" is not mistaken for a "mini" model.
	tokens := strings.FieldsFunc(strings.ToLower(string(model.ID)+" "+model.APIModel), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	})
	for _, tok := range tokens {
		for _, marker := range smallModelMarkers {
			if tok == marker {
				return true
			}
		}
	}
	return false
}

// configFileFormat returns "toml" if the config file has a .toml extension,
// otherwise defaults to "json".
func configFileFormat(path string) string {
	if strings.HasSuffix(path, ".toml") {
		return "toml"
	}
	return "json"
}

func ParseCronExpression(s string) error {
	schedule := strings.TrimSpace(s)
	if schedule == "" {
		return fmt.Errorf("cron schedule is required")
	}
	_, err := cron.ParseStandard(schedule)
	if err != nil {
		return fmt.Errorf("invalid cron schedule %q: %w", schedule, err)
	}
	return nil
}

func validateCronJobs(cronJobs CronJobsConfig) error {
	seen := make(map[string]struct{}, len(cronJobs.Jobs))
	for i, job := range cronJobs.Jobs {
		name := strings.TrimSpace(job.Name)
		if name == "" {
			return fmt.Errorf("cronjobs.jobs[%d].name is required", i)
		}
		if _, exists := seen[name]; exists {
			return fmt.Errorf("duplicate cronjob name %q", name)
		}
		seen[name] = struct{}{}
		if err := ParseCronExpression(job.Schedule); err != nil {
			return fmt.Errorf("cronjob %q: %w", name, err)
		}
		if strings.TrimSpace(job.Prompt) == "" {
			return fmt.Errorf("cronjob %q: prompt is required", name)
		}
	}
	return nil
}

func ValidateCronJobsConfig(cronJobs CronJobsConfig) error {
	return validateCronJobs(cronJobs)
}

// updateCfgFile mutates and persists the active config file: a project-local
// one when it exists for the current working directory, the global one
// otherwise. See ResolveConfigFilePath.
func updateCfgFile(cfg *Config, updateCfg func(config *Config)) error {
	return updateConfigFileAt(cfg, func() (string, error) { return resolveConfigFilePath(cfg) }, updateCfg)
}

// updateGlobalCfgFile mutates and persists the GLOBAL config file only,
// ignoring any project-local override for the current working directory.
// Telemetry is the setting that must always be global: opening an untrusted
// project must never be able to enable remote logging or change the debug id
// by dropping a [Telemetry] section into a local .pando.toml. Everything
// else — format detection, lock checks, sensitive-field encryption — is
// identical to updateCfgFile.
func updateGlobalCfgFile(updateCfg func(config *Config)) error {
	cfg := Get()
	return updateConfigFileAt(cfg, resolveGlobalConfigFilePath, updateCfg)
}

// updateConfigFileAt is the shared read/mutate/encrypt/write path behind
// updateCfgFile and updateGlobalCfgFile; resolvePath is the only thing that
// differs between the two.
//
// updateCfg runs twice, on the file's configuration and on a copy of the
// loaded one (see omitUnsetDefaults), so it must only assign to its argument.
func updateConfigFileAt(cfg *Config, resolvePath func() (string, error), updateCfg func(config *Config)) error {
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	configFile, err := resolvePath()
	if err != nil {
		return err
	}

	var configData []byte
	if configFile == "" {
		homeDir, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("failed to get home directory: %w", err)
		}
		configFile = filepath.Join(homeDir, fmt.Sprintf(".%s.json", appName()))
	}

	data, err := os.ReadFile(configFile)
	switch {
	case err == nil:
		configData = data
	case os.IsNotExist(err):
		logging.Info("config file not found, creating new one", "path", configFile)
		configData = []byte(`{}`)
	default:
		return fmt.Errorf("failed to read config file: %w", err)
	}

	format := configFileFormat(configFile)

	// Parse the config file based on its format
	var userCfg *Config
	switch format {
	case "toml":
		if err := toml.Unmarshal(configData, &userCfg); err != nil {
			return fmt.Errorf("failed to parse TOML config file: %w", err)
		}
	default:
		if err := json.Unmarshal(configData, &userCfg); err != nil {
			return fmt.Errorf("failed to parse JSON config file: %w", err)
		}
	}

	// An empty or comment-only file (or a JSON "null") decodes to no value
	// at all; start from an empty configuration rather than a nil pointer.
	if userCfg == nil {
		userCfg = &Config{}
	}

	// Ensure providerAccounts is populated from the legacy providers map so
	// callbacks that reference providerAccounts can find entries that are still
	// stored in the old providers format in the file. After migration, clear the
	// legacy map to avoid duplicate entries in the written file.
	migrateProvidersToAccounts(userCfg)
	if len(userCfg.ProviderAccounts) > 0 {
		userCfg.Providers = nil
	}

	// Snapshot the file configuration before the mutation so the write path can
	// tell exactly which paths this write changes, and refuse it when one of
	// them is locked by a configuration overlay.
	var beforeTree map[string]any
	enforceLocks := len(lockedKeysFor(cfg)) > 0
	if enforceLocks {
		beforeTree, err = configTree(userCfg)
		if err != nil {
			return fmt.Errorf("failed to inspect configuration before write: %w", err)
		}
	}

	updateCfg(userCfg)

	if enforceLocks {
		if err := ensureNoLockedChange(cfg, beforeTree, userCfg); err != nil {
			return err
		}
	}

	persistedCfg, err := encryptSensitiveConfigFields(cfg, userCfg)
	if err != nil {
		return fmt.Errorf("failed to encrypt sensitive config fields: %w", err)
	}

	// Telemetry is a GLOBAL-only setting (see updateGlobalCfgFile's doc): a
	// project-local config file must never carry a [Telemetry]/"telemetry"
	// section at all, even an empty/default-valued one. Zeroing
	// persistedCfg.Telemetry alone is not enough to make the key disappear
	// from the output: `json:"telemetry,omitempty"` is a no-op on a
	// non-pointer struct field (encoding/json's omitempty never treats a
	// struct value as "empty"), and go-toml/v2 always emits a table header
	// for a struct field regardless of its values — confirmed empirically,
	// an embedded-struct-plus-shadowing-field trick (the usual
	// encoding/json idiom for this) does not omit the key with go-toml/v2
	// either. So the key is stripped from the already-marshaled bytes
	// below, by round-tripping through a generic map — the one
	// representation both libraries reliably omit an absent key from on
	// re-marshal — whenever the file being written is not the global one.
	isGlobal := isGlobalConfigFilePath(configFile)
	if !isGlobal {
		persistedCfg.Telemetry = TelemetryConfig{} // defense in depth: never the real state
	}

	// Write the updated config back to file in the same format
	var updatedData []byte
	switch format {
	case "toml":
		updatedData, err = toml.Marshal(persistedCfg)
		if err != nil {
			return fmt.Errorf("failed to marshal TOML config: %w", err)
		}
	default:
		updatedData, err = json.MarshalIndent(persistedCfg, "", "  ")
		if err != nil {
			return fmt.Errorf("failed to marshal JSON config: %w", err)
		}
	}

	if trimmed, err := omitUnsetDefaults(cfg, updatedData, configData, updateCfg, format); err != nil {
		logging.Warn("Saved the config file without leaving out empty values", "error", err)
	} else {
		updatedData = trimmed
	}

	if !isGlobal {
		if updatedData, err = stripTelemetryKey(updatedData, format); err != nil {
			return fmt.Errorf("failed to strip telemetry section from config: %w", err)
		}
	}

	if err := keepProjectTrust(cfg, configFile, func() error { return os.WriteFile(configFile, updatedData, 0o644) }); err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}

	return nil
}

// resolveConfigFilePath finds the active config file path.
// A local config file takes priority over the global one because
// mergeLocalConfig applies it after ReadInConfig, overriding any overlapping
// keys. Writes must go to the highest-priority file so that changes are not
// silently reverted on the next reload. The local file is the same one
// mergeLocalConfig picked: the working directory first, then its parents up to
// the filesystem root, and only files the user can read *and* write.
func resolveConfigFilePath(cfg *Config) (string, error) {
	// Prefer local config if it exists: it has higher merge priority.
	if cfg != nil {
		if localConfig := FindLocalConfigFile(cfg.WorkingDir); localConfig != "" {
			return localConfig, nil
		}
	}

	return resolveGlobalConfigFilePath()
}

// ResolveConfigFilePath is resolveConfigFilePath for the configuration in effect.
func ResolveConfigFilePath() (string, error) {
	return resolveConfigFilePath(Get())
}

// resolveGlobalConfigFilePath finds the active GLOBAL config file, ignoring
// any project-local override. It is the second half of
// ResolveConfigFilePath's search order: viper.ConfigFileUsed() after Load
// always names the global file, never a project-local one, because
// mergeLocalConfig merges the local file's keys into this same viper
// instance through a throwaway viper.New() that is never registered as
// viper.ConfigFileUsed(). Falls back to $HOME/.pando.toml or .json, then the
// legacy $XDG_CONFIG_HOME|~/.config/pando/config.* location. Returns "" (not
// an error) when nothing exists yet, matching ResolveConfigFilePath's own
// contract of leaving the caller to default to a fresh $HOME/.pando.json.
func resolveGlobalConfigFilePath() (string, error) {
	if file := globalConfigFile.Load(); file != nil && *file != "" {
		return *file, nil
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get home directory: %w", err)
	}

	for _, extension := range []string{"toml", "json"} {
		defaultConfig := filepath.Join(homeDir, fmt.Sprintf(".%s.%s", appName(), extension))
		if _, err := os.Stat(defaultConfig); err == nil {
			return defaultConfig, nil
		} else if err != nil && !os.IsNotExist(err) {
			return "", fmt.Errorf("failed to stat config file: %w", err)
		}
	}

	legacyConfig, err := resolveLegacyGlobalConfigPath()
	if err != nil {
		return "", err
	}
	if legacyConfig != "" {
		return legacyConfig, nil
	}

	return "", nil
}

// stripTelemetryKey removes the top-level "telemetry" (JSON) / "Telemetry"
// (TOML) key from already-marshaled config bytes, by decoding into a
// generic map, deleting the key, and re-marshaling — the one representation
// both encoding/json and go-toml/v2 reliably omit an absent key from,
// unlike a zero-valued (but still present) struct field. Used by
// updateConfigFileAt whenever the file being written is not the GLOBAL
// config file (see its telemetry-stripping guard for why: telemetry must
// never be persisted to a project-local file). Re-marshaling from a map
// means the rest of the file's keys come out in the map's (alphabetically
// sorted, for both libraries) order rather than Config's declared field
// order — an accepted cosmetic trade-off, since this write path already
// fully rewrites the file from the in-memory struct on every call and
// never preserves the original file's formatting/comments either way.
func stripTelemetryKey(data []byte, format string) ([]byte, error) {
	var m map[string]any
	switch format {
	case "toml":
		if err := toml.Unmarshal(data, &m); err != nil {
			return nil, fmt.Errorf("failed to re-parse TOML: %w", err)
		}
		delete(m, "Telemetry")
		return toml.Marshal(m)
	default:
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, fmt.Errorf("failed to re-parse JSON: %w", err)
		}
		delete(m, "telemetry")
		return json.MarshalIndent(m, "", "  ")
	}
}

// isGlobalConfigFilePath reports whether path is (or, resolved the same way
// updateConfigFileAt itself falls back, would resolve to) the GLOBAL config
// file — the only file allowed to carry a persisted [Telemetry] section (see
// the write-time guard in updateConfigFileAt). Mirrors
// updateConfigFileAt's own "resolver returned empty -> default to
// $HOME/.<name>.json" fallback, so the comparison is correct even on a
// fresh machine with no config file anywhere yet. Errors resolving the
// global path are treated conservatively as "not global", so telemetry is
// stripped rather than risk writing it to the wrong file.
func isGlobalConfigFilePath(path string) bool {
	global, err := resolveGlobalConfigFilePath()
	if err != nil {
		return false
	}
	if global == "" {
		homeDir, herr := os.UserHomeDir()
		if herr != nil {
			return false
		}
		global = filepath.Join(homeDir, fmt.Sprintf(".%s.json", appName()))
	}
	return path != "" && path == global
}

// Reload re-reads the config file and updates the global config. It resets the
// global state so Load runs fresh, which also means every registered
// configuration overlay is asked again and reapplied.
//
// The new configuration replaces the previous one at once, when it is complete:
// Get returns the whole previous one until then. A *Config is therefore a
// snapshot. Long-lived code must call Get each time it reads, and code that
// copied a value needs its own refresh, which is what the event bus is for.
//
// Runtime overrides recorded with SetRuntimeOverride (the --model and
// --log-file flags, among others) are reapplied, so a reload does not revert
// the run to the saved values. A failed reload leaves the previous
// configuration and its locks in effect.
func Reload() error {
	var before map[string]any
	if _, err := loadAndPublish(func() (*Config, string, bool) {
		viper.Reset()
		previous := current.Load()
		if previous == nil {
			return nil, "", false
		}
		before, _ = configTree(previous)
		return nil, previous.WorkingDir, previous.Debug
	}); err != nil {
		return err
	}
	publishConfigReloaded(before)
	return nil
}

// publishConfigReloaded announces a successful reload, naming the paths whose
// value actually moved so a subscriber can refresh only what changed. It runs
// after the new values are in effect, so a subscriber that reads the
// configuration when the event arrives sees them.
func publishConfigReloaded(before map[string]any) {
	after, err := configTree(Get())
	if err != nil {
		after = nil
	}
	changed := normalizePaths(changedPaths(before, after, nil))
	Bus.Publish(ConfigChangeEvent{
		Section:     "",
		Event:       EventConfigReloaded,
		ChangedKeys: changed,
		Source:      ReloadSource,
		Timestamp:   time.Now(),
	})
}

// ConfigFileFormat returns the format ("json" or "toml") of the active config file.
func ConfigFileFormat() string {
	path, err := ResolveConfigFilePath()
	if err != nil || path == "" {
		return "json"
	}
	return configFileFormat(path)
}

// Get returns the current configuration.
// It's safe to call this function multiple times.
func Get() *Config {
	return current.Load()
}

// SetForTests replaces the global configuration for package-external tests.
func SetForTests(c *Config) {
	current.Store(c)
	loadedConfig.Store(nil)
}

// ResetForTests clears every piece of process-wide configuration state: the
// loaded configuration, viper's accumulated settings and any registered
// overlay provider. Configuration is a singleton, so a test in another package
// that calls Load has to start from a known state or it inherits whatever the
// previous test left behind.
func ResetForTests() {
	loadedConfig.Store(nil)
	current.Store(nil)
	globalConfigFile.Store(nil)
	viper.Reset()
	ClearOverlayProviders()
	ClearRuntimeOverrides()
	resetRestartStateForTests()
}

// WorkingDirectory returns the current working directory from the configuration.
func WorkingDirectory() string {
	cfg := Get()
	if cfg == nil {
		panic("config not loaded")
	}
	return cfg.WorkingDir
}

// IsHomeDirectory returns true if the given path is the user's home directory.
// It normalises both paths to absolute form before comparing, and works
// correctly on Windows, Linux, and macOS.
func IsHomeDirectory(path string) bool {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	return filepath.Clean(abs) == filepath.Clean(home)
}

func UpdateAgentModel(agentName AgentName, modelID models.ModelID) error {
	return setAgentModel(agentName, models.NormalizeModelID(string(modelID)), true)
}

// ValidateAgentModel runs the pre-write checks UpdateAgentModel enforces (lock
// and registered model) without changing anything, so a caller updating
// several agents can reject the whole batch before writing the first one.
func ValidateAgentModel(agentName AgentName, modelID models.ModelID) error {
	modelID = models.NormalizeModelID(string(modelID))
	if err := ErrIfLocked("agents." + string(agentName) + ".model"); err != nil {
		return err
	}
	if _, ok := models.SupportedModels()[modelID]; !ok {
		return fmt.Errorf("model %s not supported", modelID)
	}
	return nil
}

// OverrideAgentModel updates the selected agent model only for the current
// process. The change is kept in memory and is not persisted to the config file.
func OverrideAgentModel(agentName AgentName, modelID models.ModelID) error {
	cfg := Get()
	modelID = models.NormalizeModelID(string(modelID))
	if cfg == nil {
		panic("config not loaded")
	}

	// Checked before the provider validation below, so a locked key reports as
	// locked rather than as whatever else happens to be wrong with the model
	// the caller named. This form never reaches updateCfgFile, so without this
	// the lock would say nothing about --model.
	if err := ErrIfLocked("agents." + string(agentName) + ".model"); err != nil {
		return err
	}

	model, ok := models.SupportedModels()[modelID]
	if !ok {
		return fmt.Errorf("model %s not supported", modelID)
	}

	providerCfg, providerConfigured := cfg.Providers[model.Provider]
	switch model.Provider {
	case models.ProviderCopilot:
		if providerConfigured && providerCfg.Disabled {
			return fmt.Errorf("provider %s is disabled", model.Provider)
		}
		if !providerConfigured && !hasCopilotCredentials() {
			return fmt.Errorf("provider %s is not configured", model.Provider)
		}
		if providerConfigured && !hasCopilotCredentials() && !providerCfg.Disabled {
			return fmt.Errorf("provider %s has no credentials configured", model.Provider)
		}
	case models.ProviderAnthropic:
		if providerConfigured && providerCfg.Disabled {
			return fmt.Errorf("provider %s is disabled", model.Provider)
		}
		if !providerConfigured {
			return fmt.Errorf("provider %s is not configured", model.Provider)
		}
		if providerConfigured && providerCfg.APIKey == "" && !providerCfg.Disabled {
			return fmt.Errorf("provider %s has no credentials configured", model.Provider)
		}
	case models.ProviderOllama:
		if !providerConfigured {
			return fmt.Errorf("provider %s is not configured", model.Provider)
		}
		if providerCfg.Disabled {
			return fmt.Errorf("provider %s is disabled", model.Provider)
		}
	case models.ProviderLlamaCpp:
		if !providerConfigured {
			return fmt.Errorf("provider %s is not configured", model.Provider)
		}
		if providerCfg.Disabled {
			return fmt.Errorf("provider %s is disabled", model.Provider)
		}
	default:
		if !providerConfigured {
			return fmt.Errorf("provider %s is not configured", model.Provider)
		}
		if providerCfg.Disabled {
			return fmt.Errorf("provider %s is disabled", model.Provider)
		}
		if strings.TrimSpace(providerCfg.APIKey) == "" && strings.TrimSpace(getProviderAPIKey(model.Provider)) == "" {
			return fmt.Errorf("provider %s has no credentials configured", model.Provider)
		}
	}

	return setAgentModel(agentName, modelID, false)
}

func setAgentModel(agentName AgentName, modelID models.ModelID, persist bool) error {
	cfg := Get()
	if cfg == nil {
		panic("config not loaded")
	}

	// Checked before anything is touched, not left to updateCfgFile. This
	// mutator changes the in-memory configuration first and only then writes
	// the file, so a refusal discovered at write time would leave the process
	// running a model the lock forbids. The non-persisting form never reaches
	// the file funnel at all, and would otherwise escape the lock entirely.
	if err := ErrIfLocked("agents." + string(agentName) + ".model"); err != nil {
		return err
	}

	if cfg.Agents == nil {
		cfg.Agents = make(map[AgentName]Agent)
	}

	existingAgentCfg, hadExistingAgent := cfg.Agents[agentName]

	if _, ok := models.SupportedModels()[modelID]; !ok {
		return fmt.Errorf("model %s not supported", modelID)
	}

	// Preserve existing MaxTokens; 0 means Auto (resolved at runtime by ResolveAgentMaxTokens).
	// Every other knob (AutoCompact, threshold, thinking mode, context window
	// override) is kept; validateAgent re-validates the model-dependent ones.
	newAgentCfg := existingAgentCfg
	newAgentCfg.Model = modelID
	cfg.Agents[agentName] = newAgentCfg

	if err := validateAgent(cfg, agentName, newAgentCfg); err != nil {
		// revert config update on failure
		if hadExistingAgent {
			cfg.Agents[agentName] = existingAgentCfg
		} else {
			delete(cfg.Agents, agentName)
		}
		return fmt.Errorf("failed to update agent model: %w", err)
	}

	if !persist {
		// The selection lives only in memory, so record it as a runtime
		// override: without that, the next reload (a config file write, an
		// extension asking for one) would silently put the saved model back
		// halfway through a run started with --model.
		SetRuntimeOverride("agents."+string(agentName)+".model", string(modelID))
		if agentName == AgentCoder {
			propagateCoderModel(modelID, false)
		}
		return nil
	}

	err := updateCfgFile(cfg, func(config *Config) {
		if config.Agents == nil {
			config.Agents = make(map[AgentName]Agent)
		}
		config.Agents[agentName] = newAgentCfg
	})
	if err != nil {
		return err
	}
	// The saved value is authoritative again, so an earlier runtime override
	// for this agent must stop shadowing it on the next load.
	ClearRuntimeOverride("agents." + string(agentName) + ".model")

	if agentName == AgentCoder {
		propagateCoderModel(modelID, true)
		ensureEvaluatorDefaultModel(cfg, true)
	}

	return nil
}

// propagateCoderModel fills every agent that still has no model of its own, plus
// the evaluator (self-improvement) model, with the model just selected for the
// coder agent.
//
// Agents are left empty on a fresh install instead of being pinned to a
// hardcoded per-provider ID, so this is what actually gives the summarizer,
// title, task, cli-assist, persona-selector and context-enricher agents a
// working model. An agent the user has already configured is never touched: the
// explicit selection always wins.
//
// A config change event is published so the TUI settings page and the Web UI
// (over /api/v1/config/events) refresh without a restart.
func propagateCoderModel(modelID models.ModelID, persist bool) {
	cfg := Get()
	if cfg == nil || strings.TrimSpace(string(modelID)) == "" {
		return
	}
	if _, ok := models.SupportedModels()[modelID]; !ok {
		return
	}
	if cfg.Agents == nil {
		cfg.Agents = make(map[AgentName]Agent)
	}

	updated := make(map[AgentName]Agent)
	for _, name := range KnownAgentNames {
		// The fetch agent is not pinned to the coder model: while it has no
		// model of its own it follows the summarizer (FetchPromptAgent).
		if name == AgentCoder || name == AgentFetch {
			continue
		}
		current := cfg.Agents[name]
		if strings.TrimSpace(string(current.Model)) != "" {
			continue
		}
		next := agentInheritingModel(current, modelID)
		cfg.Agents[name] = next
		if err := validateAgent(cfg, name, next); err != nil {
			delete(cfg.Agents, name)
			logging.Warn("failed to propagate coder model to agent", "agent", name, "error", err)
			continue
		}
		updated[name] = cfg.Agents[name]
		if !persist {
			// Same reason as in setAgentModel: an inherited model that exists
			// only in memory has to survive a reload.
			SetRuntimeOverride("agents."+string(name)+".model", string(modelID))
		}
	}

	if len(updated) == 0 {
		return
	}

	logging.Info("propagated coder model to agents without a model",
		"model", modelID, "agents", len(updated))

	if persist {
		if err := updateCfgFile(cfg, func(config *Config) {
			if config.Agents == nil {
				config.Agents = make(map[AgentName]Agent)
			}
			for name, agent := range updated {
				config.Agents[name] = agent
			}
		}); err != nil {
			logging.Warn("failed to persist propagated agent models", "error", err)
		}
	}

	Bus.Publish(ConfigChangeEvent{
		Section:   "agents",
		Timestamp: time.Now(),
		Source:    "config",
	})
}

// UpdateTheme updates the theme in the configuration and writes it to the config file.
func UpdateTheme(themeName string) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	// Update the in-memory config
	cfg.TUI.Theme = themeName

	// Update the file config
	return updateCfgFile(cfg, func(config *Config) {
		config.TUI.Theme = themeName
	})
}

// UpdateShowHiddenFiles updates the file tree hidden-files visibility flag and
// persists it to the config file.
func UpdateShowHiddenFiles(enabled bool) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	oldValue := cfg.TUI.ShowHiddenFiles
	cfg.TUI.ShowHiddenFiles = enabled

	if err := updateCfgFile(cfg, func(config *Config) {
		config.TUI.ShowHiddenFiles = enabled
	}); err != nil {
		cfg.TUI.ShowHiddenFiles = oldValue
		return err
	}

	return nil
}

// UpdateDesktopTrayOnMinimizeClose updates whether the desktop window goes to
// the tray on minimise/close and persists it to the GLOBAL config file: it is
// a preference of the desktop app, not of any project.
func UpdateDesktopTrayOnMinimizeClose(enabled bool) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	oldValue := cfg.Desktop.TrayOnMinimizeClose
	cfg.Desktop.TrayOnMinimizeClose = enabled

	if err := updateGlobalCfgFile(func(config *Config) {
		config.Desktop.TrayOnMinimizeClose = enabled
	}); err != nil {
		cfg.Desktop.TrayOnMinimizeClose = oldValue
		return err
	}

	return nil
}

// UpdateNerdFonts updates the TUI Nerd Font icon preference and persists it to
// the config file. Mirrors the pattern used by UpdateShowHiddenFiles.
func UpdateNerdFonts(enabled bool) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	oldValue := cfg.TUI.NerdFonts
	cfg.TUI.NerdFonts = &enabled

	if err := updateCfgFile(cfg, func(config *Config) {
		config.TUI.NerdFonts = &enabled
	}); err != nil {
		cfg.TUI.NerdFonts = oldValue
		return err
	}

	return nil
}

// defaultChatSidebarMinWidth is the fallback column threshold used by
// ChatSidebarMinWidth when the config value is unset (0).
const defaultChatSidebarMinWidth = 120

// ChatSidebarEnabled reports whether the info sidebar should be shown at all.
// It returns false only when the TUI.ChatSidebar config value is exactly "off"
// (case-insensitive). An empty string, "auto", or any unknown value is treated
// as enabled (the sidebar is governed by width alone).
func ChatSidebarEnabled() bool {
	if cfg := Get(); cfg != nil {
		return !strings.EqualFold(cfg.TUI.ChatSidebar, "off")
	}
	return true
}

// ChatSidebarMinWidth returns the minimum terminal column count at which the
// info sidebar becomes visible. Falls back to defaultChatSidebarMinWidth (120)
// when the config value is 0 or the config has not been loaded.
func ChatSidebarMinWidth() int {
	if cfg := Get(); cfg != nil && cfg.TUI.ChatSidebarMinWidth > 0 {
		return cfg.TUI.ChatSidebarMinWidth
	}
	return defaultChatSidebarMinWidth
}

// UpdateChatSidebar updates the chat sidebar mode and persists it to the
// config file. The input is normalised: "off" disables the sidebar; anything
// else (including "auto" and empty string) is stored as "auto". Mirrors the
// pattern used by UpdateShowHiddenFiles.
func UpdateChatSidebar(mode string) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	normalized := "auto"
	if strings.EqualFold(mode, "off") {
		normalized = "off"
	}

	oldValue := cfg.TUI.ChatSidebar
	cfg.TUI.ChatSidebar = normalized

	if err := updateCfgFile(cfg, func(config *Config) {
		config.TUI.ChatSidebar = normalized
	}); err != nil {
		cfg.TUI.ChatSidebar = oldValue
		return err
	}

	return nil
}

// UpdateChatSidebarMinWidth updates the minimum terminal width threshold for
// the chat info sidebar and persists it to the config file. A width <= 0 is
// rejected. Mirrors the pattern used by UpdateShowHiddenFiles.
func UpdateChatSidebarMinWidth(width int) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	if width <= 0 {
		return fmt.Errorf("chatSidebarMinWidth must be > 0, got %d", width)
	}

	oldValue := cfg.TUI.ChatSidebarMinWidth
	cfg.TUI.ChatSidebarMinWidth = width

	if err := updateCfgFile(cfg, func(config *Config) {
		config.TUI.ChatSidebarMinWidth = width
	}); err != nil {
		cfg.TUI.ChatSidebarMinWidth = oldValue
		return err
	}

	return nil
}

func UpdateShell(path string, args []string) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	oldShell := cfg.Shell
	newShell := ShellConfig{
		Path: path,
		Args: append([]string(nil), args...),
	}
	cfg.Shell = newShell

	if err := updateCfgFile(cfg, func(config *Config) {
		config.Shell.Path = path
		config.Shell.Args = append([]string(nil), args...)
	}); err != nil {
		cfg.Shell = oldShell
		return err
	}

	return nil
}

func UpdateAutoCompact(enabled bool) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	oldValue := cfg.AutoCompact
	cfg.AutoCompact = enabled

	if err := updateCfgFile(cfg, func(config *Config) {
		config.AutoCompact = enabled
	}); err != nil {
		cfg.AutoCompact = oldValue
		return err
	}

	return nil
}

// UpdateContextStrategy updates the global context strategy ("compact",
// "recall" or "hybrid"; empty resets to the default) and persists it. Per-agent
// overrides (agents.<name>.contextStrategy) still win.
func UpdateContextStrategy(strategy string) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	v := strings.ToLower(strings.TrimSpace(strategy))
	switch v {
	case "":
		v = ""
	case ContextStrategyCompact, ContextStrategyRecall, ContextStrategyHybrid:
	default:
		return fmt.Errorf("invalid context strategy %q: must be one of compact, recall, hybrid", strategy)
	}
	old := cfg.ContextStrategy
	cfg.ContextStrategy = v
	if err := updateCfgFile(cfg, func(config *Config) {
		config.ContextStrategy = v
	}); err != nil {
		cfg.ContextStrategy = old
		return err
	}
	return nil
}

// UpdateContextBudgetTokens sets the global working-context cap in tokens
// (0 disables the cap) and persists it. Per-agent overrides
// (agents.<name>.contextBudgetTokens) still win.
func UpdateContextBudgetTokens(tokens int64) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	if tokens < 0 {
		return fmt.Errorf("invalid context budget %d: must be 0 (no cap) or a positive token count", tokens)
	}
	v := tokens
	old := cfg.ContextBudgetTokens
	cfg.ContextBudgetTokens = &v
	if err := updateCfgFile(cfg, func(config *Config) {
		config.ContextBudgetTokens = &v
	}); err != nil {
		cfg.ContextBudgetTokens = old
		return err
	}
	return nil
}

// UpdateToolResultClearing sets the global client-side tool-result clearing
// switch and persists it. Per-agent overrides still win.
func UpdateToolResultClearing(enabled bool) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	v := enabled
	old := cfg.ToolResultClearing
	cfg.ToolResultClearing = &v
	if err := updateCfgFile(cfg, func(config *Config) {
		config.ToolResultClearing = &v
	}); err != nil {
		cfg.ToolResultClearing = old
		return err
	}
	return nil
}

// UpdateLLMCache updates the LLM cache enabled flag and persists it to the config file.
func UpdateLLMCache(enabled bool) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	// Refuse up front: the write path's diff treats an explicit false as "no
	// change" against a file that never set the key, which would let a locked
	// switch be turned off for the rest of the run.
	if err := ErrIfLocked("LLMCache"); err != nil {
		return err
	}

	oldValue := cfg.LLMCache.Enabled
	cfg.LLMCache.Enabled = enabled

	if err := updateCfgFile(cfg, func(config *Config) {
		config.LLMCache.Enabled = enabled
	}); err != nil {
		cfg.LLMCache.Enabled = oldValue
		return err
	}

	return nil
}

// UpdateModelsDev toggles the models.dev metadata catalog and applies it to the
// running process. Turning it back on only affects models registered after the
// change, since the catalog is loaded once per instance.
func UpdateModelsDev(enabled bool) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	// Same reason as UpdateLLMCache: a locked switch is refused before the
	// in-memory value moves.
	if err := ErrIfLocked("ModelsDev"); err != nil {
		return err
	}

	oldValue := cfg.ModelsDev.Enabled
	cfg.ModelsDev.Enabled = enabled

	if err := updateCfgFile(cfg, func(config *Config) {
		config.ModelsDev.Enabled = enabled
	}); err != nil {
		cfg.ModelsDev.Enabled = oldValue
		return err
	}

	modelsdev.SetDisabled(!enabled)
	return nil
}

// UpdateImageAutoResize toggles the image resize/recompress pipeline.
func UpdateImageAutoResize(enabled bool) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	oldValue := cfg.Image.AutoResize
	cfg.Image.AutoResize = enabled
	if err := updateCfgFile(cfg, func(config *Config) {
		config.Image.AutoResize = enabled
	}); err != nil {
		cfg.Image.AutoResize = oldValue
		return err
	}
	return nil
}

// UpdateImageUseFilesAPI toggles the opt-in Anthropic beta Messages API + Files
// API path (uploads images once, references them by file_id across turns).
func UpdateImageUseFilesAPI(enabled bool) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	oldValue := cfg.Image.UseFilesAPI
	cfg.Image.UseFilesAPI = enabled
	if err := updateCfgFile(cfg, func(config *Config) {
		config.Image.UseFilesAPI = enabled
	}); err != nil {
		cfg.Image.UseFilesAPI = oldValue
		return err
	}
	return nil
}

func UpdatePermissions(perms PermissionsConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	oldPerms := cfg.Permissions
	cfg.Permissions = perms

	if err := updateCfgFile(cfg, func(config *Config) {
		config.Permissions = perms
	}); err != nil {
		cfg.Permissions = oldPerms
		return err
	}

	return nil
}

// UpdateToolDiscovery updates the tool discovery configuration and persists it.
func UpdateToolDiscovery(td ToolDiscoveryConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	oldValue := cfg.ToolDiscovery
	cfg.ToolDiscovery = td

	if err := updateCfgFile(cfg, func(config *Config) {
		config.ToolDiscovery = td
	}); err != nil {
		cfg.ToolDiscovery = oldValue
		return err
	}

	return nil
}

// UpdateProjects updates the projects configuration and persists it.
func UpdateProjects(projects ProjectsConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	oldValue := cfg.Projects
	cfg.Projects = projects

	if err := updateCfgFile(cfg, func(config *Config) {
		config.Projects = projects
	}); err != nil {
		cfg.Projects = oldValue
		return err
	}

	return nil
}

func UpdateDebug(enabled bool) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	oldValue := cfg.Debug
	cfg.Debug = enabled

	if err := updateCfgFile(cfg, func(config *Config) {
		config.Debug = enabled
	}); err != nil {
		cfg.Debug = oldValue
		return err
	}

	// Apply the new level to the already-running slog handler immediately:
	// slogLevel is shared by pointer with whichever handler Load installed,
	// so this takes effect without a restart or a fresh slog.SetDefault.
	if enabled {
		slogLevel.Set(slog.LevelDebug)
	} else {
		slogLevel.Set(slog.LevelInfo)
	}

	return nil
}

func UpdateSkillsEnabled(enabled bool) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	oldValue := cfg.Skills.Enabled
	cfg.Skills.Enabled = enabled

	if err := updateCfgFile(cfg, func(config *Config) {
		config.Skills.Enabled = enabled
	}); err != nil {
		cfg.Skills.Enabled = oldValue
		return err
	}

	return nil
}

func UpdateSkills(skills SkillsConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	// A locked path may not change; a write that merely echoes the current
	// value back is accepted, because the settings page saves the whole block.
	if !reflect.DeepEqual(skills, cfg.Skills) {
		if err := ErrIfLocked("Skills"); err != nil {
			return err
		}
	}

	old := cfg.Skills
	cfg.Skills = skills

	if err := updateCfgFile(cfg, func(config *Config) {
		config.Skills = skills
	}); err != nil {
		cfg.Skills = old
		return err
	}

	return nil
}

func UpdateMesnada(mesnadaCfg MesnadaConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	mesnadaCfg.Orchestrator.DisabledEngines = NormalizeMesnadaDisabledEngines(mesnadaCfg.Orchestrator.DisabledEngines)
	oldMesnada := cfg.Mesnada
	cfg.Mesnada = mesnadaCfg

	if err := updateCfgFile(cfg, func(config *Config) {
		config.Mesnada = mesnadaCfg
	}); err != nil {
		cfg.Mesnada = oldMesnada
		return err
	}

	return nil
}

// UpdateMesnadaDelegation updates the Mesnada delegation configuration and
// persists it to the config file, rolling back the in-memory value on failure.
func UpdateMesnadaDelegation(delegationCfg MesnadaDelegationConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	oldDelegation := cfg.Mesnada.Delegation
	cfg.Mesnada.Delegation = delegationCfg

	if err := updateCfgFile(cfg, func(config *Config) {
		config.Mesnada.Delegation = delegationCfg
	}); err != nil {
		cfg.Mesnada.Delegation = oldDelegation
		return err
	}

	return nil
}

// UpdateMesnadaOrchestrator updates the orchestrator (dispatcher) configuration
// and persists it to the config file. The new caps take effect for orchestrators
// created afterwards; a running orchestrator keeps the values it started with.
// DisabledEngines is the exception: it is read live on every spawn.
func UpdateMesnadaOrchestrator(orchestratorCfg MesnadaOrchestratorConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	orchestratorCfg.DisabledEngines = NormalizeMesnadaDisabledEngines(orchestratorCfg.DisabledEngines)
	oldOrchestrator := cfg.Mesnada.Orchestrator
	cfg.Mesnada.Orchestrator = orchestratorCfg

	if err := updateCfgFile(cfg, func(config *Config) {
		config.Mesnada.Orchestrator = orchestratorCfg
	}); err != nil {
		cfg.Mesnada.Orchestrator = oldOrchestrator
		return err
	}

	return nil
}

// UpdateRemembrances updates remembrances configuration and persists it to the config file.
func UpdateRemembrances(remembrancesCfg RemembrancesConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	if err := remembrancesCfg.ValidateDecisionFilter(); err != nil {
		return err
	}

	oldRemembrances := cfg.Remembrances
	cfg.Remembrances = remembrancesCfg

	if err := updateCfgFile(cfg, func(config *Config) {
		config.Remembrances = remembrancesCfg
	}); err != nil {
		cfg.Remembrances = oldRemembrances
		return err
	}

	Bus.Publish(ConfigChangeEvent{
		Section:   "remembrances",
		Timestamp: time.Now(),
		Source:    "config",
	})
	return nil
}

// UpdateOpenLit updates OpenLit configuration and persists it to the config file.
func UpdateOpenLit(openLitCfg OpenLitConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	oldOpenLit := cfg.OpenLit
	cfg.OpenLit = openLitCfg

	if err := updateCfgFile(cfg, func(config *Config) {
		config.OpenLit = openLitCfg
	}); err != nil {
		cfg.OpenLit = oldOpenLit
		return err
	}

	return nil
}

// UpdateInternalTools updates internal tools configuration and persists it to the config file.
func UpdateInternalTools(internalToolsCfg InternalToolsConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	oldInternalTools := cfg.InternalTools
	cfg.InternalTools = internalToolsCfg

	if err := updateCfgFile(cfg, func(config *Config) {
		config.InternalTools = internalToolsCfg
	}); err != nil {
		cfg.InternalTools = oldInternalTools
		return err
	}

	return nil
}

func UpdateProvider(name models.ModelProvider, apiKey string, baseURL string, disabled bool) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	if providerRequiresAPIKey(name) && strings.TrimSpace(apiKey) == "" && !disabled {
		return fmt.Errorf("provider %s requires an API key when enabled", name)
	}
	if (name == models.ProviderOllama || name == models.ProviderLlamaCpp) && strings.TrimSpace(baseURL) == "" && !disabled {
		return fmt.Errorf("provider %s requires a base URL when enabled", name)
	}

	if cfg.Providers == nil {
		cfg.Providers = make(map[models.ModelProvider]Provider)
	}

	oldProvider, hadProvider := cfg.Providers[name]
	newProvider := Provider{
		APIKey:   strings.TrimSpace(apiKey),
		BaseURL:  strings.TrimSpace(baseURL),
		Disabled: disabled,
	}
	cfg.Providers[name] = newProvider

	if err := updateCfgFile(cfg, func(config *Config) {
		if config.Providers == nil {
			config.Providers = make(map[models.ModelProvider]Provider)
		}
		config.Providers[name] = newProvider
	}); err != nil {
		if hadProvider {
			cfg.Providers[name] = oldProvider
		} else {
			delete(cfg.Providers, name)
		}
		return err
	}

	return nil
}

func providerRequiresAPIKey(provider models.ModelProvider) bool {
	return provider != models.ProviderCopilot && provider != models.ProviderOllama && provider != models.ProviderLlamaCpp && provider != models.ProviderOpenAICompatible
}

func refreshConfiguredDynamicModels(cfg *Config) {
	if cfg == nil {
		return
	}

	// Load cached models from previous sessions so they are available before any API fetch.
	if err := models.LoadModelCache(); err != nil {
		logging.Debug("Failed to load model cache", "error", err)
	}

	// An overlay that owns the provider list (a Control-managed install) owns
	// the local runtimes too: no detection, no refresh, and no model of a local
	// runtime left from the cache or the environment (local_runtimes.go).
	if localRuntimesOwnedByOverlay(cfg) {
		forgetLocalRuntimeModels()
		return
	}

	providerCfg, ok := cfg.Providers[models.ProviderOllama]
	if !ok {
		// Auto-detect Ollama if not configured
		if tryAutoDetectOllama(cfg) {
			providerCfg = cfg.Providers[models.ProviderOllama]
			ok = true
		}
	}

	if ok && !providerCfg.Disabled {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := models.RefreshProviderModels(ctx, models.ProviderOllama, providerCfg.APIKey, "", providerCfg.BaseURL); err != nil {
			logging.Debug("Failed to refresh Ollama models during config load", "error", err)
		}
	}

	// llama-cpp (llama-server)
	llamaCppCfg, llamaCppOk := cfg.Providers[models.ProviderLlamaCpp]
	if !llamaCppOk {
		if tryAutoDetectLlamaCpp(cfg) {
			llamaCppCfg = cfg.Providers[models.ProviderLlamaCpp]
			llamaCppOk = true
		}
	}

	if llamaCppOk && !llamaCppCfg.Disabled {
		ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel2()
		if err := models.RefreshProviderModels(ctx2, models.ProviderLlamaCpp, llamaCppCfg.APIKey, "", llamaCppCfg.BaseURL); err != nil {
			logging.Debug("Failed to refresh llama-cpp models during config load", "error", err)
		}
	}
}

// tryAutoDetectOllama pings Ollama's native API and registers it as a provider if reachable.
func tryAutoDetectOllama(cfg *Config) bool {
	rawBase := strings.TrimSpace(os.Getenv("OLLAMA_BASE_URL"))
	var pingURL string
	if rawBase == "" {
		pingURL = "http://localhost:11434/api/tags"
	} else {
		rawBase = strings.TrimRight(rawBase, "/")
		rawBase = strings.TrimSuffix(rawBase, "/v1")
		rawBase = strings.TrimSuffix(rawBase, "/api")
		pingURL = strings.TrimRight(rawBase, "/") + "/api/tags"
	}

	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(pingURL) //nolint:noctx
	if err != nil {
		return false
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}

	if cfg.Providers == nil {
		cfg.Providers = make(map[models.ModelProvider]Provider)
	}
	cfg.Providers[models.ProviderOllama] = Provider{}
	logging.Debug("Auto-detected Ollama", "url", pingURL)
	return true
}

// tryAutoDetectLlamaCpp pings the llama-server OpenAI-compat models endpoint
// and registers it as a provider if reachable.
func tryAutoDetectLlamaCpp(cfg *Config) bool {
	baseURL := models.ResolveLlamaCppBaseURL("")
	pingURL := strings.TrimRight(baseURL, "/") + "/models"

	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(pingURL) //nolint:noctx
	if err != nil {
		return false
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}

	if cfg.Providers == nil {
		cfg.Providers = make(map[models.ModelProvider]Provider)
	}
	cfg.Providers[models.ProviderLlamaCpp] = Provider{}
	logging.Debug("Auto-detected llama-cpp server", "url", pingURL)
	return true
}

func ensureAgentDefaults(cfg *Config) {
	if cfg == nil {
		return
	}
	if cfg.Agents == nil {
		cfg.Agents = make(map[AgentName]Agent)
	}

	// Coder first: every other agent inherits its model when it has none, so the
	// coder must be resolved before the rest are considered.
	if strings.TrimSpace(string(cfg.Agents[AgentCoder].Model)) == "" {
		_ = setDefaultModelForAgent(cfg, AgentCoder)
	}
	for _, agentName := range KnownAgentNames {
		if agentName == AgentCoder {
			continue
		}
		if strings.TrimSpace(string(cfg.Agents[agentName].Model)) != "" {
			continue
		}
		_ = setDefaultModelForAgent(cfg, agentName)
	}
}

// ensureEvaluatorDefaultModel seeds evaluator.model from the coder agent's
// provider (a small model of it, see defaultJudgeModel) the first time no evaluator model has ever been selected. With persist
// true (the user just selected the coder model) the choice is also written to
// the config file; with persist false (the load path) it stays in memory, so
// merely starting a command never rewrites, re-encodes or newly encrypts a
// config file that several processes may share. The seed is derived from the
// file on every load, so nothing is lost by not saving it. Once a model is
// present (this default or a later explicit user selection), it is left
// untouched — a later user selection always wins over the coder model.
func ensureEvaluatorDefaultModel(cfg *Config, persist bool) {
	if cfg == nil {
		return
	}
	if strings.TrimSpace(string(cfg.Evaluator.Model)) != "" {
		return
	}

	coderModel := cfg.Agents[AgentCoder].Model
	if strings.TrimSpace(string(coderModel)) == "" {
		return
	}

	coder, ok := models.SupportedModels()[coderModel]
	if !ok {
		return
	}
	model := defaultJudgeModel(cfg, coder)

	cfg.Evaluator.Model = model.ID
	cfg.Evaluator.Provider = string(model.Provider)

	if !persist {
		return
	}
	if err := updateCfgFile(cfg, func(config *Config) {
		config.Evaluator.Model = model.ID
		config.Evaluator.Provider = string(model.Provider)
	}); err != nil {
		logging.Warn("failed to persist default evaluator model", "error", err)
	}
}

// defaultJudgeModel picks the evaluator judge model when none is configured.
// The judge is a short, frequent JSON call, so a small/fast model is enough:
// the title agent's model when it is an explicitly chosen small model, else the
// most capable small chat model of the coder's provider (Haiku, gpt-*-mini,
// Gemini Flash...), else the coder model itself. The decision model is not a
// candidate: it serves the /v1/systemone router API, not chat completions.
func defaultJudgeModel(cfg *Config, coder models.Model) models.Model {
	supported := models.SupportedModels()
	if title := cfg.Agents[AgentTitle].Model; strings.TrimSpace(string(title)) != "" && title != coder.ID {
		if m, ok := supported[title]; ok && isSmallJudgeCandidate(m) && !isNonChatModel(m) && providerUsableForDefaults(cfg, m.Provider) {
			return m
		}
	}
	if isSmallJudgeCandidate(coder) {
		return coder
	}
	if m, ok := smallModelForProvider(coder.Provider); ok {
		return m
	}
	return coder
}

// smallModelForProvider returns the small chat model of a provider the judge
// should run on: the largest context window (newer generations of a family
// have it), then the cheapest output price (the judge is a frequent JSON call,
// so cost matters more than headroom), then the newer id, so the same catalog
// always yields the same pick. Small is matched on whole id words, so
// "gemini-2.5-pro" is not mistaken for a "mini" model.
func smallModelForProvider(provider models.ModelProvider) (models.Model, bool) {
	var best models.Model
	found := false
	for _, m := range models.SupportedModels() {
		if m.Provider != provider || !isSmallJudgeCandidate(m) || isNonChatModel(m) {
			continue
		}
		if !found || judgeModelBetter(m, best) {
			best, found = m, true
		}
	}
	return best, found
}

// judgeModelBetter reports whether a ranks before b as a judge model. A zero
// price means "unknown" and ranks after any known price.
func judgeModelBetter(a, b models.Model) bool {
	if a.ContextWindow != b.ContextWindow {
		return a.ContextWindow > b.ContextWindow
	}
	ac, bc := a.CostPer1MOut, b.CostPer1MOut
	if (ac > 0) != (bc > 0) {
		return ac > 0
	}
	if ac != bc {
		return ac < bc
	}
	return a.ID > b.ID
}

// isSmallJudgeCandidate is isSmallModel matched on whole id words: the
// substring match of isSmallModel also flags every "gemini" model as "mini".
func isSmallJudgeCandidate(model models.Model) bool {
	id := strings.ToLower(string(model.ID) + " " + model.APIModel)
	words := strings.FieldsFunc(id, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	})
	for _, w := range words {
		for _, marker := range smallModelMarkers {
			if w == marker {
				return true
			}
		}
	}
	return false
}

func firstModelForProvider(provider models.ModelProvider) (models.Model, bool) {
	modelList := make([]models.Model, 0)
	for _, model := range models.SupportedModels() {
		if model.Provider == provider {
			modelList = append(modelList, model)
		}
	}
	if len(modelList) == 0 {
		return models.Model{}, false
	}

	sort.Slice(modelList, func(i, j int) bool {
		if modelList[i].Name != modelList[j].Name {
			return modelList[i].Name < modelList[j].Name
		}
		return modelList[i].ID < modelList[j].ID
	})

	return modelList[0], true
}

// UpdateMCPServer adds or replaces one MCP server entry.
//
// It refuses an entry a configuration overlay locked (mcpServers.<name>, or
// the whole mcpServers map), so a distribution that supplies some servers
// centrally keeps them out of reach of the API, the settings screens and the
// setup tool, while the user's own entries stay writable.
func UpdateMCPServer(name string, server MCPServer) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("MCP server name cannot be empty")
	}
	if err := ErrIfLocked(mcpServerPath(name)); err != nil {
		return err
	}

	if cfg.MCPServers == nil {
		cfg.MCPServers = make(map[string]MCPServer)
	}

	oldServer, hadServer := cfg.MCPServers[name]
	newServer := MCPServer{
		Command: server.Command,
		Env:     append([]string(nil), server.Env...),
		Args:    append([]string(nil), server.Args...),
		Type:    server.Type,
		URL:     server.URL,
		Headers: cloneStringMap(server.Headers),
		Timeout: server.Timeout,
		Auth:    cloneMCPAuth(server.Auth),
	}
	if newServer.Type == "" {
		newServer.Type = MCPStdio
	}
	cfg.MCPServers[name] = newServer

	if err := updateCfgFile(cfg, func(config *Config) {
		if config.MCPServers == nil {
			config.MCPServers = make(map[string]MCPServer)
		}
		config.MCPServers[name] = newServer
	}); err != nil {
		if hadServer {
			cfg.MCPServers[name] = oldServer
		} else {
			delete(cfg.MCPServers, name)
		}
		return err
	}

	return nil
}

// mcpServerPath is the dotted configuration path of one MCP server entry, the
// path an overlay locks and a UI policy hides.
func mcpServerPath(name string) string { return "mcpServers." + name }

// DeleteMCPServer removes one MCP server entry, refusing a locked one for the
// reason UpdateMCPServer does.
func DeleteMCPServer(name string) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	if err := ErrIfLocked(mcpServerPath(name)); err != nil {
		return err
	}

	oldServer, hadServer := cfg.MCPServers[name]
	if !hadServer {
		return fmt.Errorf("MCP server %s not found", name)
	}
	delete(cfg.MCPServers, name)

	if err := updateCfgFile(cfg, func(config *Config) {
		delete(config.MCPServers, name)
	}); err != nil {
		cfg.MCPServers[name] = oldServer
		return err
	}

	return nil
}

func UpdateLSP(language string, lsp LSPConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	if strings.TrimSpace(language) == "" {
		return fmt.Errorf("LSP language cannot be empty")
	}

	if cfg.LSP == nil {
		cfg.LSP = make(map[string]LSPConfig)
	}

	oldLSP, hadLSP := cfg.LSP[language]
	newLSP := LSPConfig{
		Disabled:  lsp.Disabled,
		Command:   lsp.Command,
		Args:      append([]string(nil), lsp.Args...),
		Options:   lsp.Options,
		Languages: append([]string(nil), lsp.Languages...),
		Filenames: append([]string(nil), lsp.Filenames...),
		Autostart: lsp.Autostart,
	}
	cfg.LSP[language] = newLSP

	if err := updateCfgFile(cfg, func(config *Config) {
		if config.LSP == nil {
			config.LSP = make(map[string]LSPConfig)
		}
		config.LSP[language] = newLSP
	}); err != nil {
		if hadLSP {
			cfg.LSP[language] = oldLSP
		} else {
			delete(cfg.LSP, language)
		}
		return err
	}

	return nil
}

func DeleteLSP(language string) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	oldLSP, hadLSP := cfg.LSP[language]
	if !hadLSP {
		return fmt.Errorf("LSP %s not found", language)
	}
	delete(cfg.LSP, language)

	if err := updateCfgFile(cfg, func(config *Config) {
		delete(config.LSP, language)
	}); err != nil {
		cfg.LSP[language] = oldLSP
		return err
	}

	return nil
}

func cloneStringMap(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}

	cloned := make(map[string]string, len(values))
	for key, value := range values {
		cloned[key] = value
	}

	return cloned
}

// LoadGitHubToken loads a GitHub OAuth token from the saved Copilot login,
// environment variables, or compatible external tooling.
func LoadGitHubToken() (string, error) {
	return auth.LoadGitHubOAuthToken()
}

func UpdateAgent(agentName AgentName, agent Agent) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	if cfg.Agents == nil {
		cfg.Agents = make(map[AgentName]Agent)
	}

	oldAgent, hadAgent := cfg.Agents[agentName]
	// Harness knobs are not carried by the settings payloads (TUI/WebUI): keep
	// the configured values instead of resetting them on every save.
	if hadAgent {
		agent.MaxSteps = oldAgent.MaxSteps
		agent.CompletionCheck = oldAgent.CompletionCheck
		agent.RunEndCompactThreshold = oldAgent.RunEndCompactThreshold
		agent.ElapsedNoticeMinutes = oldAgent.ElapsedNoticeMinutes
		agent.ContextStrategy = oldAgent.ContextStrategy
		agent.ContextBudgetTokens = oldAgent.ContextBudgetTokens
		agent.ToolResultClearing = oldAgent.ToolResultClearing
		if agent.NativeServerTools == nil {
			agent.NativeServerTools = oldAgent.NativeServerTools
		}
	}
	cfg.Agents[agentName] = agent

	if err := updateCfgFile(cfg, func(config *Config) {
		if config.Agents == nil {
			config.Agents = make(map[AgentName]Agent)
		}
		config.Agents[agentName] = agent
	}); err != nil {
		if hadAgent {
			cfg.Agents[agentName] = oldAgent
		} else {
			delete(cfg.Agents, agentName)
		}
		return err
	}

	return nil
}

// PersonaSelectorUsesDecisionModel reports whether the persona-selector agent
// is configured to pick the persona with a decision model (model auto mode),
// falling back to the agent's own LLM model. It is false when the
// configuration is not loaded.
func PersonaSelectorUsesDecisionModel() bool {
	cfg := Get()
	if cfg == nil {
		return false
	}
	return cfg.Agents[AgentPersonaSelector].UseDecisionModel
}

// AnyDecisionConsumerEnabled reports whether any consumer of the shared
// decision model is on: model auto mode, the persona selector
// (useDecisionModel) or the context relevance filter (context enrichment or
// memory context). It gates the decision model warm-up.
func AnyDecisionConsumerEnabled() bool {
	cfg := Get()
	return cfg.AnyDecisionConsumerEnabled()
}

// AnyDecisionConsumerEnabled is the *Config form of the package-level
// predicate. A nil receiver reports false.
func (c *Config) AnyDecisionConsumerEnabled() bool {
	if c == nil {
		return false
	}
	return c.ModelAutoMode.Enabled ||
		c.Agents[AgentPersonaSelector].UseDecisionModel ||
		c.Remembrances.ContextEnrichmentDecisionFilterEnabled ||
		c.Remembrances.MemoryContextDecisionFilterEnabled
}

// UpdateAgentUseDecisionModel sets and persists the UseDecisionModel flag of
// the persona-selector agent. Any other agent is rejected. The agent's model
// and other settings are left untouched; the model may stay empty.
func UpdateAgentUseDecisionModel(name AgentName, on bool) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	if name != AgentPersonaSelector {
		return fmt.Errorf("useDecisionModel is only supported for the %s agent", AgentPersonaSelector)
	}
	if err := ErrIfLocked("agents." + string(name) + ".useDecisionModel"); err != nil {
		return err
	}

	if cfg.Agents == nil {
		cfg.Agents = make(map[AgentName]Agent)
	}
	oldAgent, hadAgent := cfg.Agents[name]
	next := oldAgent
	next.UseDecisionModel = on
	cfg.Agents[name] = next

	if err := updateCfgFile(cfg, func(config *Config) {
		if config.Agents == nil {
			config.Agents = make(map[AgentName]Agent)
		}
		a := config.Agents[name]
		a.UseDecisionModel = on
		config.Agents[name] = a
	}); err != nil {
		if hadAgent {
			cfg.Agents[name] = oldAgent
		} else {
			delete(cfg.Agents, name)
		}
		return err
	}
	return nil
}

func UpdateGeneral(workingDir, logFile string, debugLSP bool, contextPaths []string, dataDir string) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	oldWorkingDir := cfg.WorkingDir
	oldLogFile := cfg.LogFile
	oldDebugLSP := cfg.DebugLSP
	oldContextPaths := cfg.ContextPaths
	oldDataDir := cfg.Data.Directory

	cfg.WorkingDir = workingDir
	cfg.LogFile = logFile
	cfg.DebugLSP = debugLSP
	cfg.ContextPaths = append([]string(nil), contextPaths...)
	cfg.Data.Directory = dataDir

	if err := updateCfgFile(cfg, func(config *Config) {
		config.WorkingDir = workingDir
		config.LogFile = logFile
		config.DebugLSP = debugLSP
		config.ContextPaths = append([]string(nil), contextPaths...)
		config.Data.Directory = dataDir
	}); err != nil {
		cfg.WorkingDir = oldWorkingDir
		cfg.LogFile = oldLogFile
		cfg.DebugLSP = oldDebugLSP
		cfg.ContextPaths = oldContextPaths
		cfg.Data.Directory = oldDataDir
		return err
	}

	return nil
}

func UpdateServer(server APIServerConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	oldServer := cfg.Server
	cfg.Server = server

	if err := updateCfgFile(cfg, func(config *Config) {
		config.Server = server
	}); err != nil {
		cfg.Server = oldServer
		return err
	}

	return nil
}

func UpdateContainer(containerCfg ContainerConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	normalized, err := NormalizeContainerConfig(containerCfg)
	if err != nil {
		return err
	}

	oldContainer := cfg.Container
	cfg.Container = normalized

	if err := updateCfgFile(cfg, func(config *Config) {
		config.Container = normalized
	}); err != nil {
		cfg.Container = oldContainer
		return err
	}

	return nil
}

// UpdateSandbox validates and persists the sandbox section. It always writes
// the GLOBAL config file: a project-local file may only tighten the sandbox
// (see SandboxConfig), so persisting a UI choice there could be discarded on
// the next load. The in-memory value is the one a fresh Load would produce,
// i.e. the new global value with the project-local tightening re-applied.
func UpdateSandbox(sandboxCfg SandboxConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	normalized, err := NormalizeSandboxConfig(sandboxCfg)
	if err != nil {
		return err
	}

	oldSandbox := cfg.Sandbox
	// A locked field may not change. One that merely echoes the enforced
	// value back is accepted: the in-memory value keeps the enforced
	// (overlay) value and the file keeps its own.
	if err := ErrIfSandboxLockedChange(oldSandbox, normalized); err != nil {
		return err
	}
	cfg.Sandbox = keepLockedSandboxFields(
		tightenSandboxConfig(normalized, readProjectSandboxConfig(cfg.WorkingDir), cfg.WorkingDir),
		oldSandbox)

	if err := updateGlobalCfgFile(func(config *Config) {
		config.Sandbox = keepLockedSandboxFields(normalized, config.Sandbox)
	}); err != nil {
		cfg.Sandbox = oldSandbox
		return err
	}

	return nil
}

func UpdateLua(lua LuaConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	// Same rule as UpdateSkills: a changed value under a locked path is refused,
	// an echo of the current value is not.
	if !reflect.DeepEqual(lua, cfg.Lua) {
		if err := ErrIfLocked("Lua"); err != nil {
			return err
		}
	}

	oldLua := cfg.Lua
	cfg.Lua = lua

	if err := updateCfgFile(cfg, func(config *Config) {
		config.Lua = lua
	}); err != nil {
		cfg.Lua = oldLua
		return err
	}

	return nil
}

func NormalizeContainerConfig(containerCfg ContainerConfig) (ContainerConfig, error) {
	containerCfg.Runtime = strings.ToLower(strings.TrimSpace(containerCfg.Runtime))
	if containerCfg.Runtime == "" {
		containerCfg.Runtime = "host"
	}
	switch containerCfg.Runtime {
	case "host", "docker", "podman", "embedded", "auto":
	default:
		return ContainerConfig{}, fmt.Errorf("runtime must be one of host, docker, podman, embedded, auto")
	}

	containerCfg.Image = strings.TrimSpace(containerCfg.Image)
	containerCfg.PullPolicy = strings.ToLower(strings.TrimSpace(containerCfg.PullPolicy))
	switch containerCfg.PullPolicy {
	case "", "always", "never", "if-not-present":
	default:
		return ContainerConfig{}, fmt.Errorf("pull_policy must be one of always, never, if-not-present")
	}

	containerCfg.Socket = strings.TrimSpace(containerCfg.Socket)
	containerCfg.WorkDir = strings.TrimSpace(containerCfg.WorkDir)
	containerCfg.Network = strings.TrimSpace(containerCfg.Network)
	containerCfg.User = strings.TrimSpace(containerCfg.User)
	containerCfg.CPULimit = strings.TrimSpace(containerCfg.CPULimit)
	containerCfg.MemLimit = strings.TrimSpace(containerCfg.MemLimit)
	containerCfg.EmbeddedCacheDir = strings.TrimSpace(containerCfg.EmbeddedCacheDir)
	if containerCfg.PidsLimit < 0 {
		return ContainerConfig{}, fmt.Errorf("pids_limit must be non-negative")
	}
	if containerCfg.EmbeddedGCKeepN < 0 {
		return ContainerConfig{}, fmt.Errorf("embedded_gc_keep_n must be non-negative")
	}

	containerCfg.AllowEnv = normalizeStringSlice(containerCfg.AllowEnv)
	containerCfg.AllowMounts = normalizeStringSlice(containerCfg.AllowMounts)
	containerCfg.ExtraEnv = normalizeStringSlice(containerCfg.ExtraEnv)
	containerCfg.ExtraMounts = normalizeStringSlice(containerCfg.ExtraMounts)

	return containerCfg, nil
}

func UpdateMCPGateway(gw MCPGatewayConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	if err := ErrIfLocked("mcpGateway"); err != nil {
		return err
	}

	oldGW := cfg.MCPGateway
	cfg.MCPGateway = gw

	if err := updateCfgFile(cfg, func(config *Config) {
		config.MCPGateway = gw
	}); err != nil {
		cfg.MCPGateway = oldGW
		return err
	}

	return nil
}

// UpdateMCPServerConfig updates the MCPServer configuration block and persists
// it to the config file.
func UpdateMCPServerConfig(mcpSrv MCPServerConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	old := cfg.MCPServer
	cfg.MCPServer = mcpSrv

	if err := updateCfgFile(cfg, func(config *Config) {
		config.MCPServer = mcpSrv
	}); err != nil {
		cfg.MCPServer = old
		return err
	}

	return nil
}

func UpdateSnapshots(snap SnapshotsConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	oldSnap := cfg.Snapshots
	cfg.Snapshots = snap

	if err := updateCfgFile(cfg, func(config *Config) {
		config.Snapshots = snap
	}); err != nil {
		cfg.Snapshots = oldSnap
		return err
	}

	return nil
}

func normalizeStringSlice(values []string) []string {
	if len(values) == 0 {
		return nil
	}

	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		out = append(out, value)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func UpdateCronJobs(cronJobs CronJobsConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	if err := validateCronJobs(cronJobs); err != nil {
		return err
	}

	oldCronJobs := cfg.CronJobs
	cfg.CronJobs = cronJobs

	if err := updateCfgFile(cfg, func(config *Config) {
		config.CronJobs = cronJobs
	}); err != nil {
		cfg.CronJobs = oldCronJobs
		return err
	}

	return nil
}

// DefaultCorrectionsPatterns returns the default regexes that flag a user turn
// as a correction of the assistant. They are deliberately specific: bare
// negations ("no", "no problem", "no, that's fine", "no pasa nada") and
// re-requests ("vuelve a ...") are NOT corrections and must not match.
func DefaultCorrectionsPatterns() []string {
	return []string{
		// English: explicit rejection
		`(?i)\bthat'?s (not right|wrong|incorrect)\b`,
		`(?i)\b(you'?re|this is|it'?s) (wrong|incorrect)\b`,
		`(?i)\bthat'?s not (what|how|it|correct)\b`,
		`(?i)\bnot what i (asked|wanted|meant|said)\b`,
		`(?i)\bthat (didn'?t|doesn'?t|did not|does not) work\b`,
		`(?i)\byou (missed|forgot|broke|misunderstood)\b`,
		`(?i)\b(undo|revert) (that|this|it|the last)\b`,
		`(?i)^\s*(undo|revert)\b`,
		`(?i)\bstill (failing|broken|not working|wrong|fails|the same)\b`,
		`(?i)\b(don'?t|do not) do that\b`,
		`(?i)\bi said (don'?t|not to|do not)\b`,
		`(?i)\bstop doing\b`,
		`(?i)\bfix that\b`,
		`(?i)\bmistake\b`,
		// Spanish: explicit rejection
		`(?i)\beso no es lo que\b`,
		`(?i)\bno era eso\b`,
		`(?i)\beso no era\b`,
		`(?i)\bno es (lo que|correcto)\b`,
		`(?i)\b(está|esta) (mal|incorrecto)\b`,
		`(?i)\bte equivocaste\b`,
		`(?i)\basí no\b`,
		`(?i)\bno lo hagas\b`,
		`(?i)\bdeshaz(lo)?\b`,
		`(?i)\brevierte\b`,
		`(?i)\bsigue (fallando|roto|sin funcionar)\b`,
		`(?i)\bsigue (igual|mal)\b`,
		`(?i)\barréglalo\b`,
		`(?i)\bte (olvidaste|dejaste)\b`,
	}
}

// JudgeWithDefaults fills unset judge settings. The daily budgets are only
// defaulted when no judge setting is present at all, because 0 is a valid
// "unlimited" value for them.
func JudgeWithDefaults(j JudgeConfig) JudgeConfig {
	if j.IsZero() {
		j.DailyCalls = 20
		j.DailyTokens = 200000
	}
	if j.HighReward == 0 {
		j.HighReward = 0.8
	}
	if j.LowReward == 0 {
		j.LowReward = 0.3
	}
	if j.MinTurns == 0 {
		j.MinTurns = 4
	}
	if j.MaxTranscriptTokens == 0 {
		j.MaxTranscriptTokens = 6000
	}
	return j
}

// EvaluatorWithDefaults returns a copy of eval with zero/empty values replaced
// by the recommended defaults. This ensures the TUI and Web-UI always display
// sensible values even when the user has not explicitly configured the evaluator.
func EvaluatorWithDefaults(eval EvaluatorConfig) EvaluatorConfig {
	// Detect a fully zero-initialised struct (user has never configured the evaluator).
	// CorrectionsPatterns being nil is a reliable signal because viper always populates
	// it from the default slice when the config is properly loaded.
	fullyUnset := len(eval.CorrectionsPatterns) == 0 &&
		eval.AlphaWeight == 0 && eval.BetaWeight == 0 && eval.ExplorationC == 0

	if eval.AlphaWeight == 0 {
		eval.AlphaWeight = 0.8
	}
	if eval.BetaWeight == 0 {
		eval.BetaWeight = 0.2
	}
	if len(eval.CorrectionsPatterns) == 0 {
		eval.CorrectionsPatterns = DefaultCorrectionsPatterns()
	}
	if eval.ExplorationC == 0 {
		eval.ExplorationC = 1.41
	}
	if eval.MinSessionsForUCB == 0 {
		eval.MinSessionsForUCB = 5
	}
	if eval.MaxTokensBaseline == 0 {
		eval.MaxTokensBaseline = 50
	}
	if eval.MaxSkills == 0 {
		eval.MaxSkills = 100
	}
	if eval.IdleTimeout == "" {
		eval.IdleTimeout = "30m"
	}
	if eval.BackfillLimit == 0 {
		eval.BackfillLimit = 50
	}
	if eval.ContextTrimmer.MinConfidence == 0 {
		eval.ContextTrimmer.MinConfidence = 0.7
	}
	eval.Judge = JudgeWithDefaults(eval.Judge)
	// Legacy alpha/beta migrate transparently into the weights table.
	eval.Weights = eval.ResolvedWeights()
	// Async defaults to true but bool zero-value is false; only apply the default
	// when the struct is fully unset so we don't override a deliberate false.
	if fullyUnset {
		eval.Async = true
		eval.Templates.Enabled = true
	}
	if len(eval.TaskPatterns) == 0 {
		eval.TaskPatterns = []TaskPatternConfig{
			{Pattern: `fix|bug|error|crash|exception|failing|panic|traceback`, TaskType: "debug"},
			{Pattern: `refactor|rename|reorganize|clean\s+up|extract|move`, TaskType: "refactor"},
			{Pattern: `explain|how\s+does|what\s+is|describe|understand|document`, TaskType: "explain"},
			{Pattern: `test|spec|coverage|assert|mock`, TaskType: "test"},
			{Pattern: `implement|create|add\s+feature|build`, TaskType: "code"},
			{Pattern: `find|search|where\s+is|locate|grep\s+for`, TaskType: "search"},
		}
	}
	return eval
}

func normalizeEvaluatorConfig(eval EvaluatorConfig) (EvaluatorConfig, error) {
	eval = EvaluatorWithDefaults(eval)
	eval.Model = models.NormalizeModelID(string(eval.Model))
	eval.Provider = strings.TrimSpace(eval.Provider)

	if eval.Model == "" {
		if eval.Enabled {
			return EvaluatorConfig{}, fmt.Errorf("evaluator.model is required when evaluator is enabled")
		}
		eval.Provider = ""
		return eval, nil
	}

	model, ok := models.SupportedModels()[eval.Model]
	if !ok {
		return EvaluatorConfig{}, fmt.Errorf("unsupported evaluator.model %q", eval.Model)
	}

	expectedProvider := string(model.Provider)
	if eval.Provider == "" {
		eval.Provider = expectedProvider
	} else if eval.Provider != expectedProvider {
		return EvaluatorConfig{}, fmt.Errorf("evaluator.provider must match model provider %q", expectedProvider)
	}

	return eval, nil
}

func UpdateEvaluator(eval EvaluatorConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	normalized, err := normalizeEvaluatorConfig(eval)
	if err != nil {
		return err
	}

	oldEval := cfg.Evaluator
	cfg.Evaluator = normalized

	configFile, err := resolveConfigFilePath(cfg)
	if err != nil {
		cfg.Evaluator = oldEval
		return err
	}
	persistEmptyEvaluator := configFileFormat(configFile) != "toml"

	if err := updateCfgFile(cfg, func(config *Config) {
		config.Evaluator = normalized
		if !persistEmptyEvaluator && !normalized.Enabled && normalized.Model == "" {
			config.Evaluator = EvaluatorConfig{}
		}
	}); err != nil {
		cfg.Evaluator = oldEval
		return err
	}

	return nil
}

func UpdateBash(bash BashConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	oldBash := cfg.Bash
	cfg.Bash = bash

	if err := updateCfgFile(cfg, func(config *Config) {
		config.Bash = bash
	}); err != nil {
		cfg.Bash = oldBash
		return err
	}

	return nil
}

// UpdateTokenOptimization updates the Token Optimization configuration and
// persists it to the config file.
func UpdateTokenOptimization(to TokenOptimizationConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	old := cfg.TokenOptimization
	cfg.TokenOptimization = to

	if err := updateCfgFile(cfg, func(config *Config) {
		config.TokenOptimization = to
	}); err != nil {
		cfg.TokenOptimization = old
		return err
	}

	return nil
}

// UpdateCaveman updates the caveman output-brevity configuration and persists it
// to the config file. The default mode is normalized before saving; an
// unsupported level is rejected so a typo can never silently disable the feature
// (or enable an unknown one). Session overrides set via /caveman are unaffected.
func UpdateCaveman(cm CavemanConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	raw := strings.ToLower(strings.TrimSpace(cm.DefaultMode))
	switch raw {
	case "", "off":
		cm.DefaultMode = ""
	case "lite", "full", "ultra":
		cm.DefaultMode = raw
	default:
		return fmt.Errorf("invalid caveman default mode %q: must be one of off, lite, full, ultra", cm.DefaultMode)
	}

	old := cfg.Caveman
	cfg.Caveman = cm

	if err := updateCfgFile(cfg, func(config *Config) {
		config.Caveman = cm
	}); err != nil {
		cfg.Caveman = old
		return err
	}

	return nil
}

// UpdateSkillsCatalog updates skills catalog configuration and persists it to the config file.
func UpdateSkillsCatalog(sc SkillsCatalogConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	// A locked catalogue setting (an extension owns the catalogue) may not
	// change; echoing the current value back is accepted so the skills page can
	// still save the settings the user owns.
	if !reflect.DeepEqual(sc, cfg.SkillsCatalog) {
		if err := ErrIfLocked("SkillsCatalog"); err != nil {
			return err
		}
	}

	oldSC := cfg.SkillsCatalog
	cfg.SkillsCatalog = sc

	if err := updateCfgFile(cfg, func(config *Config) {
		config.SkillsCatalog = sc
	}); err != nil {
		cfg.SkillsCatalog = oldSC
		return err
	}

	return nil
}

// UpdatePersonaAutoSelect updates persona auto-select configuration and persists it.
func UpdatePersonaAutoSelect(pasCfg PersonaAutoSelectConfig) error {
	cfg := Get()
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	old := cfg.PersonaAutoSelect
	cfg.PersonaAutoSelect = pasCfg

	if err := updateCfgFile(cfg, func(config *Config) {
		config.PersonaAutoSelect = pasCfg
	}); err != nil {
		cfg.PersonaAutoSelect = old
		return err
	}

	return nil
}
