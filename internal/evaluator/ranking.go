package evaluator

import (
	"context"
	"log/slog"
	"sort"

	"github.com/digiogithub/pando/internal/db"
)

// Learned-rule ranking.
//
// success_rate starts at 0 for a newly approved rule, so ranking on it alone
// put every new rule last: with more than maxInjectedSkills rules for a task
// type it was never injected and never gathered evidence. Rules are ranked on
// the posterior mean of a Beta(1,1) prior instead (an unevaluated rule scores
// 0.5, a proven one converges to its mean reward), and one injection slot is
// reserved for the least-evaluated rule that has not reached rankExploreEvals.

// rankExploreEvals is the evaluation count under which a rule is still being
// explored and can take the reserved slot.
const rankExploreEvals = 5

// rankScore is the Beta(1,1) posterior mean of a rule's session rewards.
// Rewards are in [0,1], so sum(rewards) = success_rate * eval_count.
func rankScore(successRate float64, evalCount int64) float64 {
	if evalCount < 0 {
		evalCount = 0
	}
	return (successRate*float64(evalCount) + 1) / (float64(evalCount) + 2)
}

// liftMinSamples is the minimum number of scored sessions with the rule AND of
// comparable sessions without it before the rule's lift is trusted.
const liftMinSamples = 5

// ruleLift is a rule's lift: mean reward of the sessions it was injected in
// minus the mean reward of comparable sessions without it (same task type,
// same time window; see db.ListSkillLift).
type ruleLift struct {
	Lift     float64
	With     int64
	Control  int64
	Adjusted float64 // baseline + lift, clamped to [0,1]: the rank input
}

// ruleLifts returns the trusted lifts of the active rules (both groups have at
// least liftMinSamples sessions). Errors and missing data return an empty map:
// ranking then falls back to the absolute mean reward.
func (s *EvaluatorService) ruleLifts(ctx context.Context) map[string]ruleLift {
	out := map[string]ruleLift{}
	if s == nil || s.db == nil {
		return out
	}
	rows, err := s.db.ListSkillLift(ctx)
	if err != nil {
		slog.Debug("evaluator: rule lift unavailable", "err", err)
		return out
	}
	baseline, ok := s.baselineReward(ctx)
	if !ok {
		return out
	}
	for _, r := range rows {
		if r.WithCount < liftMinSamples || r.ControlN < liftMinSamples {
			continue
		}
		l := r.WithMean - r.ControlMean
		adj := baseline + l
		if adj < 0 {
			adj = 0
		}
		if adj > 1 {
			adj = 1
		}
		out[r.SkillID] = ruleLift{Lift: l, With: r.WithCount, Control: r.ControlN, Adjusted: adj}
	}
	return out
}

// rankOf is a rule's rank score. With a trusted lift the rule's mean reward is
// replaced by baseline + lift, so a rule that merely ran in easy sessions does
// not outrank one that actually improved comparable sessions; otherwise the
// absolute mean reward is used (rankScore).
func rankOf(r db.SkillLibrary, lifts map[string]ruleLift) float64 {
	if l, ok := lifts[r.ID]; ok {
		return rankScore(l.Adjusted, r.EvalCount)
	}
	return rankScore(r.SuccessRate, r.EvalCount)
}

// sortByRank orders rules best first: rankScore, then usage, then id.
func sortByRank(rows []db.SkillLibrary) { sortByRankWithLift(rows, nil) }

// sortByRankWithLift orders rules best first: rankOf, then usage, then id.
func sortByRankWithLift(rows []db.SkillLibrary, lifts map[string]ruleLift) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rankOf(rows[i], lifts), rankOf(rows[j], lifts)
		if a != b {
			return a > b
		}
		if rows[i].UsageCount != rows[j].UsageCount {
			return rows[i].UsageCount > rows[j].UsageCount
		}
		return rows[i].ID < rows[j].ID
	})
}

// selectRanked returns up to limit rules, best ranked first. When the selection
// holds no rule still under exploration and one exists outside it, the last
// slot goes to the least-evaluated such rule (ties: better rank).
func selectRanked(rows []db.SkillLibrary, limit int) []db.SkillLibrary {
	return selectRankedWithLift(rows, limit, nil)
}

// selectRankedWithLift is selectRanked ordering by rankOf (lift-aware).
func selectRankedWithLift(rows []db.SkillLibrary, limit int, lifts map[string]ruleLift) []db.SkillLibrary {
	sortByRankWithLift(rows, lifts)
	if limit <= 0 || len(rows) <= limit {
		return rows
	}
	chosen := append([]db.SkillLibrary(nil), rows[:limit]...)
	for _, r := range chosen {
		if r.EvalCount < rankExploreEvals {
			return chosen
		}
	}
	explore := -1
	for i := limit; i < len(rows); i++ {
		if rows[i].EvalCount >= rankExploreEvals {
			continue
		}
		if explore < 0 || rows[i].EvalCount < rows[explore].EvalCount {
			explore = i
		}
	}
	if explore >= 0 {
		chosen[limit-1] = rows[explore]
	}
	return chosen
}
