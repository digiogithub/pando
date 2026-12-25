package db

import "context"

// Hand-written queries for the nested instruction files injected per session
// (migration 20261225120001), following the convention of frozen_prompts.go.
// Rows are removed with their session (ON DELETE CASCADE).

// SessionNestedContextFile is one row of session_nested_context_files.
type SessionNestedContextFile struct {
	SessionID   string `json:"session_id"`
	AbsPath     string `json:"abs_path"`
	ContentHash string `json:"content_hash"`
	InjectedAt  int64  `json:"injected_at"`
}

// ListSessionNestedContextFiles returns the nested instruction files already
// injected in a session.
func (q *Queries) ListSessionNestedContextFiles(ctx context.Context, sessionID string) ([]SessionNestedContextFile, error) {
	rows, err := q.db.QueryContext(ctx,
		`SELECT session_id, abs_path, content_hash, injected_at
FROM session_nested_context_files WHERE session_id = ? ORDER BY abs_path`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []SessionNestedContextFile{}
	for rows.Next() {
		var f SessionNestedContextFile
		if err := rows.Scan(&f.SessionID, &f.AbsPath, &f.ContentHash, &f.InjectedAt); err != nil {
			return nil, err
		}
		items = append(items, f)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return items, rows.Err()
}

type UpsertSessionNestedContextFileParams struct {
	SessionID   string `json:"session_id"`
	AbsPath     string `json:"abs_path"`
	ContentHash string `json:"content_hash"`
}

// UpsertSessionNestedContextFile records that a nested instruction file was
// injected in a session, replacing the hash of an earlier version.
func (q *Queries) UpsertSessionNestedContextFile(ctx context.Context, arg UpsertSessionNestedContextFileParams) error {
	_, err := q.db.ExecContext(ctx,
		`INSERT INTO session_nested_context_files (session_id, abs_path, content_hash, injected_at)
VALUES (?, ?, ?, strftime('%s', 'now'))
ON CONFLICT(session_id, abs_path) DO UPDATE SET
    content_hash = excluded.content_hash,
    injected_at = excluded.injected_at`,
		arg.SessionID, arg.AbsPath, arg.ContentHash)
	return err
}

// DeleteSessionNestedContextFiles forgets every injected nested instruction
// file of a session.
func (q *Queries) DeleteSessionNestedContextFiles(ctx context.Context, sessionID string) error {
	_, err := q.db.ExecContext(ctx, `DELETE FROM session_nested_context_files WHERE session_id = ?`, sessionID)
	return err
}

type DeleteSessionNestedContextFileParams struct {
	SessionID string `json:"session_id"`
	AbsPath   string `json:"abs_path"`
}

// DeleteSessionNestedContextFile forgets one injected nested instruction file
// of a session (its note left the context, so it must be injected again).
func (q *Queries) DeleteSessionNestedContextFile(ctx context.Context, arg DeleteSessionNestedContextFileParams) error {
	_, err := q.db.ExecContext(ctx,
		`DELETE FROM session_nested_context_files WHERE session_id = ? AND abs_path = ?`,
		arg.SessionID, arg.AbsPath)
	return err
}
