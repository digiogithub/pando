package prompt

import (
	"context"
	"fmt"
	"strings"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/logging"
)

// Compact profile prompt.
//
// Small and local models (config.CompactProfileActive: context window <= 32K
// in "auto" mode, or compactProfile = "on") get a short system prompt: a
// compact identity/rules section, the environment, a size-capped project
// context, the skills index and the learned self-improvement rules. The
// workflow, conventions, capability and provider sections are left out; the
// provider wrapper (provider/compact_profile.go) sends only the matching core
// tools.

const (
	// compactContextFileMaxChars caps each project context file.
	compactContextFileMaxChars = 4000
	// compactContextTotalMaxChars caps all project context files together.
	compactContextTotalMaxChars = 8000
	// compactSkillsMaxChars caps the skills index.
	compactSkillsMaxChars = 3000
)

// WithCompactProfile forces the compact profile on or off for this build. Without
// it BuildPrompt resolves the profile from the configuration and the model.
func WithCompactProfile(enabled bool) BuildOption {
	return func(o *buildOptions) {
		o.compact = &enabled
	}
}

// resolveCompactProfile decides whether the build uses the compact profile:
// the explicit option, else config.CompactProfileActive for the registered
// model matching provider and API model id.
func resolveCompactProfile(agentName config.AgentName, provider models.ModelProvider, apiModel string, explicit *bool) bool {
	if explicit != nil {
		return *explicit
	}
	if isUtilityAgent(string(agentName)) {
		return false
	}
	model, ok := lookupModel(provider, apiModel)
	if !ok {
		return false
	}
	return config.CompactProfileActive(agentName, model)
}

// lookupModel finds a registered model by provider and API model id. Accounts
// of the same provider serving the same model share its limits, so the first
// match is good enough for the profile decision.
func lookupModel(provider models.ModelProvider, apiModel string) (models.Model, bool) {
	if apiModel == "" {
		return models.Model{}, false
	}
	for _, m := range models.SupportedModels() {
		if m.Provider == provider && m.APIModel == apiModel {
			return m, true
		}
	}
	return models.Model{}, false
}

// compactToolNames keeps the core tools of names.
func compactToolNames(names []string) []string {
	core := make(map[string]bool)
	for _, n := range config.CompactProfileCoreTools() {
		core[n] = true
	}
	var out []string
	for _, n := range names {
		if core[strings.ToLower(strings.TrimSpace(n))] {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return names // custom tool set: same rule as the provider wrapper
	}
	return out
}

// buildCompact composes the compact-profile prompt.
func (b *PromptBuilder) buildCompact(ctx context.Context) string {
	var sections []PromptSection
	for _, name := range []string{"compact/core", "base/environment"} {
		if s := b.renderSection(ctx, name); s.Content != "" {
			sections = append(sections, s)
		}
	}

	// Project context and skills, size-capped, rendered with the shared
	// templates on a trimmed copy of the data.
	full := b.data
	trimmed := *full
	trimmed.ContextFiles = capContextFiles(full.ContextFiles)
	trimmed.SkillsMetadata = truncateWithNote(full.SkillsMetadata, compactSkillsMaxChars)
	b.data = &trimmed
	if s := b.renderSection(ctx, "context/project"); s.Content != "" {
		sections = append(sections, s)
	}
	if b.data.HasSkills {
		if s := b.renderSection(ctx, "context/skills"); s.Content != "" {
			sections = append(sections, s)
		}
	}
	b.data = full

	if sec, ok := b.learnedSkillsSection(ctx); ok {
		sections = append(sections, sec)
	}
	return b.finish(ctx, sections)
}

func capContextFiles(files []ContextFile) []ContextFile {
	if len(files) == 0 {
		return files
	}
	out := make([]ContextFile, 0, len(files))
	budget := compactContextTotalMaxChars
	for _, f := range files {
		if budget <= 0 {
			break
		}
		limit := min(compactContextFileMaxChars, budget)
		content := truncateWithNote(f.Content, limit)
		budget -= len(content)
		out = append(out, ContextFile{Path: f.Path, Content: content})
	}
	return out
}

func truncateWithNote(text string, maxChars int) string {
	if len(text) <= maxChars {
		return text
	}
	cut := maxChars
	// Do not split a UTF-8 sequence.
	for cut > 0 && cut < len(text) && text[cut]&0xC0 == 0x80 {
		cut--
	}
	return strings.TrimRight(text[:cut], " \n") + "\n[... truncated for the compact profile; read the file for the rest]"
}

// learnedSkillsSection renders the evaluator's learned optimization rules for
// the session, if any.
func (b *PromptBuilder) learnedSkillsSection(ctx context.Context) (PromptSection, bool) {
	if b.evaluator == nil {
		return PromptSection{}, false
	}
	// Prefer the evaluator's pattern-based classifier (Phase 1); fall back to
	// the built-in keyword classifier (Phase 0) when the evaluator is unavailable.
	// The task type is classified once per session from its first user
	// request (see sessionTaskType) so the injected rules cannot move.
	sessionID, _ := ctx.Value(SessionIDKey).(string)
	taskType := sessionTaskType(sessionID, b.data.UserRequest, func(text string) string {
		t := b.evaluator.ClassifyTask(text)
		if t == "" {
			t = classifyTaskType(text)
		}
		return t
	})
	learnedSkills, err := b.evaluator.SessionSkills(ctx, sessionID, taskType)
	if err != nil {
		logging.Debug("Self-improvement learned skills unavailable", "agent", b.agentName, "error", err)
		return PromptSection{}, false
	}
	if len(learnedSkills) == 0 {
		return PromptSection{}, false
	}
	var skillsText strings.Builder
	skillsText.WriteString("## Learned Optimization Rules\n")
	for _, sk := range learnedSkills {
		fmt.Fprintf(&skillsText, "- %s\n", sk.Content)
	}
	logging.Debug("Self-improvement learned skills injected", "count", len(learnedSkills), "task_type", taskType, "agent", b.agentName)
	return PromptSection{Name: "evaluator/learned_skills", Content: skillsText.String()}, true
}
