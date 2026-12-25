-- +goose Up
-- +goose StatementBegin
-- Nested instruction files (AGENTS.md/PANDO.md/CLAUDE.md in subdirectories)
-- already shown to the model in a session (internal/llm/agent/nested_context.go),
-- persisted so a restart or a resumed session does not inject them again.
-- content_hash is the SHA-256 of the injected content: an edited file is
-- injected once more. Rows are cleared when the session is compacted or
-- summarized (the summary drops the earlier notes) and go away with the
-- session (ON DELETE CASCADE).
CREATE TABLE IF NOT EXISTS session_nested_context_files (
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    abs_path TEXT NOT NULL,
    content_hash TEXT NOT NULL,
    injected_at INTEGER NOT NULL,
    PRIMARY KEY (session_id, abs_path)
);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS session_nested_context_files;
-- +goose StatementEnd
