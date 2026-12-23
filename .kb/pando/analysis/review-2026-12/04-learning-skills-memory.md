# Pando review 04 — Learning, skills and memory (2026-12-23)

Scope: `internal/skills`, `internal/llm/tools/skill.go`, `internal/llm/agent/skill_tool.go`, `internal/evaluator/*`,
`internal/learning`, `internal/llm/agent/{learning_session,goal_*}.go`, `internal/llm/agent/memory_block.go`,
`internal/rag/{memory_enricher.go,kb/memory.go,kb/kb.go}`, remembrances tools, `internal/agentsmd`, context files.
Read-only review at jj/git HEAD `72b976bef`. Baseline docs read: `.kb/pando/analysis/skill-self-improvement-hermes-claude-2026-12.md`,
`changes/skill-self-improvement-v1.md`, `plans/skill_self_improvement_v2.md`, `changes/cache_stable_memory_injection.md`,
`analysis/grok-build-memory-pros-cons.md`, `docs/skills.md`. Owner decision EP-0008 (no per-user memory scope / auto-capture / Dream) respected:
nothing below re-proposes it.

Legend: **[V]** verified in code or in the local DB/files; **[G]** inference / guess, not measured.

---

## 0. Executive summary

The learning pipeline is well engineered at the unit level (frozen per-session injection, judge gating and budget, reviewable
proposals with ledger/rollback, usage telemetry), but **end to end it barely runs and its signals are weak**:

1. Evaluator is **off by default** [V] and, in this repo where it is on, the judge has run only during the 2026-09-29 backfill
   (28 judged sessions; 6 sessions scored since, 0 judged) [V, DB]. `skill_activations` = 0 rows ever, no proposals directory [V].
2. The **memory injection block is almost always empty or wrong** because of three compounding bugs in `GetMemoriesForInjection`:
   char budget counts full document content, the `memory` tag matches topic docs, and relevance is drowned by recency [V].
3. **Auto-activated SKILL.md bodies are injected into the system prompt per turn** — cache-hostile and the instructions vanish
   on the next turn [V]. Plus the memory block is *prepended* before the static system prompt, killing cross-session prefix caching [V].
4. The judge is asked to write `old_string` patches **without being shown the SKILL.md text** [V] → patches degrade to appends.
5. Repo skills under `.agents/skills` are never discovered (not a default path; config typo `./agents/skills`) [V].

---

## 1. End-to-end trace: run → evaluation → proposal → review → next session

| Step | Code | Status |
|---|---|---|
| Session finishes | `session.MarkCompleted` from `EndSession` (`internal/session/session.go:411`), TUI switch/exit (`internal/tui/tui.go:232`, `cmd/root.go:368`), ACP close (`internal/mesnada/acp/agent.go:829`), idle sweeper (`internal/evaluator/sweeper.go`, 30 min, leader only) | Works [V] |
| Guard | `evaluate` skips if score exists (`service.go:384-390`), <2 user turns, subagent | **Once scored, never re-scored** when the session continues [V]. TUI scores a session as soon as the user switches away if not busy (`tui.go:224-233`) → a 2-turn snapshot is final; turns 3..N never contribute [V]. |
| Reward | `reward.go:calculateReward`, no LLM | Heuristic: regex corrections, tokens vs baseline, tool errors, cancels, repeats, turns, end state, explicit feedback [V]. |
| Judge gate | `shouldJudge` (`service.go:522`): ≥4 user turns AND reward ≥0.8 or ≤0.3; daily 20 calls/200k tokens | Works; but see 1.1 [V]. |
| Judge call | `judge.go:EvaluateWithUsage`, `WithMaxTokens(1024)` (`judge.go:172`), no JSON mode, lenient parse | Reasoning models can burn the 1024 budget and return no JSON → silently `confidence 0` [G]. |
| Proposal | `saveSkillFromJudge` (`service.go:1101`): confidence ≥0.7; `skill_patch` → `skills.ProposalManager.Propose`, else `new_skill` → `.pando/skills/learned/<id>.md` pending | Works [V]. |
| Review | learned rules: CLI, REST, WebUI, TUI. Patch proposals: **CLI only** (`cmd/skills_proposals.go`) | Desktop/WebUI users never see patch proposals [V]. Doctor does not mention proposals [V]. |
| Next session | learned rules: `prompt/builder.go:202-223` → `SessionSkills` frozen per session (≤10, `task_type = X OR general`, `ORDER BY success_rate DESC`) | Works, cache-safe [V]. |
| | applied SKILL.md patch: `SkillManager.LoadAll` only at startup (`app.go:1542`); bodies cached in LRU | **Applied patch only takes effect after restart** [V]. |

### 1.1 Evidence from this repo's DB (`.pando/data/pando.db`, read-only) [V]
- `session_scores`: 271 rows, 265 from the 2026-09-29 backfill, 6 since (last 2026-11-19); judged: 28, all on 2026-09-29.
- `skill_library`: 4 rows (2 active); all 4 learned files created 2026-09-29. `skill_activations`: 0. `skill_stats`: 0. No `.pando/skills/proposals/`.
- `prompt_templates`: 0; no `.pando/prompts/variants` anywhere → UCB variant selection is inert (dead in practice).
- Caveat: the owner develops Pando mostly from Claude Code, so local Pando usage is low; this proves the pipeline is idle here, not that it is broken elsewhere.

### 1.2 Reward signal problems
- **Correction patterns in `.pando.toml` are dead** [V]: they are TOML literal strings with doubled backslashes
  (`'(?i)\\bno[,.]?\\b'` → regex `\\b` = literal backslash + `b`). Parsed with `tomllib`: values contain `\\b`. They never match,
  `isLegacyBareNegation` (`reward.go:75`) does not catch them either. Success component is always 1.0 in this project.
  Present since at least 2026-09-30 in history. Whether Pando's config writer produced the doubling is unverified [G]; worth a round-trip test.
- `success_rate` of learned rules = mean session reward of sessions where they were injected — no baseline/counterfactual.
  A rule injected into every `general` session converges to the global mean; `pruneUnderperformingLocked` (<0.3 after 5 evals)
  mostly punishes rules that happened to co-occur with hard sessions [V logic, G effect].
- New approved rules start at `success_rate 0.0` (migration default) and are ranked last (`ORDER BY success_rate DESC`, LIMIT 10)
  → with >10 rules for a task type a newly approved rule can starve and never gather evals [V].
- Task taxonomies differ: injection uses `ClassifyTask` regex (`debug|refactor|explain|test|code|search|…`) while the judge labels
  `code|refactor|debug|explain|general` → rules never land in `test`/`search` [V].
- Goal runner outcomes (`goal_evaluator.go`: explicit `GOAL COMPLETED/BLOCKED`, regex self-report, English only) are not fed to the
  evaluator although they are the strongest available success signal [V]. Completion also trusts the model's own claim ("successfully implemented") at 0.82 confidence [V].

## 2. Skill generation quality vs state of the art

| Aspect | Anthropic Agent Skills / Claude Code | Hermes | Pando |
|---|---|---|---|
| Activation | model judgment over `description` via Skill tool | `skill_view` | `skill` tool (v1) + keyword router on `when-to-use` [V] |
| Listing cost | capped (≈1% ctx, 1536 chars/entry, least-used dropped) | `index_desc_limit` 60 chars | **uncapped**: 52 skills ≈ 29 KB frontmatter ≈ 7k tokens [V count, G tokens] |
| Skill body result | includes base directory → scripts/references usable | path known | body only; no base dir, no resource list (`tools/skill.go:Run`) [V] |
| Paths | `.claude/skills`, plugins | `~/.hermes/skills` | `~/.pando`, `.pando`, `~/.claude`, `.claude`; **not `.agents/skills`** (`discovery.go:14`) [V] |
| Frontmatter | `when_to_use` (underscore) | – | only `when-to-use` (hyphen, `types.go:19`) → Claude Code skills' `when_to_use` ignored [V] |
| Improvement source | human-driven, eval loop | background review fork with read-before-write | post-session judge, 1 call, no skill text shown [V] |
| Lessons-not-logs guidance | best-practices doc | `_LESSON_LAYER_BLOCK`, `_DO_NOT_CAPTURE_BLOCK` | only inside `{{if .ActiveSkills}}` (`judge.go:61`) → the common `new_skill` path has none [V] |
| Review | proposal cards | staged pending + diff | pending files + diff + ledger (CLI) [V] |
| Curation | `/skill-doctor` | deterministic curator | none (plan Phase 8) [V] |

Key quality defects:
- **Judge cannot patch accurately** [V]: `JudgeMeta.ActiveSkills` carries name+path only; the prompt demands a verbatim `old_string`.
  For auto-activated skills the body is in the system prompt, not in the transcript; for tool-loaded skills it is a tool result that
  `transcriptChunks` truncates and the head/tail cap may elide. Expected result: mostly empty `old_string` = append-at-end patches,
  exactly the "UPDATE: …" appendix shape Hermes forbids [G effect].
- The judge prompt asks for a rule from *one* session ("if you identify a recurring pattern") while only seeing one session [V]; the 4 learned
  rules on disk show it: two are incident-specific (`lspci` piping, "system info" commands) [V].
- **Repo skills not loaded** [V]: `.pando.toml:560` `Paths = ['./agents/skills']` (missing dot); `using-jj` and `pando-doc` (with `evals/trigger-eval.json`) are invisible. Classify would also refuse to patch them (outside roots).
- `ModelInvocableNames()==0` at agent build → no `skill` tool for the agent's lifetime; skills added later need a restart [V].

## 3. Memory: what is injected each turn, cost, cache, retrieval, staleness

### 3.1 Per-turn system-prompt composition (`agent.go:createAgentProvider`/`buildSystemMessage` ~3680-3760) [V]
Rebuilt **every turn**: `<memories>` block (frozen per session, in-process map) **prepended** → base templates → context file
(one of AGENTS.md/PANDO.md/CLAUDE.md, read from disk each turn) → skills listing → auto-activated skill bodies → session policies
(superpowers/learning/caveman/ponytail) → learned rules (frozen) → persona/non-interactive.

Approximate injected size here [G]: skills listing ~7k tok, AGENTS.md 7 KB ≈ 1.8k tok, learned rules ≤ ~0.3k, memories ≤ 500-2000 chars.

### 3.2 Cache stability
- Auto-activated skill bodies change with each user prompt (`agent.go:3375-3387`) → system prompt changes → full history cache miss
  on the turns where the match set changes; the skill also disappears on the next turn [V]. Already flagged as "not addressed" in
  `cache_stable_memory_injection.md`. (In this install no skill has `when-to-use`, so it does not fire here [V]; it does for catalog skills that use it.)
- `<memories>` is prepended **before** the static prompt [V]: the static ~10k+ token prefix differs per session, so it can't be shared
  across sessions/subagents (tools block still cached). Moving the block after the static sections (or into the first user message) keeps a reusable prefix [G magnitude].
- Frozen memory block lives in a process map (`memory_block.go:36`); restart, another process (ACP vs TUI vs serve) or the 512 reset rebuilds it,
  possibly different → one miss each [V]. Learning-mode state is also process-bounded (`learning.go:37`) — after restart the policy silently disappears [V].
- The live cache gain of US-0036 was never measured (doc says so) [V].

### 3.3 Retrieval quality of the memory block — three bugs in `internal/rag/kb/memory.go` [V]
1. **Budget on raw content** (`memory.go:501`): `total += len(r.Document.Content)`; on overflow `cutoff = i` and break. Lines are rendered at
   ≤200 runes, but the budget uses full content. This repo: `MemoryContextMaxChars = 500`, `MaxItems = 3`; 22 of 24 "memory" docs are >500 chars →
   if the top hit is one of them the block is **empty**. With the init default (2000) any 15-30 KB doc in first place also empties it.
2. **Tag conflation** (`memory.go:367`): search filters `Tags: ["memory"]`, which matches any KB doc tagged with the *topic* "memory"
   (e.g. `grok-build-memory-survey.md` 31 KB, plans, `.pmngr` stories). Only ~5 of the 24 are real `remember` memories (`memory/…` paths).
   Should filter by `source`/`memory_key`/`file_path LIKE 'memory/%'`.
3. **Score scale** (`memory.go:397`): `0.6*r.Score + 0.3/(age+1) + 0.1*hits` with `r.Score` = RRF (`kb.go:1273`, k=60 → ≈0.016-0.033).
   Relevance contributes ≤0.02, recency of a doc updated today 0.3 → ranking ≈ recency. KB sync bulk-rewrote `updated_at` (2026-09-18) so recency is noise too.
4. Also: semantic leg does **not** set `ExcludeOutdated` (pinned leg does) → `kb_mark_outdated` memories still injected [V]. Tag filter is post-fusion over
   top `limit*5*3` chunks of 9,029 KB chunks → real memories frequently fall outside the candidate set [V structure, G frequency].
- Staleness: no date shown in memory lines; TTL extension on injection hit (documented in pros-cons fact 3) [V].

### 3.4 AGENTS.md
- Only the working-dir root; exclusive family AGENTS.md > PANDO.md > CLAUDE.md (`config.go:2375`) → here CLAUDE.md is skipped (same content, fine) [V].
- No hierarchy (parent dirs / nested subdir AGENTS.md like Codex; CLAUDE.md tree + `@imports` + path-scoped rules like Claude Code), no global user file, no size cap [V].
- `/improve-agents-md` (`internal/agentsmd`) is a one-shot prompt; fine.

### 3.5 Long sessions: paged + semantic history (owner question)
- Already exists [V]: `session_history` tool (`internal/llm/tools/session_history.go`, `internal/session/history/sqlite.go`): FTS5 search over the
  current session incl. compacted messages, `[compacted]` markers, read-around by `message_id`, output capped to ¼ of remaining context; recall
  `contextStrategy` footer points to it.
- Gaps: lexical only (paraphrases, Spanish/English mixing, "the error we saw earlier" miss) [V lexical, G misses]; no cross-session variant
  (only KB/events tools) [V]. Recommendation: add an optional semantic leg (embed only messages behind the compaction boundary, lazily, at
  compaction time, reuse the KB embedder; RRF with FTS). Value is highest after compaction and on ≥200k windows (context rot); without
  compaction on short sessions it is low. Keep it a tool (no per-turn retrieval) to preserve cache. [G value]

## 4. Performance cost

| Item | Cost | Notes |
|---|---|---|
| Reward | 0 LLM, 1 msg list + few queries per session | fine [V] |
| Judge | ≤20 calls/day, ≤~7k in + ≤1k out each | defaults to **coder model** when unset (`config.go:6019 ensureEvaluatorDefaultModel`) → Opus-class judge [V]; recommend small model |
| Context trimmer | +1 LLM call/new session | off by default [V]; overlaps with deferred tool loading — candidate for removal [G] |
| Memory block | 1 embed + hybrid search on first turn per session/process | cheap, but useless today (3.3) [V] |
| Context enricher | per-turn KB+code+events searches (`ContextEnrichmentEnabled=true`, agent-loop on here) | per-turn embeddings; not in my scope to measure [V config] |
| System prompt rebuild | every turn: disk read of context files, skill metadata format, DB-cached learned rules | negligible CPU; cache effects in 3.2 [V] |
| Usage recorder | 1 insert per activation | fine [V] |

## 5. Prioritized improvements

### P0
1. **Fix memory injection** (`internal/rag/kb/memory.go:360-505`): budget on the rendered line (`formatMemoryLine`) and *skip* (continue) oversized
   items instead of truncating the list; select memories by `source`/`memory_key`/`memory/` path prefix (use `SearchOptions.PathPrefix`) not by topic tag;
   set `ExcludeOutdated: true`; normalize RRF (rank-based or min-max) before mixing with recency, or drop recency to a tie-breaker. Add a test with a
   600-char top memory and a topic doc tagged `memory`.
2. **Stop injecting auto-matched skill bodies into the system prompt** (`agent.go:3375`): append them once as a reminder to the *user message* of that
   turn (persisted in history → cache-stable, instructions survive), or only emit "Relevant skill: X — call `skill`". Same treatment for session policies toggled mid-session.
3. **Show the skill text to the judge** (`skill_patches.go:activePatchableSkills` → `JudgeMeta`): include the SKILL.md body (capped, e.g. 2k tokens) for
   ≤2 active skills; reject append-only patches unless the rationale says "new section". Move the lessons-not-logs / do-not-capture block out of the
   `{{if .ActiveSkills}}` guard so `new_skill` gets it too (`judge.go:61`).
4. **Fix discovery**: add `.agents/skills` (and `~/.agents/skills`) to `DiscoveryPaths` and to `ProposalManager.Classify` roots; fix `.pando.toml` `Paths = ['./agents/skills']`.

### P1
5. Re-evaluate continued sessions: store `message_count` at scoring; let the sweeper re-score (`Rescore`) when the session grew by ≥N user turns, and judge again if it becomes decisive. Do not score on TUI switch before ≥4 user turns.
6. Fix/validate correction patterns: detect patterns containing `\\b` at load and warn in `pando evaluator doctor`; migrate this repo's config to the new defaults; add a config round-trip test for regex strings.
7. Judge robustness: `WithMaxTokens` ≥4096 or reasoning-effort low, JSON/structured output where the provider supports it, record parse failures in `lastJudgeErr`; default judge to the configured small/decision model instead of the coder model.
8. Move `<memories>` after the static system sections (or into the first user message) and persist the frozen block per session in DB (like `session_skill_injections`). Measure cache-read tokens before/after (procedure already in the US-0036 doc).
9. Proposal surfaces: REST + WebUI/TUI panel for patch proposals, doctor line "N pending proposals", and `SkillManager` reload (or per-skill cache invalidation) on Apply/Rollback.
10. Skill tool output: prepend `Base directory: <dir>` and list of resource files; cap description length in the listing (~250 chars) and total listing (~1-2% ctx), dropping least-used (data exists in `skill_stats`).

### P2
11. Learned-rule ranking: start new rules at the task-type mean reward (or use UCB already in the code base) instead of 0.0; compare rule reward against sessions of the same task type without the rule; turn silent auto-reject into a `pending-retire` proposal (plan Q4).
12. Unify task taxonomy between `ClassifyTask` and the judge.
13. Feed goal-runner outcomes (completed/blocked/stalled, iterations) and explicit `/feedback` into reward; add Spanish patterns to `goal_evaluator.go`.
14. Accept `when_to_use` alongside `when-to-use`; match on word boundaries in `router.go` (substring `strings.Contains` makes "test" match "latest").
15. Persist learning-mode state per session (DB) so it survives restarts.
16. AGENTS.md: support nested AGENTS.md (nearest-to-file wins, Codex style) loaded on demand when the agent reads files in that subtree, plus a size cap/warning.
17. `session_history`: optional semantic leg for compacted messages (see 3.5).
18. Remove or fold the context trimmer into deferred tool loading; drop the UCB variant machinery from docs/UI unless someone authors variants.

## 6. Verified facts vs guesses (summary)
Verified: items in §1 table, §1.1 DB counts, §1.2 patterns/ranking/taxonomy, judge prompt guard and 1024 tokens, skill tool output, discovery paths and config typo,
per-turn skill injection, memory prepend, memory.go budget/tag/score/outdated issues, KB contents (24 `memory`-tagged docs, 9,029 chunks), `session_history` FTS5-only, evaluator default off, judge default = coder model.
Guesses: token sizes of listing/prompts, frequency with which memories are crowded out, judge patches degrading to appends in practice, reasoning-model JSON truncation, cache-savings magnitude, value of semantic session search.
