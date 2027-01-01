package agent

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/skills"
)

// skillUsageRecorder holds the process-wide recorder of skill activations. It
// is read at call time so agents built before it was set still record.
var skillUsageRecorder atomic.Pointer[skills.UsageRecorder]

// SetSkillUsageRecorder wires the persistence of skill activations (auto and
// tool). Passing nil disables recording.
func SetSkillUsageRecorder(r skills.UsageRecorder) {
	if r == nil {
		skillUsageRecorder.Store(nil)
		return
	}
	skillUsageRecorder.Store(&r)
}

func currentSkillUsageRecorder() skills.UsageRecorder {
	if p := skillUsageRecorder.Load(); p != nil {
		return *p
	}
	return nil
}

// lateSkillRecorder forwards to whatever recorder is current when called.
type lateSkillRecorder struct{}

func (lateSkillRecorder) RecordActivation(ctx context.Context, sessionID, skillName, source string) {
	skills.RecordActivation(ctx, currentSkillUsageRecorder(), sessionID, skillName, source)
}

// withSkillTool appends the model-facing skill tool once, at agent build time,
// when the agent uses skills and at least one model-invocable skill exists. The
// tool list therefore stays byte-stable for the lifetime of the agent (prompt
// cache friendly). The input slice is never modified.
func withSkillTool(agentName config.AgentName, agentTools []tools.BaseTool, manager *skills.SkillManager) []tools.BaseTool {
	if manager == nil || (agentName != config.AgentCoder && agentName != config.AgentTask) {
		return agentTools
	}
	if len(manager.ModelInvocableNames()) == 0 {
		return agentTools
	}
	for _, t := range agentTools {
		if t.Info().Name == tools.SkillToolName {
			return agentTools
		}
	}
	out := make([]tools.BaseTool, 0, len(agentTools)+1)
	out = append(out, agentTools...)
	return append(out, tools.NewSkillTool(manager, lateSkillRecorder{}))
}

// withSkillTools adds the agent's skill tools to a built tool set. They join
// after extension policy ran over it, so it runs over them here.
func withSkillTools(agentName config.AgentName, agentTools []tools.BaseTool, manager *skills.SkillManager) []tools.BaseTool {
	all := withSkillProposeTool(agentName, withSkillTool(agentName, agentTools, manager), manager)
	if len(all) == len(agentTools) {
		return agentTools
	}
	n := len(agentTools)
	return append(all[:n:n], ApplyExtensionPolicy(all[n:])...)
}

// skillProposer files skill_propose proposals in the project skills store.
type skillProposer struct {
	manager *skills.SkillManager
}

func (p skillProposer) ProposeSkill(_ context.Context, req tools.SkillProposeRequest) (string, string, error) {
	cfg := config.Get()
	if cfg == nil || cfg.WorkingDir == "" {
		return "", "", errors.New("no project directory")
	}
	pm := skills.NewProposalManager(cfg.WorkingDir, "")
	switch req.Kind {
	case "new_skill":
		prop, err := pm.ProposeNewSkill(skills.NewSkillRequest{
			Name: req.Name, Description: req.Description, WhenToUse: req.WhenToUse, Body: req.Body,
			Rationale: req.Rationale, Origin: skills.OriginAgent, SourceSession: req.SessionID,
		})
		if err != nil {
			return "", "", err
		}
		return prop.ID, prop.Diff, nil
	case "patch":
		path := ""
		if p.manager != nil {
			path = p.manager.SourcePath(req.Skill)
		}
		if path == "" {
			return "", "", fmt.Errorf("skill %q not found", req.Skill)
		}
		prop, err := pm.Propose(skills.PatchRequest{
			Skill: req.Skill, SkillPath: path, OldString: req.OldString, NewString: req.NewString,
			Rationale: req.Rationale, Origin: skills.OriginAgent, SourceSession: req.SessionID,
		})
		if err != nil {
			return "", "", err
		}
		return prop.ID, prop.Diff, nil
	}
	return "", "", fmt.Errorf("unknown kind %q", req.Kind)
}

// withSkillProposeTool appends skill_propose once, at agent build time, for
// the coder agent only (tool list stays byte-stable for prompt caching). The
// tool only writes pending proposals a human reviews.
func withSkillProposeTool(agentName config.AgentName, agentTools []tools.BaseTool, manager *skills.SkillManager) []tools.BaseTool {
	if agentName != config.AgentCoder {
		return agentTools
	}
	for _, t := range agentTools {
		if t.Info().Name == tools.SkillProposeToolName {
			return agentTools
		}
	}
	out := make([]tools.BaseTool, 0, len(agentTools)+1)
	out = append(out, agentTools...)
	return append(out, tools.NewSkillProposeTool(skillProposer{manager: manager}))
}

// ExternalSessionTools returns the session-bound tools an external surface
// (the MCP server) exposes once its clients are bound to Pando sessions:
// session_history and todo_write, the skill tool when model-invocable skills
// exist, and skill_propose (it only files proposals a human reviews).
func ExternalSessionTools(manager *skills.SkillManager) []tools.BaseTool {
	out := []tools.BaseTool{tools.NewSessionHistoryTool(), tools.NewTodoWriteTool()}
	if manager != nil && len(manager.ModelInvocableNames()) > 0 {
		out = append(out, tools.NewSkillTool(manager, lateSkillRecorder{}))
	}
	return append(out, tools.NewSkillProposeTool(skillProposer{manager: manager}))
}
