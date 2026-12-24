-- +goose Up
-- +goose StatementBegin
-- System prompt frozen per session (internal/llm/agent/system_prompt_freeze.go),
-- persisted so a restart serves the same bytes and the provider prompt cache
-- stays warm. One row per (session, agent): build_key hashes everything that
-- legitimately selects another prompt (agent, provider, model, tools, persona,
-- overrides, Pando version); a different key rebuilds and overwrites the row.
CREATE TABLE IF NOT EXISTS session_frozen_prompts (
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    agent_name TEXT NOT NULL,
    build_key TEXT NOT NULL,
    prompt TEXT NOT NULL,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (session_id, agent_name)
);
-- +goose StatementEnd

-- +goose StatementBegin
-- The inputs the frozen prompt was built from and the baseline <system-update>
-- notices are computed against. NULL means "not captured yet".
--   start_inputs:    JSON {persona, policies, override_sig} captured on the
--                    session's first build.
--   memory_block:    the frozen <memories> block ('' = built, no memories).
--   update_baseline: JSON {modes, files} the model already knows about.
CREATE TABLE IF NOT EXISTS session_prompt_state (
    session_id TEXT PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
    start_inputs TEXT,
    memory_block TEXT,
    update_baseline TEXT,
    updated_at INTEGER NOT NULL
);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS session_prompt_state;
DROP TABLE IF EXISTS session_frozen_prompts;
-- +goose StatementEnd
