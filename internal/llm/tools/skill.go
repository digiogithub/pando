package tools

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	// SkillToolName is the model-facing tool that loads a skill's instructions.
	SkillToolName = "skill"

	// SkillSourceTool is the activation source recorded for tool loads.
	SkillSourceTool = "tool"

	skillToolMaxBytes = 64 * 1024

	skillToolDescription = `Load a skill's full instructions (SKILL.md) before doing a task its description covers.

Skills are listed with a short description in the system prompt. Call this tool with
the skill name to read the complete instructions and follow them. Pass "resource" to
read a supporting file that lives inside the skill's directory (relative path, e.g.
"references/api.md") when the instructions refer to one.`
)

// SkillLoader is the subset of the skill manager the skill tool needs. It is an
// interface so that this package does not depend on internal/skills.
type SkillLoader interface {
	// Exists reports whether a skill with this name was discovered.
	Exists(name string) bool
	// ModelInvocable reports whether the model may load the skill itself.
	ModelInvocable(name string) bool
	// ModelInvocableNames lists the skills the model may load, sorted.
	ModelInvocableNames() []string
	GetInstructions(name string) (string, error)
	GetResource(name, path string) ([]byte, error)
}

// SkillResourceLister is optionally implemented by a SkillLoader so the skill
// tool can tell the model where the skill lives and which files it bundles.
type SkillResourceLister interface {
	BaseDir(name string) string
	// ListResources returns at most max relative paths and how many more exist.
	ListResources(name string, max int) ([]string, int)
}

const skillToolMaxResources = 50

// SkillUsageRecorder persists skill activations. Implementations must be safe
// for concurrent use and must never fail the tool call.
type SkillUsageRecorder interface {
	RecordActivation(ctx context.Context, sessionID, skillName, source string)
}

// SkillParams are the skill tool arguments.
type SkillParams struct {
	Name     string `json:"name"`
	Resource string `json:"resource,omitempty"`
}

type skillTool struct {
	loader   SkillLoader
	recorder SkillUsageRecorder
}

// NewSkillTool returns the tool that lets the model load a skill by name. The
// recorder may be nil.
func NewSkillTool(loader SkillLoader, recorder SkillUsageRecorder) BaseTool {
	return &skillTool{loader: loader, recorder: recorder}
}

func (t *skillTool) Info() ToolInfo {
	return ToolInfo{
		Name:        SkillToolName,
		Description: skillToolDescription,
		Parameters: map[string]any{
			"name": map[string]any{
				"type":        "string",
				"description": "Name of the skill to load, as listed under Available Skills",
			},
			"resource": map[string]any{
				"type":        "string",
				"description": "Optional relative path of a file inside the skill directory to read instead of SKILL.md",
			},
		},
		Required: []string{"name"},
	}
}

func (t *skillTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	var params SkillParams
	if err := DecodeToolInput(call.Input, &params); err != nil {
		return NewTextErrorResponse(fmt.Sprintf("error parsing parameters: %s", err)), nil
	}
	name := strings.TrimSpace(params.Name)
	if name == "" {
		return NewTextErrorResponse("name is required"), nil
	}
	if t.loader == nil || !t.loader.Exists(name) {
		return NewTextErrorResponse(skillNotFoundMessage(t.loader, name)), nil
	}
	if !t.loader.ModelInvocable(name) {
		return NewTextErrorResponse(fmt.Sprintf("skill %q cannot be loaded by the model (disable-model-invocation); ask the user to invoke it", name)), nil
	}

	var content string
	footer := ""
	if res := strings.TrimSpace(params.Resource); res != "" {
		data, err := t.loader.GetResource(name, res)
		if err != nil {
			return NewTextErrorResponse(fmt.Sprintf("cannot read resource %q of skill %q: %s", res, name, err)), nil
		}
		content = string(data)
	} else {
		body, err := t.loader.GetInstructions(name)
		if err != nil {
			return NewTextErrorResponse(fmt.Sprintf("cannot load skill %q: %s", name, err)), nil
		}
		content = body
		footer = skillResourceFooter(t.loader, name)
	}

	if t.recorder != nil {
		sessionID, _ := GetContextValues(ctx)
		t.recorder.RecordActivation(ctx, sessionID, name, SkillSourceTool)
	}
	return NewTextResponse(truncateSkillContent(content) + footer), nil
}

func truncateSkillContent(s string) string {
	if len(s) <= skillToolMaxBytes {
		return s
	}
	cut := skillToolMaxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + fmt.Sprintf("\n\n[truncated: %d of %d bytes shown; load a resource file for the rest]", cut, len(s))
}

func skillNotFoundMessage(loader SkillLoader, name string) string {
	if loader == nil {
		return fmt.Sprintf("skill %q not found (no skills available)", name)
	}
	names := loader.ModelInvocableNames()
	type scored struct {
		name  string
		score int
	}
	lower := strings.ToLower(name)
	var close []scored
	for _, n := range names {
		ln := strings.ToLower(n)
		switch {
		case strings.Contains(ln, lower) || strings.Contains(lower, ln):
			close = append(close, scored{n, 0})
		default:
			if d := levenshtein(ln, lower); d <= 3 {
				close = append(close, scored{n, d})
			}
		}
	}
	sort.SliceStable(close, func(i, j int) bool { return close[i].score < close[j].score })
	if len(close) > 5 {
		close = close[:5]
	}
	if len(close) > 0 {
		out := make([]string, len(close))
		for i, c := range close {
			out[i] = c.name
		}
		return fmt.Sprintf("skill %q not found; did you mean: %s", name, strings.Join(out, ", "))
	}
	if len(names) > 20 {
		names = names[:20]
	}
	return fmt.Sprintf("skill %q not found; available: %s", name, strings.Join(names, ", "))
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur := make([]int, len(rb)+1)
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = minInt3(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(rb)]
}

func minInt3(a, b, c int) int {
	m := a
	if b < m {
		m = b
	}
	if c < m {
		m = c
	}
	return m
}

// skillResourceFooter names the skill's base directory and bundled files so
// the model can read referenced scripts and assets.
func skillResourceFooter(loader SkillLoader, name string) string {
	l, ok := loader.(SkillResourceLister)
	if !ok {
		return ""
	}
	dir := l.BaseDir(name)
	if dir == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n---\nSkill base directory: " + dir + "\n")
	files, more := l.ListResources(name, skillToolMaxResources)
	if len(files) == 0 {
		b.WriteString("Resource files: none\n")
		return b.String()
	}
	b.WriteString("Resource files (relative to the base directory; read one with the `resource` parameter or the read tool):\n")
	for _, f := range files {
		b.WriteString("- " + f + "\n")
	}
	if more > 0 {
		fmt.Fprintf(&b, "... and %d more\n", more)
	}
	return b.String()
}
