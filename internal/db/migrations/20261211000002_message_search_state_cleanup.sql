-- +goose Up
-- +goose StatementBegin
-- Drop the per-session index high-water mark together with its session.
CREATE TRIGGER IF NOT EXISTS message_search_state_sessions_ad AFTER DELETE ON sessions BEGIN
    DELETE FROM message_search_state WHERE session_id = old.id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
-- Remove marks of sessions deleted before this trigger existed.
DELETE FROM message_search_state WHERE session_id NOT IN (SELECT id FROM sessions);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TRIGGER IF EXISTS message_search_state_sessions_ad;
-- +goose StatementEnd
