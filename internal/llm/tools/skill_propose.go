package tools

import (
	"context"
	"fmt"
	"strings"
)

const (
	// SkillProposeToolName is the model-facing tool that files a reviewable
	// skill proposal (new SKILL.md or a patch to an existing one).
	SkillProposeToolName = "skill_propose"

	skillProposeDescription = `File a reviewable proposal to capture a reusable workflow as a skill. Nothing is written into any skill: the proposal stays pending until the user reviews it (pando skills proposals|diff|apply|reject, /proposals).

Use it sparingly, only after a complex, multi-step workflow that is likely to recur in this project (or that the user asked you to remember as a procedure), never for one-off details of the current task:
- kind "new_skill": a new SKILL.md. Give a kebab-case name, a one-sentence description (what it does and when to use it), optional when_to_use trigger words (comma-separated), and the procedure as markdown in body (numbered steps, commands, pitfalls).
- kind "patch": improve an existing skill. Give skill, an exact old_string excerpt of its SKILL.md (empty to append) and new_string.
Write lessons, not logs: durable guidance, no dates, issue numbers, credentials or incident narration.`
)

// SkillProposeRequest is a skill proposal filed by the model.
type SkillProposeRequest struct {
	Kind        string `json:"kind"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	WhenToUse   string `json:"when_to_use,omitempty"`
	Body        string `json:"body,omitempty"`
	Skill       string `json:"skill,omitempty"`
	OldString   string `json:"old_string,omitempty"`
	NewString   string `json:"new_string,omitempty"`
	Rationale   string `json:"rationale,omitempty"`
	// SessionID is filled by the tool from the call context.
	SessionID string `json:"-"`
}

// SkillProposer writes pending skill proposals. It is an interface so this
// package does not depend on internal/skills.
type SkillProposer interface {
	// ProposeSkill stores a pending proposal and returns its id and diff.
	ProposeSkill(ctx context.Context, req SkillProposeRequest) (id, diff string, err error)
}

type skillProposeTool struct {
	proposer SkillProposer
}

// NewSkillProposeTool returns the skill_propose tool.
func NewSkillProposeTool(p SkillProposer) BaseTool {
	return &skillProposeTool{proposer: p}
}

func (t *skillProposeTool) Info() ToolInfo {
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	return ToolInfo{
		Name:        SkillProposeToolName,
		Description: skillProposeDescription,
		Parameters: map[string]any{
			"kind":        map[string]any{"type": "string", "enum": []string{"new_skill", "patch"}, "description": "new_skill or patch"},
			"name":        str("new_skill: kebab-case skill name (a-z, 0-9, -), at most 64 chars"),
			"description": str("new_skill: one sentence: what the skill does and when to use it"),
			"when_to_use": str("new_skill: optional comma-separated trigger phrases"),
			"body":        str("new_skill: the procedure in markdown (steps, commands, pitfalls)"),
			"skill":       str("patch: name of the existing skill"),
			"old_string":  str("patch: exact excerpt of the SKILL.md to replace; empty appends new_string"),
			"new_string":  str("patch: replacement text"),
			"rationale":   str("one sentence: why this helps future sessions"),
		},
		Required: []string{"kind", "rationale"},
	}
}

func (t *skillProposeTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	var req SkillProposeRequest
	if err := DecodeToolInput(call.Input, &req); err != nil {
		return NewTextErrorResponse(fmt.Sprintf("error parsing parameters: %s", err)), nil
	}
	req.Kind = strings.TrimSpace(req.Kind)
	switch req.Kind {
	case "new_skill":
		if strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.Description) == "" || strings.TrimSpace(req.Body) == "" {
			return NewTextErrorResponse("new_skill needs name, description and body"), nil
		}
	case "patch":
		if strings.TrimSpace(req.Skill) == "" || strings.TrimSpace(req.NewString) == "" {
			return NewTextErrorResponse("patch needs skill and new_string"), nil
		}
	default:
		return NewTextErrorResponse(`kind must be "new_skill" or "patch"`), nil
	}
	if t.proposer == nil {
		return NewTextErrorResponse("skill proposals are not available in this session"), nil
	}
	req.SessionID, _ = GetContextValues(ctx)
	id, _, err := t.proposer.ProposeSkill(ctx, req)
	if err != nil {
		return NewTextErrorResponse("proposal not filed: " + err.Error()), nil
	}
	return NewTextResponse(fmt.Sprintf("Proposal %s filed for review (pending). Nothing was changed; tell the user they can review it with /proposals or `pando skills diff %s`.", id, id)), nil
}
