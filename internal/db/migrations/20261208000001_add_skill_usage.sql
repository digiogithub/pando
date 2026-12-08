-- +goose Up
-- +goose StatementBegin
-- Which SKILL.md skills took part in which session and how (auto = keyword
-- activation, tool = loaded by the model through the skill tool). One row per
-- session/skill/source, not per turn.
CREATE TABLE IF NOT EXISTS skill_activations (
    session_id TEXT NOT NULL,
    skill_name TEXT NOT NULL,
    source TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (session_id, skill_name, source)
);
CREATE INDEX IF NOT EXISTS idx_skill_activations_skill ON skill_activations(skill_name);
-- +goose StatementEnd

-- +goose StatementBegin
-- Aggregate per skill: sessions it was used in, evaluated sessions and their
-- summed reward (success rate = reward_total / eval_count).
CREATE TABLE IF NOT EXISTS skill_stats (
    skill_name TEXT PRIMARY KEY,
    sessions INTEGER NOT NULL DEFAULT 0,
    eval_count INTEGER NOT NULL DEFAULT 0,
    reward_total REAL NOT NULL DEFAULT 0.0,
    last_used_at INTEGER NOT NULL DEFAULT 0
);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS skill_stats;
DROP INDEX IF EXISTS idx_skill_activations_skill;
DROP TABLE IF EXISTS skill_activations;
-- +goose StatementEnd
