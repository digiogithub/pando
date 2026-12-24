-- +goose Up
-- +goose StatementBegin
-- Expression index on the session id of session-index events (subject
-- 'session', written by the remembrances session indexer in
-- internal/app/remembrances_indexer.go). The events store finds the rows of
-- one session with `subject = ? AND json_extract(metadata, '$.session_id') = ?`
-- (internal/rag/events), which without this index scans every event. The
-- expression must stay written exactly like that in the queries for SQLite to
-- use the index. Events without a session id index a NULL key.
CREATE INDEX IF NOT EXISTS idx_events_subject_session
    ON events(subject, json_extract(metadata, '$.session_id'));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS idx_events_subject_session;
-- +goose StatementEnd
