package evaluator

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sort"
	"strings"
	"unicode/utf8"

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

const (
	// maxJudgeSkillBodyBytes caps the SKILL.md text shown to the judge per skill.
	maxJudgeSkillBodyBytes = 6 * 1024
	// maxJudgeSkillBodiesBytes caps the SKILL.md text shown to the judge in total;
	// skills past the cap are listed by name only.
	maxJudgeSkillBodiesBytes = 12 * 1024
)

// withSkillBodies loads the SKILL.md text of each ref (capped per skill and in
// total) so the judge can quote an exact old_string. Unreadable files keep an
// empty body.
func withSkillBodies(refs []JudgeSkillRef) []JudgeSkillRef {
	remaining := maxJudgeSkillBodiesBytes
	for i := range refs {
		if remaining <= 0 {
			break
		}
		raw, err := os.ReadFile(refs[i].Path)
		if err != nil {
			continue
		}
		body := string(raw)
		limit := maxJudgeSkillBodyBytes
		if remaining < limit {
			limit = remaining
		}
		if len(body) > limit {
			cut := limit
			for cut > 0 && !utf8.RuneStart(body[cut]) {
				cut--
			}
			body = body[:cut]
			refs[i].Truncated = true
		}
		refs[i].Body = body
		remaining -= len(body)
	}
	return refs
}

// countOccurrences counts the non-overlapping occurrences of sub in s.
func countOccurrences(s, sub string) int {
	if sub == "" {
		return 0
	}
	return strings.Count(s, sub)
}

// appendFallbackMarker prefixes the rationale of a patch whose old_string did
// not match, so the reviewer knows the judge meant an in-place edit.
const appendFallbackMarker = "[append fallback: judge old_string not found exactly once in the skill]"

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
		slog.Info("evaluator: skill patch dropped, skill not active or not patchable", "skill", p.Skill)
		return false
	}
	oldString, rationale := p.OldString, p.Rationale
	if oldString != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			slog.Info("evaluator: skill patch dropped, skill unreadable", "skill", p.Skill, "err", err)
			return false
		}
		if n := countOccurrences(string(raw), oldString); n != 1 {
			// The judge meant an in-place edit but quoted text that is not in
			// the skill (or is ambiguous): keep the lesson as an append the
			// reviewer can see was a fallback.
			slog.Info("evaluator: skill patch old_string not unique, converted to an append proposal",
				"skill", p.Skill, "matches", n)
			oldString = ""
			rationale = strings.TrimSpace(appendFallbackMarker + " " + rationale)
		}
	}
	prop, err := skills.NewProposalManager(s.workDir(), "").Propose(skills.PatchRequest{
		Skill: p.Skill, SkillPath: path, OldString: oldString, NewString: p.NewString,
		Rationale: rationale, Origin: skills.OriginJudge, SourceSession: sessionID,
		Model: model, Confidence: out.Confidence,
	})
	if err != nil {
		if errors.Is(err, skills.ErrRejectedBefore) {
			slog.Debug("evaluator: skill patch already rejected", "skill", p.Skill)
		} else {
			slog.Info("evaluator: skill patch dropped", "skill", p.Skill, "err", err)
		}
		return false
	}
	slog.Info("evaluator: skill patch proposed for review", "id", prop.ID, "skill", prop.Skill, "confidence", out.Confidence)
	return true
}
