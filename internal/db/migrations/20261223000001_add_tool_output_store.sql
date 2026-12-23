-- +goose Up
-- +goose StatementBegin
-- Durable copy of tool outputs that the session cache auto-cached (outputs over
-- the cache thresholds, which the conversation only keeps as a preview). The
-- in-memory LRU stays the hot cache; cache_read falls back here after a restart
-- or an eviction. content is codec-encoded (gzip or raw), see
-- internal/llm/tools/cache_store.go for the retention caps.
-- No foreign key: sub-agent (mesnada) sessions are not rows of sessions. Rows
-- of deleted sessions go away through the trigger below.
CREATE TABLE IF NOT EXISTS tool_output_store (
    seq          INTEGER PRIMARY KEY AUTOINCREMENT,
    cache_id     TEXT    NOT NULL UNIQUE,
    session_id   TEXT    NOT NULL,
    tool_call_id TEXT    NOT NULL DEFAULT '',
    tool_name    TEXT    NOT NULL DEFAULT '',
    codec        TEXT    NOT NULL DEFAULT 'raw',
    raw_bytes    INTEGER NOT NULL,
    stored_bytes INTEGER NOT NULL,
    total_lines  INTEGER NOT NULL,
    content      BLOB    NOT NULL,
    created_at   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tool_output_store_session ON tool_output_store(session_id, seq);
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS tool_output_store_sessions_ad AFTER DELETE ON sessions BEGIN
    DELETE FROM tool_output_store WHERE session_id = old.id;
END;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TRIGGER IF EXISTS tool_output_store_sessions_ad;
DROP INDEX IF EXISTS idx_tool_output_store_session;
DROP TABLE IF EXISTS tool_output_store;
-- +goose StatementEnd
