# SKILL.md skills: loading, usage and reviewable patches

Pando discovers `SKILL.md` skills (Claude-compatible) from, highest precedence first:
`~/.pando/skills`, `<project>/.pando/skills`, `<project>/.agents/skills`, `~/.claude/skills`, `<project>/.claude/skills`
and any `skills.paths` entries of the configuration.

## How a skill is loaded

- **Listing**: every skill that is not `disable-model-invocation: true` appears in the system
  prompt under *Available Skills* with its description.
- **`skill` tool**: the model calls `skill {name, resource?}` to load a skill's full
  instructions (`SKILL.md` body) or a supporting file inside the skill directory. The tool is
  registered once when the agent is built, only for the coder and task agents and only when at
  least one model-invocable skill exists, so the tool list stays stable for prompt caching.
  Results are capped at 64 KB.
- **Keyword auto-activation**: skills with `when-to-use` (or `when_to_use`; whole-word matching) are still injected automatically when
  the prompt matches (source `auto`).

## Usage tracking

Each activation (source `auto` or `tool`) is stored once per session/skill/source in
`skill_activations`; `skill_stats` aggregates sessions, evaluated sessions and summed reward.
When the evaluator scores a session, every skill activated in it receives that reward.

```
pando skills usage [--json]     # sessions, evaluated sessions, mean reward, last use, never-used flag
pando evaluator doctor          # includes "N skills never used in the last 30 days"
```

## Reviewable skill patches

When a session used a skill, the evaluator's judge (same gated call, no extra LLM call) may
propose an exact edit to that skill (`skill_patch`) instead of a free-floating learned rule.
Nothing is written into the skill until you apply the proposal.

```
pando skills proposals [--status pending]   # list
pando skills diff <proposal-id>             # unified diff, rationale, source session
pando skills apply <proposal-id>            # refuses when the skill changed since the proposal
pando skills reject <proposal-id>           # never proposed again (also rejects learned skill ids)
pando skills ledger                         # applied changes
pando skills rollback <ledger-id>           # restore the previous content byte for byte
```

Proposals are files: `<project>/.pando/skills/proposals/<id>.md` for project skills
(`.pando/skills`, `.agents/skills` and `.claude/skills`) and `~/.pando/skills/proposals/<id>.md` for global
`~/.pando/skills` skills. The frontmatter holds the exact `old_string`/`new_string`, the
`base_sha256` of the skill, origin, source session and model; the body is the diff. Every apply or
rollback is appended to `.ledger.jsonl` next to the proposals directory, with the previous
content, so a rollback needs no VCS.

Rules enforced on propose and again on apply:

- never `~/.claude/skills`, never skills outside the project/user skill roots, never skills
  installed from the catalog (`catalog-lock.json`), never skills with `locked: true`;
- `old_string` must occur exactly once in the body (empty `old_string` appends to the end), may
  not touch the frontmatter, and the skill must still parse under the same name;
- an identical pending proposal is deduplicated, a rejected one is not proposed again;
- apply compares the file hash with `base_sha256`; on mismatch the proposal becomes `stale`.
  Rollback refuses if the skill was edited again after the apply.

An unusable patch is dropped (debug log) and the judge's `new_skill`, if any, becomes a learned
rule as before (`pando skills list`).

## Listing budget, resources and reloading

- The "Available Skills" listing in the system prompt is sorted by name and capped: each entry is at most
  250 characters (when-to-use is kept preferentially, up to 150), and the whole listing is about 8 KB. Skills
  beyond the budget are listed by name only; the `skill` tool can load any skill by name.
- The `skill` tool appends the skill's base directory and up to 50 bundled files (relative paths) after the
  SKILL.md body, so referenced scripts and assets can be read with the `resource` parameter.
- The skill manager re-reads a SKILL.md whenever its mtime or size changes and re-scans the discovery paths at
  most every 5 seconds when the listing is built. Applied or rolled-back patches therefore reach new sessions
  without a restart; the system prompt stays frozen inside a running session, but the `skill` tool always serves
  the current body.
- `pando evaluator doctor` reports pending SKILL.md patch proposals next to the learned-skill counts, and
  warns about correction patterns with a literal double backslash.
