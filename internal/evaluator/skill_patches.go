package evaluator

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strings"

	"github.com/digiogithub/pando/internal/skills"
)

// activePatchableSkills returns the SKILL.md skills activated in the session
// that a proposal may target (owned, not locked, not catalog-installed), with
// their SKILL.md paths. It never errors: no workdir, no database or no
// activations simply mean no skills.
func (s *EvaluatorService) activePatchableSkills(ctx context.Context, sessionID string) []JudgeSkillRef {
	if s == nil || s.db == nil || sessionID == "" {
		return nil
	}
	wd := s.workDir()
	if wd == "" {
		return nil
	}
	acts, err := s.db.ListSkillActivationsBySession(ctx, sessionID)
	if err != nil || len(acts) == 0 {
		return nil
	}
	active := make(map[string]bool, len(acts))
	for _, a := range acts {
		active[a.SkillName] = true
	}
	discovered, err := skills.DiscoverSkills(skills.DiscoveryPaths(wd))
	if err != nil {
		return nil
	}
	pm := skills.NewProposalManager(wd, "")
	var refs []JudgeSkillRef
	for _, sk := range discovered {
		if !active[sk.Metadata.Name] {
			continue
		}
		if _, err := pm.Classify(sk.SourcePath); err != nil {
			continue
		}
		refs = append(refs, JudgeSkillRef{Name: sk.Metadata.Name, Path: sk.SourcePath})
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Name < refs[j].Name })
	return refs
}

// proposeSkillPatch turns the judge's skill_patch into a pending, reviewable
// proposal. It returns false (and no error) when the patch is unusable so the
// caller can fall back to new_skill: unknown or non-patchable skill, an
// old_string that does not match exactly once, or an identical proposal that
// already exists. A proposal never changes the skill by itself.
func (s *EvaluatorService) proposeSkillPatch(ctx context.Context, out *JudgeOutput, sessionID, model string) bool {
	p := out.SkillPatch
	if p == nil || strings.TrimSpace(p.Skill) == "" || strings.TrimSpace(p.NewString) == "" {
		return false
	}
	var path string
	for _, ref := range s.activePatchableSkills(ctx, sessionID) {
		if ref.Name == p.Skill {
			path = ref.Path
			break
		}
	}
	if path == "" {
		slog.Debug("evaluator: skill patch dropped, skill not active or not patchable", "skill", p.Skill)
		return false
	}
	prop, err := skills.NewProposalManager(s.workDir(), "").Propose(skills.PatchRequest{
		Skill: p.Skill, SkillPath: path, OldString: p.OldString, NewString: p.NewString,
		Rationale: p.Rationale, Origin: skills.OriginJudge, SourceSession: sessionID,
		Model: model, Confidence: out.Confidence,
	})
	if err != nil {
		if errors.Is(err, skills.ErrRejectedBefore) {
			slog.Debug("evaluator: skill patch already rejected", "skill", p.Skill)
		} else {
			slog.Debug("evaluator: skill patch dropped", "skill", p.Skill, "err", err)
		}
		return false
	}
	slog.Info("evaluator: skill patch proposed for review", "id", prop.ID, "skill", prop.Skill, "confidence", out.Confidence)
	return true
}
