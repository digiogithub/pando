package db

import (
	"context"
)

// Hand-written queries for SKILL.md usage tracking (see sql/self_improvement.sql,
// "SKILL.md usage"), following the convention of skills_review.go.

// SkillActivation is one row of skill_activations.
type SkillActivation struct {
	SessionID string `json:"session_id"`
	SkillName string `json:"skill_name"`
	Source    string `json:"source"`
	CreatedAt int64  `json:"created_at"`
}

// SkillStat is one row of skill_stats.
type SkillStat struct {
	SkillName   string  `json:"skill_name"`
	Sessions    int64   `json:"sessions"`
	EvalCount   int64   `json:"eval_count"`
	RewardTotal float64 `json:"reward_total"`
	LastUsedAt  int64   `json:"last_used_at"`
}

type InsertSkillActivationParams struct {
	SessionID string `json:"session_id"`
	SkillName string `json:"skill_name"`
	Source    string `json:"source"`
}

// InsertSkillActivation records that a skill was used in a session. It is
// idempotent per (session, skill, source); skill_stats.sessions grows only the
// first time a session uses the skill, whatever the source.
func (q *Queries) InsertSkillActivation(ctx context.Context, arg InsertSkillActivationParams) error {
	var already int64
	if err := q.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM skill_activations WHERE session_id = ? AND skill_name = ?`,
		arg.SessionID, arg.SkillName).Scan(&already); err != nil {
		return err
	}
	res, err := q.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO skill_activations (session_id, skill_name, source, created_at)
VALUES (?, ?, ?, strftime('%s', 'now'))`, arg.SessionID, arg.SkillName, arg.Source)
	if err != nil {
		return err
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if inserted == 0 {
		return nil
	}
	bump := int64(0)
	if already == 0 {
		bump = 1
	}
	_, err = q.db.ExecContext(ctx,
		`INSERT INTO skill_stats (skill_name, sessions, last_used_at)
VALUES (?, ?, strftime('%s', 'now'))
ON CONFLICT(skill_name) DO UPDATE SET
    sessions = sessions + excluded.sessions,
    last_used_at = excluded.last_used_at`, arg.SkillName, bump)
	return err
}

// ListSkillActivationsBySession returns the session's activations, oldest first.
func (q *Queries) ListSkillActivationsBySession(ctx context.Context, sessionID string) ([]SkillActivation, error) {
	rows, err := q.db.QueryContext(ctx,
		`SELECT session_id, skill_name, source, created_at FROM skill_activations
WHERE session_id = ? ORDER BY created_at, skill_name, source`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []SkillActivation{}
	for rows.Next() {
		var i SkillActivation
		if err := rows.Scan(&i.SessionID, &i.SkillName, &i.Source, &i.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, i)
	}
	return items, rows.Err()
}

// ListSkillStats returns the aggregate of every skill ever used.
func (q *Queries) ListSkillStats(ctx context.Context) ([]SkillStat, error) {
	rows, err := q.db.QueryContext(ctx,
		`SELECT skill_name, sessions, eval_count, reward_total, last_used_at FROM skill_stats ORDER BY skill_name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []SkillStat{}
	for rows.Next() {
		var i SkillStat
		if err := rows.Scan(&i.SkillName, &i.Sessions, &i.EvalCount, &i.RewardTotal, &i.LastUsedAt); err != nil {
			return nil, err
		}
		items = append(items, i)
	}
	return items, rows.Err()
}

type ApplySessionRewardToSkillStatsByNameParams struct {
	Reward    float64 `json:"reward"`
	SessionID string  `json:"session_id"`
}

// ApplySessionRewardToSkillStatsByName adds an evaluated session's reward to
// every SKILL.md skill activated in it.
func (q *Queries) ApplySessionRewardToSkillStatsByName(ctx context.Context, arg ApplySessionRewardToSkillStatsByNameParams) error {
	_, err := q.db.ExecContext(ctx,
		`UPDATE skill_stats
SET eval_count = eval_count + 1,
    reward_total = reward_total + ?
WHERE skill_name IN (SELECT DISTINCT skill_name FROM skill_activations WHERE session_id = ?)`,
		arg.Reward, arg.SessionID)
	return err
}

type ApplyRewardDeltaToSkillStatsByNameParams struct {
	Delta     float64 `json:"delta"`
	SessionID string  `json:"session_id"`
}

// ApplyRewardDeltaToSkillStatsByName applies a re-score's reward change
// without touching eval_count.
func (q *Queries) ApplyRewardDeltaToSkillStatsByName(ctx context.Context, arg ApplyRewardDeltaToSkillStatsByNameParams) error {
	_, err := q.db.ExecContext(ctx,
		`UPDATE skill_stats SET reward_total = reward_total + ?
WHERE skill_name IN (SELECT DISTINCT skill_name FROM skill_activations WHERE session_id = ?)`,
		arg.Delta, arg.SessionID)
	return err
}
