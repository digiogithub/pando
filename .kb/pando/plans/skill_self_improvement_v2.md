---
created_at: 2026-12-08T21:08:18.760051324Z
updated_at: 2026-12-08T21:08:18.760051324Z
tags:
    - plan
    - skills
    - self-improvement
    - evaluator
---
# Plan: skill self-improvement v2 (reviewable skill patches, usage, trigger evals)

Findings and citations: [[pando/analysis/skill-self-improvement-hermes-claude-2026-12.md]]. Builds on [[pando/changes/evaluator-reviewable-skills.md]] and [[pando/docs/self-improvement-system-analysis.md]]. Constraint: [[decision_no_user_memory_scope]] — no per-turn LLM calls added by the system, no unreviewable mutation of prompts or skills; files in the repo are the source of truth; a human applies every change.

## Design principles (from Hermes + Claude)
1. **Improve before create.** The preferred learning artefact is a patch to an existing SKILL.md that was in play, not a new free-floating rule (Hermes ladder; skill-creator "improve" mode).
2. **Proposal = reviewable diff with a base hash.** Nothing is written into a skill until a human applies it; apply refuses if the target changed since the proposal (stale base).
3. **Provenance + ledger.** Every applied change records who/what proposed it (judge, user, eval loop), the source session and before/after hashes, and can be rolled back.
4. **Ownership.** Only project/user skills Pando owns are patch targets; `~/.claude/skills`, catalog-installed skills (`catalog-lock.json`) and skills marked `locked: true` are read-only to proposals.
5. **Measure before tuning.** Trigger quality is measured with the existing `evals/trigger-eval.json` files by observing the real skill-load tool call; description changes are proposals scored on held-out queries.
6. **Deterministic housekeeping, LLM only on explicit or gated paths.** Usage stats, stale detection, lint and dedupe are Go code; LLM work happens only in the already-gated judge, or in user-invoked commands.
7. **Lessons, not logs** in every prompt that writes skill text (Hermes `_LESSON_LAYER_BLOCK` / `_DO_NOT_CAPTURE_BLOCK`).

## v1 (implement now, one focused session, ~1300-1500 lines incl. tests)

### Phase 1 — `skill` tool: model-invoked loading (fixes G1)
- Goal: description-only (Claude-compatible) skills become usable; activation becomes observable.
- Files/symbols:
  - new `internal/llm/tools/skill.go`: `SkillToolName = "skill"`, `NewSkillTool(loader SkillLoader)`; params `{name, resource?}`; returns the SKILL.md body (Level 2) or a resource file (Level 3, via `SkillManager.GetResource`, path confined by `resolveResourceLocation`). Error lists close names on miss. Interface `SkillLoader { GetInstructions(name) (string, error); GetResource(name, path) ([]byte, error); Exists(name) bool }` to avoid an import cycle.
  - `internal/skills/manager.go`: add `Exists(name) bool`; make `SkillManager` satisfy `SkillLoader`.
  - `internal/llm/tools/builtin_names.go`: register `SkillToolName`.
  - `internal/llm/agent/agent.go` (`NewAgent` where the tool set is built): append the tool once when `skillManager != nil` and at least one skill is discovered (tool list stays byte-stable for the whole agent lifetime → prompt-cache safe).
  - `internal/llm/prompt/prompt.go:InjectSkillsMetadata`: one trailing line "Load a skill's full instructions with the `skill` tool before doing a task its description covers."; skip entries with `disable-model-invocation: true`.
  - Keep `MatchSkillToPrompt` auto-activation unchanged (source `auto`); the tool is source `tool`.
- Data model: none.
- Tests: `internal/llm/tools/skill_test.go` (load body, load resource, traversal refused, unknown name suggests, disabled skill refused); `prompt` test for the hint line and disabled filtering.
- Acceptance: `.agents/skills/using-jj`-style skill (no `when-to-use`) is loadable by the model; `go test ./internal/skills ./internal/llm/tools ./internal/llm/prompt ./internal/llm/agent` green.
- Risk: low. Tool count +1; large bodies in tool results (cap at e.g. 64 KB with truncation note).

### Phase 2 — persisted skill usage (fixes G2, enables attribution)
- Goal: know which SKILL.md skills ran in which session, how (auto|tool|user), and link them to session rewards.
- Data model: migration `internal/db/migrations/2026120800000X_add_skill_usage.sql`:
  - `skill_activations(session_id TEXT, skill_name TEXT, source TEXT, activated_at INTEGER, PRIMARY KEY(session_id, skill_name, source))` (one row per session/skill/source, not per turn).
  - `skill_stats(skill_name TEXT PRIMARY KEY, sessions INTEGER, eval_count INTEGER, reward_total REAL, last_used_at INTEGER)`.
  - Queries in `internal/db/sql/self_improvement.sql` (sqlc regenerate): `InsertSkillActivation` (INSERT OR IGNORE + bump `skill_stats.sessions` only when inserted), `ListSkillActivationsBySession`, `ListSkillStats`, `ApplySessionRewardToSkillStatsByName` (joins activations of the session; mirrors `ApplySessionRewardToSkillStats`).
  - IPC: add the new queries to `internal/ipc/dbproxy/{proxy,handlers}.go` like the existing skill-injection queries (secondaries write through the leader).
- Code: a small recorder `internal/skills/usage.go` (`type UsageRecorder interface { RecordActivation(ctx, sessionID, name, source string) }`, nil-safe) wired at the two activation points: `agent.prepareProvider` (auto) and the `skill` tool (tool). `EvaluatorService.applySessionReward` also calls `ApplySessionRewardToSkillStatsByName`.
- Surfaces (v1 minimal): `pando skills usage [--json]` in `cmd/skills.go` (name, sessions, last used, success rate, never-used flag); doctor line in `internal/evaluator/doctor.go` ("N skills never used in 30 days").
- Tests: migration test (pattern of `internal/db/reviewable_skills_migration_test.go`), recorder idempotency (same session twice = 1 row), reward attribution test in `internal/evaluator` with a fake querier.
- Acceptance: running a session that loads a skill twice yields one activation row; after evaluation `skill_stats.eval_count` increments.
- Risk: low-medium (migration + IPC proxy plumbing; follow the 20260929000004 pattern).

### Phase 3 — reviewable skill patch proposals (fixes G3, G4, G5, G9)
- Goal: the evaluator can propose a targeted edit to a SKILL.md that was active in the session; a human reviews the diff and applies it; every apply is ledgered and reversible.
- Judge changes (`internal/evaluator/judge.go`, `types.go:JudgeOutput`):
  - Render the active skills of the session (from Phase 2 `ListSkillActivationsBySession`) into the judge prompt as `Active skills: name (path)`; add `.ActiveSkills` to `JudgeMeta`.
  - New optional output field `skill_patch: {skill, old_string, new_string, rationale}`; prompt text: prefer patching an active skill over `new_skill`; lesson-not-log and do-not-capture rules (no negative tool claims, no environment failures, no incident narration, one rule + one clause of why). `old_string` must be an exact excerpt; empty `old_string` = append to end of body.
  - No extra LLM call: same gated judge call, same budget.
- Proposal store: new `internal/skills/proposals.go` (package `skills`, no evaluator dependency):
  - Files `.pando/skills/proposals/<id>.md` — frontmatter `{id, skill, skill_path, base_sha256, status: pending|applied|rejected|stale, origin: judge|user|trigger-eval, source_session, model, confidence, created, rationale}` + body = unified diff (generated in Go with a small LCS diff or `github.com/pmezard/go-difflib` if already in go.mod; check before adding a dependency).
  - `Propose(p)`: validates target ownership (`IsPatchable(skill)`: path under `.pando/skills` or `~/.pando/skills`, not in `catalog-lock.json`, frontmatter not `locked: true`), checks `old_string` occurs exactly once (same rule as `internal/llm/tools/edit.go`), dedupes identical pending diffs.
  - `Apply(id)`: re-reads the file, refuses with `stale` if sha256 != `base_sha256`, writes atomically, appends ledger entry, marks proposal `applied`.
  - `Reject(id)`, `List(status)`, `Diff(id)`.
  - Ledger `.pando/skills/.ledger.jsonl`: `{id, ts, actor: user, origin, action: apply|rollback, skill, proposal_id, before_sha256, after_sha256, before_content}` (store previous content inline; skills are small). `Rollback(entryID)` refuses if current sha != `after_sha256`.
  - Add `Locked bool yaml:"locked"` to `SkillMetadata`.
- Wiring: `service.go:saveSkillFromJudge` — if `out.SkillPatch` valid -> `skills.Propose`, else fall back to today's `proposeSkill` for `new_skill`.
- CLI (`cmd/skills.go`): `pando skills proposals [--status pending]`, `pando skills diff <id>`, `pando skills apply <id>`, `pando skills reject <id>`, `pando skills rollback <ledger-id>`. Apply never runs automatically.
- Tests: `internal/skills/proposals_test.go` (propose/apply/reject, stale base refused, non-unique old_string refused, locked/claude/catalog skill refused, ledger + rollback, rollback refused after a later edit); judge parse test with `skill_patch`; service test that a judge output with a patch creates a proposal and no learned rule.
- Acceptance: a judge output targeting an active project skill produces a pending proposal whose `pando skills diff` shows the exact change; `apply` changes the file and writes a ledger line; `rollback` restores it byte-for-byte.
- Risk: medium. Judge quality for exact `old_string`; mitigated by append mode and refusal on mismatch (proposal dropped with a debug log, never a fuzzy apply).

v1 out of scope: TUI/WebUI surfaces for proposals (Phase 4), any eval runner.

Rough size: P1 ~350, P2 ~450, P3 ~650 lines incl. tests.

## Later phases

### Phase 4 — review surfaces (TUI, WebUI, REST, MCP)
- REST `GET /api/v1/skills/proposals`, `GET .../{id}/diff`, `POST .../{id}/apply|reject`, `GET /api/v1/skills/usage`, `GET /api/v1/skills/ledger`; WebUI evaluator view gets a "Skill changes" tab (diff viewer, apply/reject, provenance link to source session); TUI evaluator page panel with `a`/`x`/`d`; MCP `pando_evaluator_skills` gains proposals. ACP: none. Risk low, size ~800.

### Phase 5 — skill lint and validation (G7)
- `internal/skills/lint.go`: description required and <= 1024 chars (warn > 300), name kebab <= 64, body > 500 lines / > 24k chars, references more than one level deep, `when-to-use` overlap between skills, incident-log shape (dense issue numbers/dates) in proposed text. Run on discovery (doctor), on `Propose` (reject proposals that introduce errors), and `pando skills lint [name]`. Deterministic.

### Phase 6 — trigger evals (G6)
- `pando skills eval-triggers <name> [--runs 3] [--model decision]`: read `evals/trigger-eval.json` (`[{query, should_trigger}]`), for each query run a single non-streaming completion with the real system prompt skill listing + the `skill` tool and `tool_choice` auto, record whether the first tool call is `skill{name}`; 3 runs, threshold 0.5; report precision/recall, per-query rate; write `evals/results/<ts>.json`. Uses the decision model ([[plan_decision_model_shared_config_relevance_filter]]) by default; user-invoked only, budget printed before running.
- Also report collisions: queries where another skill was loaded.

### Phase 7 — description optimisation as proposals
- `pando skills optimize-description <name>`: Claude skill-creator loop — stratified 60/40 split (fixed seed), up to 5 iterations, proposer sees train failures + attempt history (not test scores), best chosen by test score, result written as a Phase 3 proposal with `origin: trigger-eval` and the before/after scores in the rationale. Never applied automatically.

### Phase 8 — curator (deterministic) for learned rules and skills (G8)
- `pando skills curate [--dry-run default]`: report-only by default. Inputs: Phase 2 usage, learned-rule `success_rate`, lint. Outputs a markdown report `.pando/skills/reports/<date>.md`: never-used skills (> 30 days, grace for new), approved learned rules with low success, near-duplicate learned rules (existing word-overlap), learned rules that belong in a skill (task_type ↔ skill keyword overlap) → proposed as Phase 3 append patches ("promotion": an approved rule becomes a pitfall line in the governing SKILL.md; the rule file is then marked `promoted`).
- Change today's silent auto-reject (`pruneUnderperformingLocked`, `enforceSkillLimitLocked`) into a proposal (`status: pending-retire`) shown in review, or keep it but log it in the ledger — decision Q4.
- Optional LLM consolidation stays out (Hermes made it opt-in for cost and blast radius).

### Phase 9 — explicit `/refine` (G10)
- Slash command (TUI/WebUI/ACP) and `pando skills refine <session-id> [--focus]`: user-invoked judge-like pass over the current session using the Hermes ladder (patch active skill > add reference file > new skill) that only produces Phase 3 proposals (and new-skill drafts under `.pando/skills/proposals/new/<name>/SKILL.md`). Explicit, so not a per-turn call.

### Phase 10 — with/without-skill benchmark (optional, expensive)
- skill-creator style: `evals/<case>/` prompts + assertions, run in a sandboxed worktree with and without the skill (or old snapshot), grade with the judge model, aggregate pass rate/tokens/time. Only if Phase 6/7 prove valuable.

## Open questions
- Q1 (v1, non-blocking): proposals for global skills (`~/.pando/skills`) — store under `~/.pando/skills/proposals` or project? Recommendation: next to the target skill root, so global skills keep global proposals.
- Q2 (v1, non-blocking): keep keyword auto-activation once the `skill` tool exists? Recommendation: keep (cheap, deterministic, existing users rely on `when-to-use`); revisit after Phase 6 measures both.
- Q3 (v1, non-blocking): may proposals target `.claude/skills` in the project (repo-owned, Claude-compatible)? Recommendation: yes for project `.claude/skills` (versioned in the repo), no for `~/.claude/skills` (owned by Claude Code / synced).
- Q4 (later): auto-reject of approved learned rules on low success_rate contradicts "humans review". Recommendation: turn into a pending-retire proposal in Phase 8.
- Q5 (later): diff library — reuse an existing dependency if present, otherwise a minimal in-house unified diff.