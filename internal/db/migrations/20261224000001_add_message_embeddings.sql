-- +goose Up
-- +goose StatementBegin
-- Message-aligned embeddings for session_history hybrid search, written by
-- internal/session/history (lazily, per session, on the first semantic search
-- and then in the background while the session is in use). One row per chunk
-- of one rendered part of a message:
--   part        = 'text' (visible text) or 'tools' (a tool call or result)
--   tool_name   = tool of the part ('' for text)
--   char_offset = rune offset of the chunk inside the full rendering of the
--                 message (what session_history reads with message_id+offset)
--   char_len    = rune length of the chunk
--   text_hash   = hash of the chunk text; unchanged chunks are never re-embedded
--   model       = embedder identity; rows of another model are ignored and
--                 replaced on the next sync
-- seq is the messages rowid, as in message_search_docs.
-- No foreign key: sub-agent sessions are not rows of sessions. Rows leave with
-- their message or their session through the triggers below.
CREATE TABLE IF NOT EXISTS message_embeddings (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id  TEXT    NOT NULL,
    message_id  TEXT    NOT NULL,
    chunk       INTEGER NOT NULL,
    role        TEXT    NOT NULL,
    part        TEXT    NOT NULL DEFAULT 'text',
    tool_name   TEXT    NOT NULL DEFAULT '',
    char_offset INTEGER NOT NULL DEFAULT 0,
    char_len    INTEGER NOT NULL DEFAULT 0,
    created_at  INTEGER NOT NULL,
    seq         INTEGER NOT NULL DEFAULT 0,
    text_hash   TEXT    NOT NULL,
    model       TEXT    NOT NULL DEFAULT '',
    dim         INTEGER NOT NULL,
    embedding   BLOB    NOT NULL,
    UNIQUE (message_id, chunk)
);
CREATE INDEX IF NOT EXISTS idx_message_embeddings_session ON message_embeddings(session_id, model, dim);
-- +goose StatementEnd

-- +goose StatementBegin
-- High-water mark of messages.updated_at already embedded, per session and model.
CREATE TABLE IF NOT EXISTS message_embedding_state (
    session_id       TEXT PRIMARY KEY,
    model            TEXT    NOT NULL DEFAULT '',
    embedded_through INTEGER NOT NULL DEFAULT -1
);
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS message_embeddings_messages_ad AFTER DELETE ON messages BEGIN
    DELETE FROM message_embeddings WHERE message_id = old.id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS message_embeddings_sessions_ad AFTER DELETE ON sessions BEGIN
    DELETE FROM message_embeddings WHERE session_id = old.id;
    DELETE FROM message_embedding_state WHERE session_id = old.id;
END;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TRIGGER IF EXISTS message_embeddings_sessions_ad;
DROP TRIGGER IF EXISTS message_embeddings_messages_ad;
DROP TABLE IF EXISTS message_embedding_state;
DROP INDEX IF EXISTS idx_message_embeddings_session;
DROP TABLE IF EXISTS message_embeddings;
-- +goose StatementEnd
