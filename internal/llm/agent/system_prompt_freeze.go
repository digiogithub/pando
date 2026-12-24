package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/extevents"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/skills"
	"github.com/digiogithub/pando/internal/version"
)

// Session-stable system prompt
//
// Providers cache the request prefix (Anthropic cache_control, OpenAI automatic
// prefix caching). The system prompt sits at the start of that prefix, so any
// byte that changes in it between turns re-bills the whole history at the
// uncached rate. The rules this file implements:
//
//   - The system prompt of a session is built once and reused verbatim. It is
//     keyed by everything that legitimately selects a different prompt (agent,
//     provider, model, tool set, session overrides, start-of-session persona and
//     policies); the same key always returns the same bytes for the life of the
//     session, even when the date, the git branch or AGENTS.md change on disk.
//   - Persona and session policies (superpowers, learning, caveman, ponytail)
//     are captured once, at the session's first provider build. Later switches
//     reach the model only as <system-update> notices (system_updates.go), whose
//     baseline is seeded on the same turn, so the content is never sent twice.
//   - Auto-activated skills never enter the system prompt: their instructions are
//     delivered once as a <system-update> notice at turn start and stay in the
//     history (autoSkillNotices).
//   - A compaction rebuilds the history anyway: the frozen state is dropped there
//     (invalidateSessionSystemPrompt) together with the frozen memory block.
//
// The state is mirrored to the database (system_prompt_store.go): after a
// restart the session's first turn loads the same bytes instead of rebuilding
// them, so the provider cache survives restarts too.

// maxFrozenPromptSessions bounds the per-session caches. A wholesale reset only
// costs each live session one rebuild.
const maxFrozenPromptSessions = 512

// sessionPromptStart is the persona and policy text a session started with.
type sessionPromptStart struct {
	persona  string
	policies []string
	// overrideSig records the session overrides that feed the prompt but have
	// no notice of their own (AG-UI profile Prompt and SystemPrompt). An
	// explicit profile change re-captures. A persona switch does not: it is
	// announced by a notice.
	overrideSig string
}

var frozenPrompts = struct {
	sync.Mutex
	start   map[string]sessionPromptStart
	prompts map[string]map[string]string // sessionID -> build key -> prompt
	// stored is the build key last persisted per sessionID+"\x00"+agent, so
	// switching back to a prompt still in memory also updates the stored row
	// (the database keeps one prompt per session and agent).
	stored map[string]string
}{
	start:   make(map[string]sessionPromptStart),
	prompts: make(map[string]map[string]string),
	stored:  make(map[string]string),
}

func sessionOverrideSig(ctx context.Context) string {
	ov := sessionLLMOverridesForContext(ctx)
	return ov.Prompt + "\x00" + ov.SystemPrompt
}

// sessionStartPromptInputs returns the persona content and policy instructions
// to build the session's system prompt with: the ones captured on the session's
// first build, or the current ones when nothing was captured yet (which are
// then captured). Runs without a session, and voice runs, are never captured.
func sessionStartPromptInputs(ctx context.Context, personaContent string) (string, []string) {
	sessionID := sessionIDFromContext(ctx)
	if sessionID == "" || isVoiceRun(ctx, sessionID) {
		return personaContent, sessionPolicyInstructions(ctx)
	}
	sig := sessionOverrideSig(ctx)

	frozenPrompts.Lock()
	st, ok := frozenPrompts.start[sessionID]
	frozenPrompts.Unlock()
	if ok && st.overrideSig == sig {
		return st.persona, st.policies
	}
	// Memory miss after a restart: the captured inputs are in the database.
	persisted := false
	if !ok {
		if loaded, found := loadStartInputs(ctx, sessionID); found && loaded.overrideSig == sig {
			st, persisted = loaded, true
		}
	}
	if !persisted {
		st = sessionPromptStart{persona: personaContent, policies: sessionPolicyInstructions(ctx), overrideSig: sig}
	}

	frozenPrompts.Lock()
	if cur, ok := frozenPrompts.start[sessionID]; ok && cur.overrideSig == sig {
		frozenPrompts.Unlock()
		return cur.persona, cur.policies // a concurrent capture won
	}
	if len(frozenPrompts.start) >= maxFrozenPromptSessions {
		frozenPrompts.start = make(map[string]sessionPromptStart)
	}
	frozenPrompts.start[sessionID] = st
	frozenPrompts.Unlock()
	if !persisted {
		saveStartInputs(ctx, sessionID, st)
	}
	return st.persona, st.policies
}

// systemPromptKey identifies one system prompt build of a session.
func systemPromptKey(ctx context.Context, agentName config.AgentName, modelProvider models.ModelProvider, modelAPIID string, agentTools []tools.BaseTool, activeSkillInstructions []string, personaContent string) string {
	h := sha256.New()
	write := func(s string) {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	write(string(agentName))
	write(string(modelProvider))
	write(modelAPIID)
	write(strings.Join(promptToolNames(agentTools), ","))
	write(strings.TrimSpace(sessionLLMOverridesForContext(ctx).SystemPrompt))
	write(personaContent)
	for _, s := range activeSkillInstructions {
		write(s)
	}
	if globalNonInteractive {
		write("non-interactive")
	}
	// The prompt is persisted across restarts: a new binary may render the
	// same inputs differently, so it gets its own key.
	write(version.Version)
	return hex.EncodeToString(h.Sum(nil))
}

// frozenSystemPrompt returns the session's system prompt for key, building it
// with build on first use. Requests without a session and voice runs are never
// frozen (a voice run skips the memory block, which must not be frozen empty).
//
// On a memory miss the prompt persisted for (session, agent) is used when it
// was built for the same key; otherwise the prompt is built and persisted,
// replacing the row of the previous key.
func frozenSystemPrompt(ctx context.Context, agentName config.AgentName, key string, build func() string) string {
	sessionID := sessionIDFromContext(ctx)
	if sessionID == "" || isVoiceRun(ctx, sessionID) {
		return build()
	}
	storedID := sessionID + "\x00" + string(agentName)
	frozenPrompts.Lock()
	if p, ok := frozenPrompts.prompts[sessionID][key]; ok {
		restore := frozenPrompts.stored[storedID] != key
		if restore {
			frozenPrompts.stored[storedID] = key
		}
		frozenPrompts.Unlock()
		if restore {
			saveFrozenPrompt(ctx, sessionID, string(agentName), key, p)
		}
		return p
	}
	frozenPrompts.Unlock()

	built, persisted := loadFrozenPrompt(ctx, sessionID, string(agentName), key)
	if !persisted {
		built = build()
	}

	frozenPrompts.Lock()
	if p, ok := frozenPrompts.prompts[sessionID][key]; ok {
		frozenPrompts.Unlock()
		return p // a concurrent build won; keep the first bytes
	}
	if len(frozenPrompts.prompts) >= maxFrozenPromptSessions {
		frozenPrompts.prompts = make(map[string]map[string]string)
	}
	byKey := frozenPrompts.prompts[sessionID]
	if byKey == nil {
		byKey = make(map[string]string)
		frozenPrompts.prompts[sessionID] = byKey
	}
	byKey[key] = built
	if len(frozenPrompts.stored) >= maxFrozenPromptSessions {
		frozenPrompts.stored = make(map[string]string)
	}
	frozenPrompts.stored[storedID] = key
	frozenPrompts.Unlock()
	if !persisted {
		saveFrozenPrompt(ctx, sessionID, string(agentName), key, built)
	}
	return built
}

// invalidateSessionSystemPrompt drops the frozen prompt and the captured
// persona/policies, so the session's next turn rebuilds them from the current
// state. Called after a compaction and on session deletion.
func invalidateSessionSystemPrompt(sessionID string) {
	frozenPrompts.Lock()
	delete(frozenPrompts.start, sessionID)
	delete(frozenPrompts.prompts, sessionID)
	for k := range frozenPrompts.stored {
		if strings.HasPrefix(k, sessionID+"\x00") {
			delete(frozenPrompts.stored, k)
		}
	}
	frozenPrompts.Unlock()
	clearPersistedSystemPrompt(sessionID)
}

// autoSkillNoticePrefix starts the notice line that names an auto-activated
// skill. It is also how a delivered skill is recognised in the history.
const autoSkillNoticePrefix = "Auto-activated skill: "

// autoSkillNotices returns one notice per skill the user prompt auto-activates
// that has not been delivered since the last compaction boundary. The notices go
// into the turn-start <system-update>, so the instructions stay in the history
// for the rest of the session and the system prompt never changes.
func (a *agent) autoSkillNotices(ctx context.Context, sessionID, userPrompt string, history []message.Message) []string {
	if a.contextManager == nil || isCleanModeContext(ctx) {
		return nil
	}
	matches := a.contextManager.ShouldActivate(userPrompt)
	if len(matches) == 0 {
		return nil
	}
	delivered := deliveredAutoSkills(history)
	var notices []string
	for _, name := range matches {
		if _, done := delivered[name]; done {
			continue
		}
		instructions, err := a.contextManager.ActivateSkill(name)
		if err != nil {
			logging.Warn("auto-activate skill failed", "skill", name, "error", err)
			continue
		}
		body := strings.TrimSpace(instructions)
		if body == "" {
			continue
		}
		delivered[name] = struct{}{}
		notices = append(notices, autoSkillNoticePrefix+name+
			"\nIts description matches this request. Follow these instructions for the work it covers:\n"+body)
		// Published here: this is where the skill takes effect on a run, and
		// the only point that knows which session it affects.
		extevents.SkillActivated(sessionID, name, string(a.agentName), skills.SourceAuto)
		skills.RecordActivation(ctx, currentSkillUsageRecorder(), sessionID, name, skills.SourceAuto)
	}
	return notices
}

// deliveredAutoSkills lists the skills already delivered by a notice in history.
func deliveredAutoSkills(history []message.Message) map[string]struct{} {
	out := map[string]struct{}{}
	for i := range history {
		if !history[i].IsSystemUpdate() {
			continue
		}
		for _, line := range strings.Split(history[i].Content().Text, "\n") {
			if name, ok := strings.CutPrefix(line, autoSkillNoticePrefix); ok {
				if name = strings.TrimSpace(name); name != "" {
					out[name] = struct{}{}
				}
			}
		}
	}
	return out
}
