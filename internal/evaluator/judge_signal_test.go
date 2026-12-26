package evaluator

import "testing"

func TestJudgeSignal(t *testing.T) {
	base := func() RewardResult {
		return RewardResult{Total: 0.7, Breakdown: Breakdown{Components: map[string]float64{ComponentEndState: 1}}}
	}
	cases := []struct {
		name  string
		edit  func(*RewardResult)
		turns int
		want  bool
	}{
		{"clean", func(*RewardResult) {}, 6, false},
		{"one correction", func(r *RewardResult) { r.UserCorrections = 1 }, 2, true},
		{"bad feedback", func(r *RewardResult) { r.Breakdown.Feedback = FeedbackBad }, 2, true},
		{"goal stalled", func(r *RewardResult) { r.Breakdown.GoalStatus = "stalled" }, 2, true},
		{"goal failed", func(r *RewardResult) { r.Breakdown.GoalStatus = "failed" }, 2, true},
		{"goal completed", func(r *RewardResult) { r.Breakdown.GoalStatus = "completed" }, 6, false},
		{"ended on error", func(r *RewardResult) { r.Breakdown.Components[ComponentEndState] = 0 }, 2, true},
		{"correction but one turn", func(r *RewardResult) { r.UserCorrections = 1 }, 1, false},
	}
	for _, c := range cases {
		r := base()
		c.edit(&r)
		if got := judgeSignal(r, c.turns) != ""; got != c.want {
			t.Errorf("%s: signal=%v want %v", c.name, got, c.want)
		}
	}
}
