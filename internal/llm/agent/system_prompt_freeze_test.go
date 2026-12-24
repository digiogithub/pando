package agent

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/caveman"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/prompt"
	"github.com/digiogithub/pando/internal/mesnada/persona"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/skills"
)

// resetFrozenSystemPrompts isolates a test from session prompts frozen by
// other tests that reuse a session id.
func resetFrozenSystemPrompts(t *testing.T) {
	t.Helper()
	frozenPrompts.Lock()
	prevStart, prevPrompts, prevStored := frozenPrompts.start, frozenPrompts.prompts, frozenPrompts.stored
	frozenPrompts.start = make(map[string]sessionPromptStart)
	frozenPrompts.prompts = make(map[string]map[string]string)
	frozenPrompts.stored = make(map[string]string)
	frozenPrompts.Unlock()
	t.Cleanup(func() {
		frozenPrompts.Lock()
		frozenPrompts.start, frozenPrompts.prompts, frozenPrompts.stored = prevStart, prevPrompts, prevStored
		frozenPrompts.Unlock()
	})
}

const (
	freezeSkillBody   = "SKILL-BODY-MARKER: run the migration dry-run first."
	freezePersonaBody = "PERSONA-BODY-MARKER: review like a strict maintainer."
)

// freezeEnv is a coder agent with one auto-activating skill, a persona
// manager, a memory injector and an AGENTS.md, driven turn by turn through the
// same steps processGeneration takes before a request: turn-start notices
// (with auto-skill notices) persisted into history, then the provider's system
// prompt built from the session-start persona/policies.
type freezeEnv struct {
	t       *testing.T
	a       *agent
	sid     string
	wd      string
	history []message.Message
}

func newFreezeEnv(t *testing.T, sid string) *freezeEnv {
	t.Helper()
	installCountingMemoryInjector(t) // also resets the frozen prompts
	wd := t.TempDir()
	prevCfg := config.Get()
	config.SetForTests(&config.Config{WorkingDir: wd, ContextPaths: []string{"AGENTS.md"}})
	t.Cleanup(func() { config.SetForTests(prevCfg) })
	if err := os.WriteFile(filepath.Join(wd, "AGENTS.md"), []byte("AGENTS-V1 rules"), 0o644); err != nil {
		t.Fatal(err)
	}

	skillDir := filepath.Join(t.TempDir(), "migrations")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	skillMD := "---\nname: migrations\ndescription: Database migrations\nwhen-to-use: database migration\n---\n" + freezeSkillBody + "\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skillMD), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr := skills.NewSkillManager(5)
	if err := mgr.LoadAll([]string{skillDir}); err != nil {
		t.Fatal(err)
	}

	pdir := t.TempDir()
	if err := os.WriteFile(filepath.Join(pdir, "reviewer.md"), []byte(freezePersonaBody), 0o644); err != nil {
		t.Fatal(err)
	}
	pm, err := persona.NewManager(pdir)
	if err != nil {
		t.Fatal(err)
	}
	prevPM := GetPersonaManager()
	SetPersonaManager(pm)
	t.Cleanup(func() { SetPersonaManager(prevPM) })

	t.Cleanup(func() {
		sysUpdates.forget(sid)
		cavemanModes.Delete(sid)
		SetSessionLLMOverrides(sid, SessionLLMOverrides{})
	})
	return &freezeEnv{
		t:   t,
		sid: sid,
		wd:  wd,
		a: &agent{
			agentName:      config.AgentCoder,
			skillManager:   mgr,
			contextManager: skills.NewContextManager(mgr, 100000),
		},
	}
}

// turn returns the system prompt of the turn and the notices persisted for it.
func (e *freezeEnv) turn(userPrompt, personaContent string) (string, []string) {
	e.t.Helper()
	ctx := sessionPromptCtx(e.sid, userPrompt)
	notices := e.a.collectSystemUpdates(ctx, e.sid, runUpdateContext{}, true,
		e.a.autoSkillNotices(ctx, e.sid, userPrompt, e.history)...)
	if len(notices) > 0 {
		e.history = append(e.history, message.Message{
			Role:  message.User,
			Parts: []message.ContentPart{message.TextContent{Text: FormatSystemUpdate(notices)}},
		})
	}
	e.history = append(e.history, message.Message{
		Role:  message.User,
		Parts: []message.ContentPart{message.TextContent{Text: userPrompt}},
	})
	persona, policies := sessionStartPromptInputs(ctx, personaContent)
	sys := buildSystemMessage(ctx, config.AgentCoder, models.ProviderAnthropic, "claude-sonnet-4-6",
		nil, e.a.skillManager, policies, persona)
	return sys, notices
}

func joined(notices []string) string { return strings.Join(notices, "\n---\n") }

// TestSystemPromptFrozenAcrossTurnsWithSkillsModesAndPersona: three turns of
// one session with skill auto-activation, a mode toggle, a persona switch and
// an AGENTS.md edit keep the system prompt byte-identical; each change reaches
// the model once, as a notice.
func TestSystemPromptFrozenAcrossTurnsWithSkillsModesAndPersona(t *testing.T) {
	e := newFreezeEnv(t, "freeze-s1")

	sys1, n1 := e.turn("please write a database migration for users", "")
	if !strings.Contains(joined(n1), autoSkillNoticePrefix+"migrations") || !strings.Contains(joined(n1), freezeSkillBody) {
		t.Fatalf("turn 1 must deliver the auto-activated skill as a notice, got %q", n1)
	}

	// Turn 2: same skill matches again, caveman switched on.
	SetCavemanMode(e.sid, caveman.ModeFull)
	sys2, n2 := e.turn("another database migration for orders", "")
	if strings.Contains(joined(n2), freezeSkillBody) {
		t.Fatalf("a skill already delivered in this session must not be re-sent: %q", n2)
	}
	if !strings.Contains(joined(n2), "Now active: caveman (full)") {
		t.Fatalf("mode toggle must produce a notice, got %q", n2)
	}

	// Turn 3: persona switched, AGENTS.md edited.
	SetSessionLLMOverrides(e.sid, SessionLLMOverrides{Persona: "reviewer", PersonaScoped: true})
	if err := os.WriteFile(filepath.Join(e.wd, "AGENTS.md"), []byte("AGENTS-V2 rules"), 0o644); err != nil {
		t.Fatal(err)
	}
	sys3, n3 := e.turn("review the database migration", freezePersonaBody)
	if !strings.Contains(joined(n3), "Now active: persona reviewer") || !strings.Contains(joined(n3), freezePersonaBody) {
		t.Fatalf("persona switch must produce a notice carrying its instructions, got %q", n3)
	}
	if !strings.Contains(joined(n3), "AGENTS-V2 rules") {
		t.Fatalf("AGENTS.md edit must produce a notice, got %q", n3)
	}

	if sys1 != sys2 || sys2 != sys3 {
		t.Fatalf("system prompt changed between turns:\n--- 1\n%s\n--- 2\n%s\n--- 3\n%s", sys1, sys2, sys3)
	}
	for _, marker := range []string{freezeSkillBody, freezePersonaBody, "Output brevity mode", "AGENTS-V2"} {
		if strings.Contains(sys1, marker) {
			t.Errorf("system prompt must not carry %q (it travels as a notice)", marker)
		}
	}
	if !strings.Contains(sys1, "AGENTS-V1 rules") {
		t.Error("the session-start AGENTS.md content belongs in the frozen prompt")
	}
	if !strings.HasSuffix(sys1, "<memories>build 1</memories>") {
		t.Errorf("memories must come after the static prompt: %q", sys1[max(0, len(sys1)-80):])
	}
}

// TestSessionStartStateIsInPromptNotNotice: a session that starts with a mode
// and a persona gets them once, in the system prompt, and no notice for them.
func TestSessionStartStateIsInPromptNotNotice(t *testing.T) {
	e := newFreezeEnv(t, "freeze-s2")
	SetCavemanMode(e.sid, caveman.ModeFull)
	SetSessionLLMOverrides(e.sid, SessionLLMOverrides{Persona: "reviewer", PersonaScoped: true})

	sys, notices := e.turn("hello", freezePersonaBody)
	if len(notices) != 0 {
		t.Fatalf("start-of-session state must not also be sent as a notice: %q", notices)
	}
	if c := strings.Count(sys, "Output brevity mode"); c != 1 {
		t.Errorf("caveman instructions appear %d times in the prompt, want 1", c)
	}
	if c := strings.Count(sys, freezePersonaBody); c != 1 {
		t.Errorf("persona instructions appear %d times in the prompt, want 1", c)
	}

	// Switching caveman off is a notice; the prompt keeps its bytes.
	SetCavemanMode(e.sid, caveman.ModeOff)
	sys2, n2 := e.turn("next", freezePersonaBody)
	if sys2 != sys {
		t.Fatal("mode switch-off must not change the system prompt")
	}
	if !strings.Contains(joined(n2), "no longer in caveman (full)") {
		t.Fatalf("switch-off must produce a notice, got %q", n2)
	}

	// After a compaction the prompt is rebuilt from the current state.
	invalidateSessionSystemPrompt(e.sid)
	invalidateSessionMemoryBlock(e.sid)
	sys3, _ := e.turn("after compaction", freezePersonaBody)
	if strings.Contains(sys3, "Output brevity mode") {
		t.Error("a rebuild after compaction must reflect the current modes")
	}
}

// TestAutoSkillRedeliveredAfterCompactionBoundary: delivery is tracked from
// the history after the summary boundary, so a compacted session gets the skill
// again on its next match.
func TestAutoSkillRedeliveredAfterCompactionBoundary(t *testing.T) {
	e := newFreezeEnv(t, "freeze-s3")
	ctx := sessionPromptCtx(e.sid, "database migration")
	first := e.a.autoSkillNotices(ctx, e.sid, "database migration", nil)
	if len(first) != 1 {
		t.Fatalf("want one notice, got %q", first)
	}
	hist := []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: FormatSystemUpdate(first)}}}}
	if again := e.a.autoSkillNotices(ctx, e.sid, "database migration", hist); len(again) != 0 {
		t.Fatalf("delivered skill re-sent: %q", again)
	}
	if after := e.a.autoSkillNotices(ctx, e.sid, "database migration", nil); len(after) != 1 {
		t.Fatalf("skill must be re-delivered once the notice is behind the boundary, got %q", after)
	}
}

func TestSystemPromptKeyChangesWithModel(t *testing.T) {
	resetFrozenSystemPrompts(t)
	installCountingMemoryInjector(t)
	prevCfg := config.Get()
	config.SetForTests(&config.Config{WorkingDir: t.TempDir()})
	t.Cleanup(func() { config.SetForTests(prevCfg) })

	ctx := context.WithValue(context.Background(), prompt.SessionIDKey, "freeze-s4")
	a := buildSystemMessage(ctx, config.AgentCoder, models.ProviderAnthropic, "claude-sonnet-4-6", nil, nil, nil, "")
	b := buildSystemMessage(ctx, config.AgentCoder, models.ProviderOpenAI, "gpt-5.4", nil, nil, nil, "")
	if a == b {
		t.Fatal("a model switch must select its own prompt")
	}
	if again := buildSystemMessage(ctx, config.AgentCoder, models.ProviderAnthropic, "claude-sonnet-4-6", nil, nil, nil, ""); again != a {
		t.Fatal("switching back must reuse the frozen bytes")
	}
}

func TestNonInteractiveInstructionsAvoidShouting(t *testing.T) {
	if w := regexp.MustCompile(`\b(MUST|NEVER|NOT|NO|DESTRUCTIVE)\b`).FindString(nonInteractiveInstructions); w != "" {
		t.Fatalf("non-interactive instructions still use all-caps %q", w)
	}
	for _, want := range []string{"Nobody is present", "state them in the output", "do not do it", "short summary"} {
		if !strings.Contains(nonInteractiveInstructions, want) {
			t.Errorf("missing %q", want)
		}
	}
}
