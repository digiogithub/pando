package db

import (
	"context"
	"database/sql"
	"errors"
)

// Hand-written queries for the durable tool output store (migration
// 20261223000001_add_tool_output_store.sql), following the convention of
// skill_usage.go. The store itself (compression, caps) lives in
// internal/llm/tools/cache_store.go; run writes through RunTx.

// ToolOutput is one row of tool_output_store.
type ToolOutput struct {
	CacheID     string `json:"cache_id"`
	SessionID   string `json:"session_id"`
	ToolCallID  string `json:"tool_call_id"`
	ToolName    string `json:"tool_name"`
	Codec       string `json:"codec"`
	RawBytes    int64  `json:"raw_bytes"`
	StoredBytes int64  `json:"stored_bytes"`
	TotalLines  int64  `json:"total_lines"`
	Content     []byte `json:"content"`
	CreatedAt   int64  `json:"created_at"`
}

// InsertToolOutput stores one output. A second insert of the same cache_id
// replaces the first.
func (q *Queries) InsertToolOutput(ctx context.Context, arg ToolOutput) error {
	_, err := q.db.ExecContext(ctx,
		`INSERT INTO tool_output_store
    (cache_id, session_id, tool_call_id, tool_name, codec, raw_bytes, stored_bytes, total_lines, content, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(cache_id) DO UPDATE SET
    session_id = excluded.session_id, tool_call_id = excluded.tool_call_id,
    tool_name = excluded.tool_name, codec = excluded.codec,
    raw_bytes = excluded.raw_bytes, stored_bytes = excluded.stored_bytes,
    total_lines = excluded.total_lines, content = excluded.content,
    created_at = excluded.created_at`,
		arg.CacheID, arg.SessionID, arg.ToolCallID, arg.ToolName, arg.Codec,
		arg.RawBytes, arg.StoredBytes, arg.TotalLines, arg.Content, arg.CreatedAt)
	return err
}

// GetToolOutput returns the output stored under cacheID for sessionID.
// found is false when there is none.
func (q *Queries) GetToolOutput(ctx context.Context, sessionID, cacheID string) (ToolOutput, bool, error) {
	var o ToolOutput
	err := q.db.QueryRowContext(ctx,
		`SELECT cache_id, session_id, tool_call_id, tool_name, codec, raw_bytes, stored_bytes, total_lines, content, created_at
FROM tool_output_store WHERE cache_id = ? AND session_id = ?`, cacheID, sessionID).Scan(
		&o.CacheID, &o.SessionID, &o.ToolCallID, &o.ToolName, &o.Codec,
		&o.RawBytes, &o.StoredBytes, &o.TotalLines, &o.Content, &o.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ToolOutput{}, false, nil
	}
	if err != nil {
		return ToolOutput{}, false, err
	}
	return o, true, nil
}

// TrimSessionToolOutputs deletes the oldest outputs of a session until the
// stored bytes of the rest fit in maxBytes. It returns the rows deleted.
func (q *Queries) TrimSessionToolOutputs(ctx context.Context, sessionID string, maxBytes int64) (int64, error) {
	res, err := q.db.ExecContext(ctx,
		`DELETE FROM tool_output_store WHERE seq IN (
    SELECT seq FROM (
        SELECT seq, SUM(stored_bytes) OVER (ORDER BY seq DESC) AS kept
        FROM tool_output_store WHERE session_id = ?
    ) WHERE kept > ?
)`, sessionID, maxBytes)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// TrimToolOutputs deletes the oldest outputs of any session until the stored
// bytes of the rest fit in maxBytes. It returns the rows deleted.
func (q *Queries) TrimToolOutputs(ctx context.Context, maxBytes int64) (int64, error) {
	res, err := q.db.ExecContext(ctx,
		`DELETE FROM tool_output_store WHERE seq IN (
    SELECT seq FROM (
        SELECT seq, SUM(stored_bytes) OVER (ORDER BY seq DESC) AS kept
        FROM tool_output_store
    ) WHERE kept > ?
)`, maxBytes)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// DeleteSessionToolOutputs removes every output of a session. Deleting the
// session row does the same through a trigger; this covers sessions that are
// not rows of sessions (sub-agent sessions).
func (q *Queries) DeleteSessionToolOutputs(ctx context.Context, sessionID string) error {
	_, err := q.db.ExecContext(ctx, `DELETE FROM tool_output_store WHERE session_id = ?`, sessionID)
	return err
}

// ToolOutputUsage returns the number of rows and the stored bytes of a
// session, or of every session when sessionID is empty.
func (q *Queries) ToolOutputUsage(ctx context.Context, sessionID string) (rows int64, storedBytes int64, err error) {
	if sessionID == "" {
		err = q.db.QueryRowContext(ctx,
			`SELECT COUNT(*), COALESCE(SUM(stored_bytes), 0) FROM tool_output_store`).Scan(&rows, &storedBytes)
		return
	}
	err = q.db.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(stored_bytes), 0) FROM tool_output_store WHERE session_id = ?`,
		sessionID).Scan(&rows, &storedBytes)
	return
}
