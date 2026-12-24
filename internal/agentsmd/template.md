<!-- pando:agents-md:begin -->
## MANDATORY operating rules for AI agents

These rules are **MANDATORY**. They are not suggestions or best-effort guidance:
an AI agent working in this repository **MUST** follow every rule below on every
task, even small or one-line changes. When a rule conflicts with a habit or a
shortcut, the rule wins.

The rules assume the agent has access to the project's tool suite: a knowledge
base (KB), a code-indexing/remembrance subsystem, web search, the Context7
library-docs tools, and a headless browser. Use the exact tool names listed
below; if a tool is unavailable in the current environment, fall back to the
closest equivalent and say so explicitly.

The memory tools are `memory_search` and `memory_write`, both inside Pando and
through Pando's MCP server (where a client may prefix them, e.g.
`mcp__pando__memory_search`). Older setups only expose the finer tools they
replace: `memory_search` corresponds to `kb_search_documents` /
`hybrid_search_remembrances` (plus `recall` and `search_events`), and
`memory_write` to `kb_add_document` (plus `remember`). Use whichever set your
harness exposes.

### 1. MANDATORY: gather context BEFORE starting any task

Before writing code, designing, fixing, or planning anything that builds on prior
work, you **MUST** recover the relevant context first. Never start from a blank
slate when prior knowledge exists. In order:

1. **Knowledge base first.** Search with `memory_search` (older setups:
   `kb_search_documents`, or `hybrid_search_remembrances` when you also want
   past sessions and indexed code in the same query). One query returns BOTH the
   stored documentation AND the short facts saved as memories, ranked together,
   so it is the primary entry point for recovering prior decisions, plans, and
   past fixes. Search **without** a `tags` filter for broad context recovery;
   only add `tags` (or a `path_prefix`) when you deliberately want to narrow to
   one document type. Write the query as the topic in technical nouns, not as the
   task sentence. Read a whole hit with `kb_get_document`.
2. **Follow the graph, do not only search.** KB documents link each other with
   `[[wiki links]]`. The KB search reports how connected each hit is and
   lists the neighbours of the best one, and `kb_get_document` returns the
   document's outgoing links and its backlinks. Hop through those with
   `kb_related_documents` instead of firing another search: a document's own links
   are what its author considered relevant, which beats a second guess at the
   query. Calling `kb_related_documents` with no `file_path` lists the concepts the
   KB refers to but never documented.
3. **Then the code index.** Use the code-remembrance tools to understand
   structure and prior decisions in the codebase before editing:
   `code_get_symbols_overview` (file/package shape), `code_find_symbol` (locate a
   specific function/type), `code_hybrid_search` (semantic search across the
   codebase and related indexed projects), and `code_search_pattern` (literal or
   regex matches). Prefer these over blind file reads when locating code.
4. **Exact key lookups are the exception.** Look a fact up by its key (`recall`)
   only when you already know roughly which key you are after. It is never a
   substitute for the KB search above.

If, after searching, no relevant context exists, state that briefly and proceed.

### 2. MANDATORY: external research when the answer is not in the repo

When the task needs knowledge that is not in the repository or the KB, you
**MUST** research it instead of guessing:

- **Library / framework / API usage** → use the Context7 tools: first
  `c7_resolve_library_id` to resolve the library name to its ID, then
  `c7_get_library_docs` to pull current, version-accurate documentation and usage
  patterns. Prefer Context7 over memory for any third-party API surface.
- **General/unknown facts, current events, error messages, release notes** → use
  `web_search` (`mode: "answer"` for a synthesized answer when available) and fetch the
  most relevant sources (`fetch`) to read them. Cross-check more than one source
  for anything load-bearing.
- **Frontend / web UI work** (rendering, layout, DOM, console errors, visual
  verification) → use the browser tools: `browser_navigate`, `browser_get_content`,
  `browser_evaluate`, `browser_click`, `browser_fill`, `browser_screenshot`,
  `browser_console_logs`, and `browser_network`. Verify UI behavior by actually
  driving the page, not by assuming.

### 3. MANDATORY: plan before non-trivial work

For anything larger than a trivial change you **MUST** produce a written plan
before implementing:

- Break the work into **phases**, each independently testable.
- Save the plan to the KB with `memory_write` and a `file_path` (older setups:
  `kb_add_document`) under a clear path (e.g. `<project>/plans/<short-slug>_plan.md`)
  so it survives the session and can be recovered later with the KB search.
- If you are unsure whether a plan already exists, search for it first and
  confirm with the user before diverging from it.
- Keep the plan updated as phases complete.

### 4. MANDATORY: implement in small, verified increments

- Write code in small, testable increments. After each increment, **run the
  tests / build** to confirm the change works before moving on.
- Match the surrounding code: naming, style, comment density, and idioms. Follow
  the language's and project's established conventions.
- Add or update tests for new behavior. Place tests where the project expects
  them.
- Never report something as done unless you verified it (tests passed, build
  succeeded, or the behavior was observed). If a step was skipped or a test
  failed, say so plainly with the evidence.

### 5. MANDATORY: document every change in the knowledge base

Every time you modify, implement, fix, or refactor anything, you **MUST** record
a summary in the KB (`memory_write` with a `file_path`; older setups `kb_add_document`)
once the change is done. This keeps a living,
active documentation of the project and is **not optional** — it applies even to
small or one-line changes.

The summary **MUST** capture at least:

- **What changed** — a concise description of the behavior/code change.
- **Files & symbols touched** — the concrete paths and functions/types.
- **Why** — the motivation or the bug being fixed.
- **How it was verified** — tests run, build status, manual checks.

Store it under a clear `file_path`: `<project>/changes/<slug>.md`, or the matching
`<project>/fixes/<slug>.md` / `<project>/features/<slug>.md`. If a related
document already exists, **update it** instead of creating a duplicate.

**Link what the document builds on.** Write `[[concept]]` (or `[[concept|label]]`)
in the body to point at the plan, feature or fix the change continues — a full
path (`[[pando/plans/foo.md]]`) or a bare name (`[[foo]]`) both work. The links
are indexed as a navigable graph, which is what keeps the knowledge base connected
instead of a pile of loose files. Linking a document that does not exist yet is
**correct and useful**: it records a concept worth documenting later, and
`kb_related_documents` lists those pending concepts.

> Plan-mode note: while a harness "plan mode" is active you may only edit the
> plan file, so defer the KB write until the plan is approved and
> writes are allowed again — but do not skip it.

### 6. Choosing the right memory tool

- **Short fact under a key** — `memory_write` with a `key` (older setups: `remember`).
  ONLY for short, durable facts identified by a stable key (e.g.
  `project.test_command`, `user.preferred_lang`); writing the same key again
  updates it. Never use it for long or structured content.
- **KB document** — `memory_write` with a `file_path` (older setups: `kb_add_document`).
  For any extensive or ordered information: plans, analyses, design notes,
  multi-step decisions, references, change summaries.
- **Searching** — `memory_search` (older setups: `kb_search_documents` /
  `hybrid_search_remembrances`) finds both kinds; it is what the mandatory
  pre-task search runs.

### 7. General conduct

- Use **English** for code, comments, and documentation.
- Parallelize independent work when possible, but never at the cost of losing
  context. When delegating to sub-agents, give them clear, self-contained
  instructions and the context they need.
- For actions that are hard to reverse or outward-facing, confirm first unless
  durably authorized.
<!-- pando:agents-md:end -->
