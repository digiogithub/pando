package evaluator

import (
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

// sortByRank orders rules best first: rankScore, then usage, then id.
func sortByRank(rows []db.SkillLibrary) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rankScore(rows[i].SuccessRate, rows[i].EvalCount), rankScore(rows[j].SuccessRate, rows[j].EvalCount)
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
	sortByRank(rows)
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
