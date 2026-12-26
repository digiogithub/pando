-- +goose Up
-- +goose StatementBegin
-- Task type the session was classified as when its learned rules were frozen.
-- It defines the comparison group of a rule's lift: sessions of the same task
-- type that did not get the rule (see db.ListSkillLift). Rows written before
-- this column existed keep '' and only count as controls of 'general' rules.
ALTER TABLE session_skill_injections ADD COLUMN task_type TEXT NOT NULL DEFAULT '';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE session_skill_injections DROP COLUMN task_type;
-- +goose StatementEnd
