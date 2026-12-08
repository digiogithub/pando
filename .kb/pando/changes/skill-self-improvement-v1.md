---
created_at: 2026-12-08T21:22:39.303306962Z
updated_at: 2026-12-08T21:22:39.303306962Z
tags:
    - change
    - skills
    - self-improvement
---
# Skill self-improvement v1 (P1-P3) implementation

Implements v1 of [[pando/plans/skill_self_improvement_v2.md]].

## P1 skill tool
- internal/llm/tools/skill.go (SkillToolName, NewSkillTool, SkillLoader, 64 KB cap), builtin_names.go, agent/tools.go (alwaysIncludedTools).
- internal/llm/agent/skill_tool.go: withSkillTool called at top of NewAgent (coder/task only, only if a model-invocable skill exists); SetSkillUsageRecorder global.
- internal/skills/manager.go: Exists, ModelInvocable, ModelInvocableNames, SourcePath.
- prompt.InjectSkillsMetadata: hint line, skips disable-model-invocation.

## P2 usage
- Migration 20261208000001_add_skill_usage.sql (skill_activations, skill_stats); hand-written queries in internal/db/skill_usage.go (repo convention, sqlc not rerun); Querier interface extended. No dbproxy plumbing: no dbproxy exists in the repo (multiwriter engine, all processes write).
- internal/skills/usage.go recorder + BuildUsageRows; wired in app.go and prepareProvider (auto) and the tool.
- evaluator.applySessionReward/applyRewardDelta also update skill_stats; doctor line; `pando skills usage [--json]`.

## P3 patch proposals
- internal/skills/proposals.go (ProposalManager: Classify, Propose, Apply, Reject, Rollback, Ledger), SkillMetadata.Locked.
- Proposal file stores old_string/new_string in frontmatter, diff (go-udiff) in body. Ledger .ledger.jsonl next to proposals root. Extra status rolled_back.
- Judge: JudgeMeta.ActiveSkills, skill_patch output, prompt block only when active skills exist; evaluator/skill_patches.go; saveSkillFromJudge prefers patch, falls back to new_skill.
- CLI: skills proposals|diff|apply|rollback|ledger; `skills reject <id>` handles proposal ids too.
- docs/skills.md, AGENTS.md.

## Verification
go build ./...; go test of skills, evaluator, llm/tools, llm/agent, llm/prompt, db, cmd, app, agui, api all ok; go vet clean on touched packages.
