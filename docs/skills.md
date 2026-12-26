# SKILL.md skills: loading, usage, reviewable proposals and self-improvement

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

## Proposal kinds

Every proposal is pending until a human applies it; nothing is applied automatically. The store
holds three kinds (`KIND` column of `pando skills proposals`):

| Kind | Target | Apply |
| --- | --- | --- |
| `patch` | an existing SKILL.md | exact `old_string`/`new_string` edit (above) |
| `new_skill` | `<project>/.pando/skills/<name>/SKILL.md` (must not exist) | writes the complete SKILL.md; rollback deletes it |
| `retire` | an approved learned rule (`.pando/skills/learned/<id>.md`) | sets the rule to `rejected` with the reason; rollback restores it |

A `new_skill` proposal holds a complete SKILL.md (front matter `name`, `description`, optional
`when-to-use`, then the procedure). Names are kebab-case, at most 64 characters; text that looks
like a credential is refused. Apply refuses (and marks the proposal `stale`) when a skill with that
name appeared meanwhile.

### Where new skills come from

1. **Recurring lessons (judge).** When the judge yields the same lesson (same task type, a rule that
   duplicates an existing learned rule) in `evaluator.newSkillMinSessions` distinct judged sessions
   (default 3, negative disables), the cluster is promoted into one `new_skill` proposal composed from
   the clustered rules and the judge's key points. No extra LLM call: it reuses the judge call that
   already ran. Clusters are tracked in `.pando/skills/learned/.recurrences.json`; a rejected rule
   never accumulates, and a rejected promotion is not proposed again.
2. **`skill_propose` tool (agent).** The coder agent can file a `new_skill` or a `patch` after a
   complex, repeated workflow. The tool only writes a pending proposal (origin `agent`).
3. **`/learning-finish`.** The closing turn of learning mode asks the agent to file reusable
   workflows with `skill_propose`.

## Learned-rule ranking by lift and retirement

Learned rules are ranked for injection by **lift**: mean reward of the sessions the rule was
injected in minus the mean reward of comparable sessions without it (same task type, or any for a
`general` rule; scored since the rule was first injected). The session's task type is stored with
its frozen rule set (`session_skill_injections.task_type`). Lift is trusted once both groups have at
least 5 scored sessions; the rule is then ranked on `baseline + lift` (Beta prior as before), and
until then on its absolute mean reward. `pando skills list` shows the `LIFT` column; the API returns
`lift` and `control_sessions`.

Rules are never rejected or evicted automatically any more. The evaluator's background sweeper
(primary instance, after each idle sweep) files a pending `retire` proposal (origin `sweeper`) for:

- an approved rule with a trusted lift of -0.10 or worse over at least 5 evaluated sessions, or,
  without a trusted lift, a mean reward below 0.30 and below its approval baseline by 0.10;
- the lowest ranked rules beyond `evaluator.maxSkills` (also checked right after an approval).

A pending retire proposal is not duplicated by later sweeps; a rejected one is not proposed again
while the rule file is unchanged.

## Reviewing proposals and giving feedback

| Surface | Review | Feedback |
| --- | --- | --- |
| CLI | `pando skills proposals\|diff\|apply\|reject\|rollback\|ledger` | - |
| TUI | `/proposals [diff\|apply\|reject <id>]`, palette "Skill Proposals" | `/good [note]`, `/bad [note]`, palette "Session Feedback" |
| Web UI | Self-Improvement > "Skill proposals" tab (diff, Apply/Reject), badge on the sidebar entry | thumbs up/down above the composer, `/good`, `/bad` |
| ACP | `/proposals [diff\|apply\|reject <id>]` | `/good [note]`, `/bad [note]` |

REST: `GET /api/v1/skills/proposals[?status=]` (`{proposals, pending}`),
`GET /api/v1/skills/proposals/count` (`{pending, new}`), `POST /api/v1/skills/proposals/seen`,
`GET /api/v1/skills/proposals/{id}`, `POST /api/v1/skills/proposals/{id}/apply` (409 when stale),
`POST /api/v1/skills/proposals/{id}/reject`. Feedback: `POST /api/v1/evaluator/sessions/{id}/feedback`.

When proposals were filed since you last listed them, a one-line hint ("N skill proposals pending -
/proposals") is shown when a new session starts (TUI new session or startup, Web UI empty chat, ACP
before the first prompt of a session). It is display-only and never added to the model prompt, so
the prompt of a running session stays frozen. Listing the proposals (or dismissing the Web UI hint)
marks them seen (`.pando/skills/proposals/.seen`).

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
