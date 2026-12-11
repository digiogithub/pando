-- +goose Up
-- +goose StatementBegin
-- Searchable rendering of every message, kept in sync from Go by
-- internal/session/history (lazy, per session, before each search). The
-- messages themselves stay the source of truth; this table only holds text.
--   text  = visible text of the message
--   tools = tool call names + inputs and tool results
-- seq is the messages rowid: it orders messages created in the same second.
CREATE TABLE IF NOT EXISTS message_search_docs (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    message_id TEXT    NOT NULL UNIQUE,
    session_id TEXT    NOT NULL,
    role       TEXT    NOT NULL,
    created_at INTEGER NOT NULL,
    seq        INTEGER NOT NULL DEFAULT 0,
    text       TEXT    NOT NULL DEFAULT '',
    tools      TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_message_search_docs_session ON message_search_docs(session_id, created_at, seq);
-- +goose StatementEnd

-- +goose StatementBegin
CREATE VIRTUAL TABLE IF NOT EXISTS message_search USING fts5(
    text,
    tools,
    content       = 'message_search_docs',
    content_rowid = 'id',
    tokenize      = 'porter unicode61 remove_diacritics 2'
);
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS message_search_docs_ai AFTER INSERT ON message_search_docs BEGIN
    INSERT INTO message_search(rowid, text, tools) VALUES (new.id, new.text, new.tools);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS message_search_docs_ad AFTER DELETE ON message_search_docs BEGIN
    INSERT INTO message_search(message_search, rowid, text, tools) VALUES ('delete', old.id, old.text, old.tools);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS message_search_docs_au AFTER UPDATE ON message_search_docs BEGIN
    INSERT INTO message_search(message_search, rowid, text, tools) VALUES ('delete', old.id, old.text, old.tools);
    INSERT INTO message_search(rowid, text, tools) VALUES (new.id, new.text, new.tools);
END;
-- +goose StatementEnd

-- +goose StatementBegin
-- Deleted messages (also via ON DELETE CASCADE of their session) leave the index.
CREATE TRIGGER IF NOT EXISTS message_search_messages_ad AFTER DELETE ON messages BEGIN
    DELETE FROM message_search_docs WHERE message_id = old.id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
-- High-water mark of messages.updated_at already indexed, per session.
CREATE TABLE IF NOT EXISTS message_search_state (
    session_id    TEXT PRIMARY KEY,
    indexed_through INTEGER NOT NULL DEFAULT -1
);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TRIGGER IF EXISTS message_search_messages_ad;
DROP TRIGGER IF EXISTS message_search_docs_au;
DROP TRIGGER IF EXISTS message_search_docs_ad;
DROP TRIGGER IF EXISTS message_search_docs_ai;
DROP TABLE IF EXISTS message_search;
DROP TABLE IF EXISTS message_search_state;
DROP TABLE IF EXISTS message_search_docs;
-- +goose StatementEnd
