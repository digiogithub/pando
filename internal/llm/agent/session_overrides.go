package agent

import (
	"context"
	"strings"
	"sync"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/prompt"
	"github.com/digiogithub/pando/internal/llm/tools"
)

// SessionLLMOverrides holds per-session runtime overrides that should take
// precedence over agent config when building a request-scoped provider.
//
// These overrides are the mechanism that makes a single process safe to run
// several agent loops in parallel (e.g. an ACP server serving multiple
// concurrent sessions, or a warm delegation instance): instead of mutating
// shared/global agent state per prompt, each session threads its model,
// persona and inference settings through the request context so two
// concurrent runs never clobber each other.
type SessionLLMOverrides struct {
	// Model, when non-empty, replaces the agent's configured model for this
	// session only (request-scoped; does not touch global config).
	Model models.ModelID
	// ReasoningEffort / ThinkingMode override inference settings per session.
	ReasoningEffort string
	ThinkingMode    config.ThinkingMode
	// Persona, when non-empty, selects a specific persona for this session.
	// It is only honored when PersonaScoped is true.
	Persona string
	// PersonaScoped marks the session as managing its own persona
	// authoritatively: when true, the per-session Persona (or, if empty,
	// auto-selection) takes precedence over the package-global active persona.
	// This is what lets concurrent sessions use different personas safely.
	PersonaScoped bool
	// Prompt is extra system-prompt text appended for this session only, on
	// top of whatever persona content PersonaScoped resolves (see
	// getPersonaContent in persona_selector.go). It is only honored when
	// PersonaScoped is true, exactly like Persona above: this is the AG-UI
	// per-profile Prompt override (PANDO-US-0014) reusing the existing
	// per-session mechanism instead of adding a second one.
	Prompt string
	// SystemPrompt, when non-empty, REPLACES the agent's built-in system prompt
	// (the composed identity/workflow/conventions sections and the project
	// context file injection) for this session. Persona, Prompt, skills and the
	// other sections buildSystemMessage appends after the base prompt still
	// apply. It is the AG-UI per-profile SystemPrompt override and, unlike
	// Persona/Prompt, does not depend on PersonaScoped. Empty keeps the
	// built-in prompt.
	SystemPrompt string
	// AutoMode is the explicit per-session Auto model mode choice: nil means
	// "follow the global selection" (config modelAutoMode), true/false force it
	// on/off for this session (see SessionAutoMode in model_auto.go).
	AutoMode *bool
}

func (o SessionLLMOverrides) isEmpty() bool {
	return o.Model == "" &&
		o.AutoMode == nil &&
		o.ReasoningEffort == "" &&
		o.ThinkingMode == "" &&
		o.Persona == "" &&
		o.Prompt == "" &&
		o.SystemPrompt == "" &&
		!o.PersonaScoped
}

var sessionLLMOverrides sync.Map

// sessionLLMOverridesMu serializes writers. Reads stay lock-free through the
// sync.Map; the mutex only exists so read-modify-write updates of a single field
// (SetSessionModelOverride) cannot lose a concurrent full-struct write.
var sessionLLMOverridesMu sync.Mutex

func SetSessionLLMOverrides(sessionID string, overrides SessionLLMOverrides) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}

	sessionLLMOverridesMu.Lock()
	defer sessionLLMOverridesMu.Unlock()
	storeSessionLLMOverrides(sessionID, overrides)
}

// SessionLLMOverridesFor returns the overrides stored for a session, or the zero
// value when none are set. Unlike sessionLLMOverridesForContext it does not need
// a request context, so callers outside the agent loop (the pando_setup bridge)
// can read the session's effective model.
func SessionLLMOverridesFor(sessionID string) SessionLLMOverrides {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return SessionLLMOverrides{}
	}
	value, ok := sessionLLMOverrides.Load(sessionID)
	if !ok {
		return SessionLLMOverrides{}
	}
	overrides, ok := value.(SessionLLMOverrides)
	if !ok {
		return SessionLLMOverrides{}
	}
	return overrides
}

// SetSessionModelOverride replaces only the model of a session's overrides,
// keeping persona and inference settings intact. Writing the whole struct here
// would silently drop the persona ACP or the Web UI installed for the session.
// An empty model clears just the model override.
//
// Selecting a concrete (non-empty) model also switches Auto mode off for the
// session: picking a model by hand is an explicit "stop routing". Auto's own
// turn-scoped application uses setAutoTurnModelOverride, which leaves the flag
// alone.
func SetSessionModelOverride(sessionID string, model models.ModelID) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}

	sessionLLMOverridesMu.Lock()
	defer sessionLLMOverridesMu.Unlock()

	current := SessionLLMOverridesFor(sessionID)
	current.Model = model
	if model != "" {
		off := false
		current.AutoMode = &off
	}
	storeSessionLLMOverrides(sessionID, current)
}

// DraftSessionID keys the model selection made before a session exists (the
// TUI model dialog on an empty chat). It is never a real session: the selection
// is moved onto the session created by the first prompt with
// AdoptDraftSessionOverrides.
const DraftSessionID = "draft:new-session"

// AdoptDraftSessionOverrides moves the model selection stored under
// DraftSessionID onto sessionID and clears the draft. It is a no-op when no
// draft selection exists.
func AdoptDraftSessionOverrides(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || sessionID == DraftSessionID {
		return
	}

	sessionLLMOverridesMu.Lock()
	defer sessionLLMOverridesMu.Unlock()

	draft := SessionLLMOverridesFor(DraftSessionID)
	if draft.isEmpty() {
		return
	}
	current := SessionLLMOverridesFor(sessionID)
	current.Model = draft.Model
	current.AutoMode = draft.AutoMode
	storeSessionLLMOverrides(sessionID, current)
	sessionLLMOverrides.Delete(DraftSessionID)
}

// storeSessionLLMOverrides normalizes and persists the overrides. Callers must
// hold sessionLLMOverridesMu.
func storeSessionLLMOverrides(sessionID string, overrides SessionLLMOverrides) {
	normalized := SessionLLMOverrides{
		Model:           overrides.Model,
		ReasoningEffort: normalizeSessionReasoningEffort(overrides.ReasoningEffort),
		ThinkingMode:    normalizeSessionThinkingMode(overrides.ThinkingMode),
		Persona:         strings.TrimSpace(overrides.Persona),
		PersonaScoped:   overrides.PersonaScoped,
		Prompt:          overrides.Prompt,
		SystemPrompt:    overrides.SystemPrompt,
	}
	if overrides.AutoMode != nil {
		v := *overrides.AutoMode
		normalized.AutoMode = &v
	}
	if normalized.isEmpty() {
		sessionLLMOverrides.Delete(sessionID)
		return
	}

	sessionLLMOverrides.Store(sessionID, normalized)
}

func sessionLLMOverridesForContext(ctx context.Context) SessionLLMOverrides {
	return SessionLLMOverridesFor(sessionIDFromContext(ctx))
}

func sessionIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if sessionID, ok := ctx.Value(prompt.SessionIDKey).(string); ok && strings.TrimSpace(sessionID) != "" {
		return strings.TrimSpace(sessionID)
	}
	if sessionID, ok := ctx.Value(tools.SessionIDContextKey).(string); ok && strings.TrimSpace(sessionID) != "" {
		return strings.TrimSpace(sessionID)
	}
	return ""
}

// effectiveReasoningEffort resolves the reasoning effort for a request, in
// precedence order: session override, agent config, model default. Unlike the
// old fixed "medium" default, every result is clamped against the resolved
// model's accepted effort set so an invalid value can never be sent upstream.
func effectiveReasoningEffort(model models.Model, agentConfig config.Agent, overrides SessionLLMOverrides) string {
	if overrides.ReasoningEffort != "" {
		if effort := models.NormalizeReasoningEffort(model, overrides.ReasoningEffort); effort != "" {
			return effort
		}
	}
	if agentConfig.ReasoningEffort != "" {
		if effort := models.NormalizeReasoningEffort(model, agentConfig.ReasoningEffort); effort != "" {
			return effort
		}
	}
	return models.DefaultReasoningEffort(model)
}

// effectiveAnthropicEffort is effectiveReasoningEffort with one adjustment:
// utility roles (title, persona selector, cli-assist, context enricher,
// summarizer, task) on a Claude model that always reasons run at effort "low",
// unless the agent's effort was set explicitly in the configuration. Their
// output budgets are small and the model cannot switch thinking off.
func effectiveAnthropicEffort(agentName config.AgentName, model models.Model, agentConfig config.Agent, overrides SessionLLMOverrides) string {
	if agentConfig.ReasoningEffort == "" && config.IsUtilityRole(agentName) && models.AnthropicThinkingAlwaysOn(model.APIModel) {
		if effort := models.NormalizeReasoningEffort(model, "low"); effort != "" {
			return effort
		}
		return "low"
	}
	return effectiveReasoningEffort(model, agentConfig, overrides)
}

func effectiveAnthropicThinkingMode(model models.Model, agentConfig config.Agent, overrides SessionLLMOverrides) config.ThinkingMode {
	if overrides.ThinkingMode != "" {
		return overrides.ThinkingMode
	}
	return defaultAnthropicThinkingMode(model, agentConfig.ThinkingMode)
}

// normalizeSessionReasoningEffort canonicalises a stored per-session effort
// override. It accepts the union of effort values any model family exposes
// (none/minimal/low/medium/high/xhigh/max); per-model validity is enforced later
// in effectiveReasoningEffort against the resolved model.
func normalizeSessionReasoningEffort(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max":
		return strings.ToLower(strings.TrimSpace(value))
	default:
		return ""
	}
}

func normalizeSessionThinkingMode(value config.ThinkingMode) config.ThinkingMode {
	switch config.ThinkingMode(strings.ToLower(strings.TrimSpace(string(value)))) {
	case config.ThinkingDisabled:
		return config.ThinkingDisabled
	case config.ThinkingLow:
		return config.ThinkingLow
	case config.ThinkingMedium:
		return config.ThinkingMedium
	case config.ThinkingHigh:
		return config.ThinkingHigh
	default:
		return ""
	}
}
