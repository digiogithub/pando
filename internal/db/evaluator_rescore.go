package db

import "context"

// Hand-written query for the evaluator's re-score of continued sessions.

const listGrownScoredSessions = `SELECT s.id
FROM sessions s
JOIN session_scores sc ON sc.session_id = s.id
WHERE s.updated_at <= ?
  AND (? = 1 OR s.parent_session_id IS NULL)
  AND json_valid(sc.components)
  AND json_extract(sc.components, '$.userTurns') IS NOT NULL
  AND (SELECT COUNT(*) FROM messages m WHERE m.session_id = s.id AND m.role = 'user')
      >= json_extract(sc.components, '$.userTurns') + ?
ORDER BY s.updated_at DESC, s.created_at DESC
LIMIT ?`

type ListGrownScoredSessionsParams struct {
	// IdleBefore is the unix time a session must have been idle since.
	IdleBefore int64
	// IncludeChildren is 1 to include subagent sessions.
	IncludeChildren int64
	// MinNewUserTurns is how many user messages the session must have gained
	// since it was scored (session_scores.components.userTurns).
	MinNewUserTurns int64
	Limit           int64
}

// ListGrownScoredSessions returns scored sessions that gained at least
// MinNewUserTurns user messages since their score was computed and have been
// idle since IdleBefore, oldest first. Scores without a recorded userTurns
// counter are never returned. The user-message count here includes system
// updates; the evaluator re-checks the exact count before re-scoring.
func (q *Queries) ListGrownScoredSessions(ctx context.Context, arg ListGrownScoredSessionsParams) ([]string, error) {
	rows, err := q.db.QueryContext(ctx, listGrownScoredSessions,
		arg.IdleBefore, arg.IncludeChildren, arg.MinNewUserTurns, arg.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return ids, rows.Err()
}
