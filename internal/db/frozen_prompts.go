package db

import (
	"context"
	"database/sql"
)

// Hand-written queries for the per-session frozen system prompt
// (migration 20261224000003), following the convention of skills_review.go.
// Rows are removed with their session (ON DELETE CASCADE).

// SessionFrozenPrompt is one row of session_frozen_prompts.
type SessionFrozenPrompt struct {
	SessionID string `json:"session_id"`
	AgentName string `json:"agent_name"`
	BuildKey  string `json:"build_key"`
	Prompt    string `json:"prompt"`
	UpdatedAt int64  `json:"updated_at"`
}

// SessionPromptState is one row of session_prompt_state. A NULL column has not
// been captured.
type SessionPromptState struct {
	SessionID      string         `json:"session_id"`
	StartInputs    sql.NullString `json:"start_inputs"`
	MemoryBlock    sql.NullString `json:"memory_block"`
	UpdateBaseline sql.NullString `json:"update_baseline"`
	UpdatedAt      int64          `json:"updated_at"`
}

// GetSessionFrozenPrompt returns the frozen prompt of an agent in a session,
// or sql.ErrNoRows.
func (q *Queries) GetSessionFrozenPrompt(ctx context.Context, sessionID, agentName string) (SessionFrozenPrompt, error) {
	var p SessionFrozenPrompt
	err := q.db.QueryRowContext(ctx,
		`SELECT session_id, agent_name, build_key, prompt, updated_at
FROM session_frozen_prompts WHERE session_id = ? AND agent_name = ?`, sessionID, agentName).
		Scan(&p.SessionID, &p.AgentName, &p.BuildKey, &p.Prompt, &p.UpdatedAt)
	return p, err
}

type UpsertSessionFrozenPromptParams struct {
	SessionID string `json:"session_id"`
	AgentName string `json:"agent_name"`
	BuildKey  string `json:"build_key"`
	Prompt    string `json:"prompt"`
}

// UpsertSessionFrozenPrompt stores the frozen prompt of an agent in a session,
// replacing the one built for another key.
func (q *Queries) UpsertSessionFrozenPrompt(ctx context.Context, arg UpsertSessionFrozenPromptParams) error {
	_, err := q.db.ExecContext(ctx,
		`INSERT INTO session_frozen_prompts (session_id, agent_name, build_key, prompt, updated_at)
VALUES (?, ?, ?, ?, strftime('%s', 'now'))
ON CONFLICT(session_id, agent_name) DO UPDATE SET
    build_key = excluded.build_key,
    prompt = excluded.prompt,
    updated_at = excluded.updated_at`,
		arg.SessionID, arg.AgentName, arg.BuildKey, arg.Prompt)
	return err
}

// DeleteSessionFrozenPrompts drops every frozen prompt of a session.
func (q *Queries) DeleteSessionFrozenPrompts(ctx context.Context, sessionID string) error {
	_, err := q.db.ExecContext(ctx, `DELETE FROM session_frozen_prompts WHERE session_id = ?`, sessionID)
	return err
}

// GetSessionPromptState returns the session's prompt state, or sql.ErrNoRows.
func (q *Queries) GetSessionPromptState(ctx context.Context, sessionID string) (SessionPromptState, error) {
	var s SessionPromptState
	err := q.db.QueryRowContext(ctx,
		`SELECT session_id, start_inputs, memory_block, update_baseline, updated_at
FROM session_prompt_state WHERE session_id = ?`, sessionID).
		Scan(&s.SessionID, &s.StartInputs, &s.MemoryBlock, &s.UpdateBaseline, &s.UpdatedAt)
	return s, err
}

// SetSessionPromptStartInputs stores (or, with an invalid value, clears) the
// captured start inputs of a session.
func (q *Queries) SetSessionPromptStartInputs(ctx context.Context, sessionID string, v sql.NullString) error {
	return q.setSessionPromptStateColumn(ctx, "start_inputs", sessionID, v)
}

// SetSessionMemoryBlock stores (or, with an invalid value, clears) the frozen
// memory block of a session.
func (q *Queries) SetSessionMemoryBlock(ctx context.Context, sessionID string, v sql.NullString) error {
	return q.setSessionPromptStateColumn(ctx, "memory_block", sessionID, v)
}

// SetSessionUpdateBaseline stores (or, with an invalid value, clears) the
// baseline <system-update> notices are computed against.
func (q *Queries) SetSessionUpdateBaseline(ctx context.Context, sessionID string, v sql.NullString) error {
	return q.setSessionPromptStateColumn(ctx, "update_baseline", sessionID, v)
}

// setSessionPromptStateColumn upserts one column; column is one of the fixed
// names above, never caller input. Clearing only updates an existing row, so
// it also works for a session that was just deleted.
func (q *Queries) setSessionPromptStateColumn(ctx context.Context, column, sessionID string, v sql.NullString) error {
	if !v.Valid {
		_, err := q.db.ExecContext(ctx,
			`UPDATE session_prompt_state SET `+column+` = NULL, updated_at = strftime('%s', 'now') WHERE session_id = ?`,
			sessionID)
		return err
	}
	_, err := q.db.ExecContext(ctx,
		`INSERT INTO session_prompt_state (session_id, `+column+`, updated_at)
VALUES (?, ?, strftime('%s', 'now'))
ON CONFLICT(session_id) DO UPDATE SET `+column+` = excluded.`+column+`, updated_at = excluded.updated_at`,
		sessionID, v)
	return err
}
