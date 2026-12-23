---
created_at: 2026-12-23T20:34:27.612905589Z
updated_at: 2026-12-23T20:34:27.612905589Z
tags:
    - pando
    - change
    - learning
    - skills
    - evaluator
---
# It5: learning pipeline + skills (2026-12-23)

Plan: [[pando/plans/tools-harness-review-iterations-2026-12.md]]. Previous: [[pando/changes/it4-long-sessions.md]]. Review: [[pando/analysis/review-2026-12/04-learning-skills-memory.md]].

## feat(skills)
- prompt.InjectSkillsMetadata: sorted by name (frozen prompt determinism), 250 chars/skill (when-to-use first up to 150), 8 KB budget, overflow names-only. This repo 30 skills: 19,086 -> 8,216 bytes (~2.8k tokens saved).
- skill tool footer: base dir + up to 50 bundled files (SkillResourceLister).
- skills.Manager RefreshIfChanged/Reload (mtime/size, rescan every 5s), GetAllMetadata refreshes, GetInstructions serves fresh body; SetDiscoveryPaths in app.newSkillManager.
- doctor: Proposals section with pending patch proposals; DiagnoseOptions.Home.

## feat(evaluator)
- Judge prompt includes active SKILL.md bodies (6 KB each/12 KB total); guidance outside ActiveSkills; old_string validated exactly-once else append fallback "[append fallback: ...]".
- Re-score after +4 user turns (db/evaluator_rescore.go via optional interface; same score row).
- Judge maxTokens 4096, low effort, JSON-only instruction, parse_error recorded, LastJudgeError. Default judge model: title model if small, else small model of coder provider, else coder.
- ranking.go: untested rules prior 0.5 + one exploration slot of 10; baseline_reward at approval; auto-reject requires 0.1 below baseline, logged + status_reason. Task types unified (test, search). /goal outcomes in reward (weight 0.5). learning mode persisted in <data dir>/learning_sessions.json.

Verified: go build ./..., go test ./... all ok.
Not done: real JSON response_format in providers; idle sweep re-scores only scores storing user-turn count.
