---
created_at: 2026-12-08T21:07:22.127510546Z
updated_at: 2026-12-08T21:07:22.127510546Z
tags:
    - analysis
    - skills
    - self-improvement
    - evaluator
    - hermes
---
# Skill self-improvement: Hermes delta, Claude's mechanism, Pando gaps (2026-12-08)

Follow-up to the May analysis [[analysis/hermes-agent-self-generated-skills-analysis.md]] and [[analysis/hermes-agent-self-generated-skills-analysis-technical.md]]. Pando state: [[pando/docs/self-improvement-system-analysis.md]], [[pando/changes/evaluator-reviewable-skills.md]], [[pando/analysis/self-improvement-status-2026-09.md]], [[pando/skills/how-to-create-skills.md]]. Principle: [[decision_no_user_memory_scope]] (no per-turn LLM calls, no unreviewable prompt mutation, repo files are the source of truth, humans review). Plan derived from this doc: [[pando/plans/skill_self_improvement_v2.md]].

Hermes source: /www/MCP/Pando/hermes-agent at 5d956de99b (2026-12-08). Claude sources: local skill-creator plugin (`~/.claude/plugins/marketplaces/claude-plugins-official/plugins/skill-creator/skills/skill-creator`, plus a newer synced copy under `~/.claude/skills/synced/*/skill-creator`), public docs (platform.claude.com agent-skills best practices, code.claude.com skills and memory pages, Anthropic engineering blog on Agent Skills).

## 1. Hermes: what changed since May 2026

The core loop is the same (post-turn background review fork + curator), but it was hardened heavily. The review code moved out of `run_agent.py` (now 1627 lines) into dedicated modules.

### 1.1 Background review (`agent/background_review.py`, created 2026-05-16, 129 commits)
- Prompts now live here: `_SKILL_REVIEW_PROMPT`, `_MEMORY_REVIEW_PROMPT`, `_COMBINED_REVIEW_PROMPT`, sharing three blocks:
  - `_LESSON_LAYER_BLOCK`: "lessons, not logs". Procedure first; a pitfall = generalizable rule + one clause of WHY; no PR/issue numbers, dates or quoted chat; the same lesson twice is ONE rule; do not restate AGENTS.md or tool schemas; always-on rules in SKILL.md, depth in topical `references/<topic>.md` (never per-incident files); fix wrong sentences in place, no "UPDATE: actually" appendices.
  - `_DO_NOT_CAPTURE_BLOCK`: never persist environment-dependent failures, negative claims about tools ("X is broken"), transient errors, one-off narratives, or unresolved failures dressed up as a workflow.
  - `_MEMORY_ROUTING_BLOCK`: USER.md vs MEMORY.md, one fact in one store, grounded facts only.
- Preference ladder unchanged (patch loaded skill > patch umbrella > add support file > new class-level skill), now with **read-before-write enforced** by `skill_manage` (a fresh `skill_view` in the review turn is required before patching).
- Fork safety: dispatch-side tool whitelist `_review_tool_whitelist` (skills toolset + read-only `read_file`/`search_files`; memory tool only when a memory review was due, #105921); configurable `auxiliary.background_review.extra_tools`; cache-parity fork (`build_cache_parity_fork`) so the review reuses the parent's prompt cache; input budget derived from the fork's context window (`_REVIEW_MAX_INPUT_TOKENS_CAP` 600k, fraction 0.75); aux-model routing for the review (2026-06-22); auto-deny approvals and secret prompts in the fork.
- Triggers (`agent/review_signals.py`, 2026-11-13): two counters, `memory.nudge_interval` (user turns, default 10) and `skills.creation_nudge_interval` (tool-calling iterations, default 10; `skill_review_due`). No review for delegated children, cron, or finite gateway turns (2026-09-27). Signals exposed read-only to plugins via `post_llm_call`.
- `agent/review_idle_queue.py` (2026-09-01): on local GPU runtimes reviews are deferred until the machine is idle (15 s settle, max age 30 min, newest snapshot per session wins).
- `/refine [focus]` (2026-08-05, `hermes_cli/cli_commands_mixin.py:_handle_refine_command`): the same review on demand, marked attended. `/review` (`agent/review_engine.py`) is a separate independent reviewer subagent for work products, not skills.

### 1.2 Write approval: staged, reviewable skill writes (`approval/write_approval.py`, gate added 2026-06-09, module 2026-12-01)
- `skills.write_approval: true` (and `memory.write_approval`) makes every `skill_manage` write **staged** under `~/.hermes/pending/skills/<id>.json` instead of committed, from foreground or background origin.
- `/skills pending | diff <id> | approve <id|all> | reject <id|all> | approval on|off`. `skill_pending_diff` renders a unified diff against the current file (folding batch ops in order; `_fold_patch` runs the same matcher the apply path uses, so the preview cannot show a patch that would fail).
- Replay via `tools/skill_manager_tool.py:apply_skill_pending` (bypasses the gate, keeps the security scan for background-origin writes).
- Default is still `false` (write freely). This is the Hermes feature closest to Pando's principle.

### 1.3 Provenance, ledger, locks, guards
- `tools/skill_provenance.py`: ContextVar write origin `foreground` vs `background_review`, plus attended/unattended. Curator only curates skills the review fork created (`created_by: agent`); `/learn` creates `created_by: learn`.
- `tools/skill_ledger.py` (2026-08-16): append-only `~/.hermes/skills/.curator_ledger.jsonl`, one entry per mutation `{id, ts, actor: curator|agent|user, action, skill, evidence{absorbed_into, session}, before[], after[]}` with per-file sha256 manifests and content-addressed blobs; `hermes curator ledger`, `hermes curator rollback <entry-id>` (single-edit rollback, fails closed). Size-bounded (5 MB) with dedup compaction.
- `agent/curator_backup.py`: tar.gz snapshot before mutating curator passes; whole-tree rollback.
- `tools/skill_lock.py` (2026-11-01): `hermes curator lock <skill>`; every agent write path (skill_manage, write_file, patch, terminal heuristics) refuses locked skills. Pinned = no auto-transition/delete; locked = no agent edits at all.
- `tools/skill_manager_guards.py`, `skill_manager_scan.py` (2026-11-13): background-review writes are always security-scanned and only findings the write introduces block it.
- `tools/skill_manager_batch.py` (2026-08-28): atomic multi-op `operations[]` (max 20) with cross-skill rollback.
- `tools/skill_linter.py` (2026-08-08): advisory lint on create/patch: description length (index truncates to `skills.index_desc_limit`, default 60 chars, configurable since 2026-11-20), `incident-log-shape`, `references-sprawl` (>60 files), `oversized-body` (>~24k chars). Warn only.
- `tools/skillevaluator_scan.py`: advisory NVIDIA SkillEvaluator Tier-1 scan on hub installs.

### 1.4 Usage telemetry (`tools/skill_usage.py`)
- Sidecar `~/.hermes/skills/.usage.json` per skill: `use_count`, `view_count`, `patch_count`, `patch_generation`, `last_reused_patch_generation` (detects "reused after patch"), timestamps, `state` (active|stale|archived), `pinned`, `created_by`, `first_seen_at`. Bundled/hub skills excluded.

### 1.5 Curator (`agent/curator.py`)
- Deterministic `apply_automatic_transitions`: stale after 14 days, archive after 30 (was 90 until 2026-09-12); pinned, locked and cron-referenced skills skipped; never-used skills get a grace floor; archive = move to `.archive/` (never delete). Runs every 7 days when idle >= 2 h.
- LLM consolidation (`CURATOR_REVIEW_PROMPT`, umbrella-building, prefix clusters, `absorbed_into` required on delete, structured YAML summary) is **opt-in since 2026-06-17** (`curator.consolidate: false`); `--dry-run` produces the report without mutating. `prune_builtins` default off (2026-09-19). Per-run `REPORT.md`, `post_curator_run` plugin hook, `hermes curator adopt` for unmanaged skills, archive TTL purge (explicit only).

### 1.6 Other
- `/learn` (`agent/learn_prompt.py`): user-initiated skill authoring from sources (dirs, URLs, "what we just did") with hard authoring standards (description <= limit, counted).
- `/journey` learning graph (`agent/learning_graph.py`, `learning_mutations.py`): skills and memory as nodes, user edit/delete (delete = archive).
- No trigger-eval / description optimisation loop and no with/without-skill benchmark exist in Hermes; quality control is prompt shape + lint + curator.

Takeaway: Hermes still mutates autonomously by default, but has converged on the safety rails Pando needs: staged diffs with approve/reject, provenance, per-mutation ledger with rollback, locks, read-before-write, and deterministic (no-LLM) pruning with LLM consolidation opt-in.

## 2. Claude (Anthropic) mechanism

- **Format and progressive disclosure.** Frontmatter `name` (<= 64, kebab) and `description` (<= 1024, what + when, third person). Level 1 metadata always in context; Level 2 SKILL.md body loaded on trigger (< 500 lines); Level 3 `scripts/`, `references/`, `assets/` on demand, references one level deep. Claude Code adds `when_to_use`, `disable-model-invocation`, `user-invocable`, `allowed-tools`, `paths`, `context: fork`, etc.; listing capped (1,536 chars per entry, 1% of context, least-used dropped first).
- **Triggering is model judgment over the description**, via a `Skill` tool call. No keyword router. Descriptions should be "a little pushy" because models undertrigger.
- **No autonomous skill mutation.** Skills change only through human-driven authoring: skill-creator, the "Claude A / Claude B" iteration in the best-practices doc, or the user. Auto memory (`~/.claude/projects/<p>/memory/MEMORY.md` + topic files, 200 lines / 25 KB loaded) is the only self-written store and holds facts/preferences, not procedures. The `learn` skill installed locally is a tutoring skill, unrelated to self-improvement. claude.ai skill-creator delivers changes as `propose_skills` / `save_skill` proposal cards the user confirms.
- **skill-creator eval loop** (SKILL.md, `agents/grader.md`, `agents/comparator.md`, `agents/analyzer.md`, `references/schemas.md`, `scripts/*`):
  1. Capture intent from the conversation (steps, tools, user corrections), draft SKILL.md.
  2. 2-3 realistic test prompts (legacy `evals/evals.json`; newer `evals/<case>/{prompt.md, case.yaml, graders/NN-*.md}` layout read by `claude plugin eval`, grader types llm, regex, file_exists, tool_used, tool_order, baseline).
  3. Run with-skill and baseline (no skill for new skills; snapshot of the old skill when improving) per iteration in `<skill>-workspace/iteration-N/`, capturing tokens and duration.
  4. Grader writes `grading.json` (`expectations[{text, passed, evidence}]`, `summary.pass_rate`), burden of proof on the assertion, and critiques weak assertions.
  5. `aggregate_benchmark` -> `benchmark.json` (mean, stddev, min, max, delta for pass rate, time, tokens); analyzer flags non-discriminating assertions and high variance.
  6. Human review viewer -> `feedback.json`; improve by generalising (no overfitting), keeping lean, explaining the why (all-caps MUST is a smell), bundling scripts every run re-wrote. `history.json` tracks version, parent, won/lost/tie.
  7. Optional blind A/B comparator + unblinded analyzer with improvement suggestions.
  8. **Description optimisation**: 20 queries (8-10 should-trigger, 8-10 near-miss should-not), user-reviewed; stratified 60/40 train/test (seed 42); 3 runs per query, threshold 0.5; trigger detected by observing the actual skill-load tool call in the stream; `improve_description.py` sees failures and full attempt history but not test scores; max 5 iterations; best picked by test score; user applies it.
- **Quality tooling**: `quick_validate.py` (frontmatter allowlist and limits), `claude plugin validate`, `claude plugin eval` (CI gating, `tool_used: Skill` grader), `/skill-doctor` (per-skill context cost, never-invoked skills, disable suggestions).

## 3. Pando today (code, not docs)

### 3.1 Skills system (`internal/skills`)
- `discovery.go:DiscoveryPaths/ConfiguredDiscoveryPaths/DiscoverSkills`: `~/.pando/skills`, `.pando/skills`, `~/.claude/skills`, `.claude/skills` + `skills.paths`; first name wins.
- `types.go:SkillMetadata` has `description`, `when-to-use`, `when-not-to-use` (parsed but unused by the router), `disable-model-invocation`, etc.
- `manager.go:SkillManager` loads metadata at Level 1, `GetInstructions`/`GetResource` lazily, LRU cache of 20 bodies.
- Activation: `router.go:MatchSkillToPrompt` is the **only** activation path. It does substring / all-significant-words matching on `when-to-use` against the user prompt; a skill without `when-to-use` never activates. Called from `context.go:ContextManager.ShouldActivate` -> `internal/llm/agent/agent.go:prepareProvider` (~l.2935), which injects the body into the system prompt for that turn (`prompt.InjectSkillInstructions`) and publishes `extevents.SkillActivated(..., "auto")` (extension bus only, not persisted).
- `prompt.InjectSkillsMetadata` lists name + description + when-to-use, but there is **no model-facing tool to load a skill** (only `design_skills` for design templates). Claude-style skills (description only, e.g. `.agents/skills/using-jj/SKILL.md`) are listed but can never be loaded.
- `evals/trigger-eval.json` files exist (`.agents/skills/{pando-doc,using-jj}/evals/`) and the how-to doc recommends them, but **no code reads them**.
- No usage telemetry, provenance, ledger, lock, lint or validation beyond YAML parsing. TUI "Skills" command only lists metadata.

### 3.2 Learned skills (`internal/evaluator`)
- `judge.go:defaultJudgePrompt` may return `new_skill`: "a 1-2 line instruction rule". `service.go:saveSkillFromJudge` -> `learned_skills.go:proposeSkill` writes `.pando/skills/learned/<id>.md` (frontmatter id, title, status, task_type, confidence, source_session, judge_model, created) when confidence >= 0.7 and word-overlap dedupe (> 0.70) passes.
- Review: `ReviewSkill`, `pando skills list|approve|reject` (`cmd/skills.go`), REST `/api/v1/evaluator/skills`, WebUI and TUI panels.
- Injection: `SessionSkills` frozen per session (`session_skill_injections`), up to `maxInjectedSkills` = 10 approved rules; `success_rate` from session rewards; `enforceSkillLimitLocked` (MaxSkills) and `pruneUnderperformingLocked` (eval_count >= 5 and success_rate < 0.3) **auto-reject** approved rules (status-only mutation, no human in the loop).
- The judge transcript does not say which SKILL.md skills were active, and the judge cannot target one.

### 3.3 Gaps

| # | Gap | Hermes / Claude reference |
|---|---|---|
| G1 | No model-invoked skill loading; description-only skills dead; keyword router is the only trigger | Claude `Skill` tool; Hermes `skill_view` |
| G2 | No persisted skill usage (activation, source, session) -> no stale detection, no reward attribution for SKILL.md skills | Hermes `.usage.json`; `/skill-doctor` |
| G3 | Learning only produces new free-floating 1-2 line rules; never improves an existing SKILL.md (the preferred action in both ecosystems) | Hermes ladder (patch loaded skill first); skill-creator improve loop |
| G4 | No reviewable diff/patch artefact, no base-hash staleness check, no ledger/rollback | Hermes `write_approval` pending + `skill_pending_diff`, `skill_ledger` |
| G5 | No ownership/lock: nothing prevents proposals against `~/.claude/skills` or catalog-installed skills | Hermes provenance tiers, `skill_lock` |
| G6 | No trigger evals despite files existing; no description optimisation | skill-creator `run_eval`/`run_loop` |
| G7 | No lint/validation (description length, body size, incident-log shape) | Hermes `skill_linter`; `quick_validate.py` |
| G8 | No curation: learned rules accumulate; dedupe only at proposal time; auto-reject is silent | Hermes curator (deterministic prune, opt-in consolidation, dry-run report) |
| G9 | Judge prompt has no "lessons not logs" / "do not capture" guidance; risk of negative tool claims hardening | Hermes `_LESSON_LAYER_BLOCK`, `_DO_NOT_CAPTURE_BLOCK` |
| G10 | No explicit user-invoked review (`/refine`-like) of the current session into proposals | Hermes `/refine`; Claude "capture this pattern as a skill" |

Strengths to keep: reviewable files as source of truth, frozen per-session injection (prompt-cache safe), judge gating and daily budget, success_rate from rewards, doctor.