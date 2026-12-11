---
created_at: 2026-12-11T20:15:33.30654748Z
updated_at: 2026-12-11T20:15:33.30654748Z
tags:
    - pando
    - analysis
    - compaction
    - context
    - session-search
    - harness
---
# Compaction vs session-history recall (2026-12-11)

Question (owner): replace lossy auto-compaction with chunked/RAG search over the session history plus a persistent goal/todo reminder? Test it behind a config flag.

## Reference harnesses (surveyed 2026-12-11)
- **Hermes** (`/www/MCP/Pando/hermes-agent`): `session_search` tool (FTS5 BM25 over messages, modes discovery/search-in-session/scroll/read/browse, `role_filter` incl. tool output). Still compacts (threshold 0.50, >=0.75 for <512k windows, lean tail 2.5% window, 10k-25k). Summary has verbatim user messages, regex "Anchor Index" (SHAs, PRs, paths, errors) and a "Context Recovery" footer with the exact `session_search(...)` call; todo list re-injected verbatim. Eval `evals/compaction` SCORECARD-2026-08-15: recall no-compaction 96.7%, old default 45.8% (162k), lean 40.0% (49k), **lean + one search lookup 68.3% (49k)**; anchor index alone 23% -> 60% on one transcript.
- **OpenCode**: `opencode.session.search` / `opencode.session.read` (FTS5 contentless, triggers, message unit, no tool output), flag `sqlite_fts`; compaction keeps 15% free, background precompute, verbatim tail; summary template Objective/Requirements/Decisions/Work State/Next Move; does NOT tell model history is searchable.
- **grok-build**: compaction mode `Segments` default: verbatim `compaction/segment_N.md` + `INDEX.md`, summary hint tells model to read/grep them; threshold 85%; re-injects goal/last query, todos, edited paths, running tasks/subagents, latest agent message.
- **Claude Code**: summary ends with path to full transcript JSONL for Read/Grep; re-attaches recent files, plan, skills, async agents; todo reminders periodic.
- **crush**: plain summary, todos appended to summary prompt, empty-todo reminder each turn, no pointer back.
- Anthropic guidance: context editing (prune stale tool results), compaction (near limit), memory (cross-session) — "many long-running agents use all three".

## Conclusion
Nobody removes compaction: the window is finite, so something must leave the active context. What works is **lossy compaction + a cheap, explicit way back** (search/read tool, pointer in the summary, anchor index) **+ structured state re-injected outside the summary** (goal, todos, subagents, edited files). Hermes' measurement is the only hard data: search recovers ~+28 points of recall at 1/3 of the context.

Pando already has pieces: messages kept in pando.db after the summary boundary; `<system-update>` channel (goal after compaction, todo changes); `<subagents>` in summary; session chunks embedded incrementally in remembrances (30s debounce, tool results capped at 2000 chars, not scoped to current session in tools).

## Recommendation
1. Default (`compact`) gains, no flag: session_history tool + Context Recovery footer + anchor index + verbatim user-message list in the summary; todo list and goal re-injected via system-update right after the boundary.
2. Flag `contextStrategy: recall` (experimental): at threshold, no LLM summary call; deterministic checkpoint (goal, todos, user messages verbatim capped, anchor index, edited files, running subagents, last assistant message, recovery footer) + verbatim tail kept; the model uses `session_history` to fetch details. Cheaper (no summarizer call), no summarizer hallucination, deterministic/append-only.
3. Optional `hybrid`: lean LLM summary + checkpoint.
4. Search: SQLite FTS5 over this session's messages (incl. tool results, exact ids), synchronous via triggers; optional semantic re-rank from remembrances session chunks when available.
5. Measure with a recall eval (questions about the compacted region) before changing the default.
