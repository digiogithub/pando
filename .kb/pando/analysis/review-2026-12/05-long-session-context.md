# 05 - Long-session context: paginated review and semantic search over the session

Date: 2026-12-23. Scope: read-only review of `/www/MCP/Pando/pando`. No repo file was changed, no test was run.
Every statement is marked **[V]** (verified by reading the code or a document in this repo / the reference repos)
or **[G]** (estimate, inference or recollection that I did not verify).

## 1. Answer to the owner question

**Yes for paginated review, mostly already built; semantic search is worth a small experiment, not a commitment.**

- Paginated review + lexical search of the whole session exists since v1.10.0 (`session_history`, FTS5) and is
  advertised in every coder session, compacted or not. It has four concrete holes (section 3) that are cheap to close
  and matter more than semantic search: no pagination inside a long message, no way to browse without a search hit,
  large tool outputs are only stored as a 200-line preview, and subagent transcripts are out of reach.
- Semantic search: none of the surveyed harnesses uses embeddings for in-session recall (Hermes, OpenCode: FTS5;
  grok-build, Claude Code: files + grep). Pando's own live eval scored 100% in all 24 cells with lexical search only,
  so there is no measured recall gap to close today. The plausible gap is paraphrase and Spanish/English queries
  (the FTS tokenizer is English `porter`). The existing session embeddings cannot be reused as they are: chunks carry no
  message id. Recommendation: build a cheap offline retrieval eval first; add hybrid ranking only if it shows a gain.
- Sessions without compaction: the tool is not the main lever. With a 1M-token window, Pando compacts at 85% of the
  window (about 850k tokens) and clears nothing before that on non-Anthropic providers. An absolute working-context cap
  plus provider-agnostic clearing of old tool results (with a pointer back to `session_history`) should give a better
  cost/quality trade than keeping everything. This is the highest-value item, and it is what makes the history tool
  useful when there is no compaction.

## 2. What exists today

### 2.1 `session_history` tool

| Aspect | State | Evidence |
|---|---|---|
| Modes | Two, inferred from args: `query` = search, `message_id` = read window (around/before/after). No scroll/browse without an anchor, no outline | [V] `internal/llm/tools/session_history.go:62-69`, `:125-127`, `:153-164` |
| Search engine | SQLite FTS5 `message_search`, bm25, tokenizer `porter unicode61 remove_diacritics 2`; phrase, then AND with prefixes, then OR; first non-empty wins. **Lexical only** | [V] `internal/db/migrations/20261211000001_add_message_search.sql:22-28`, `internal/session/history/sqlite.go:131-155`, `:256-277` |
| Freshness | Synchronous lazy `Sync` at each search; no debounce | [V] `sqlite.go:47-124`, `:234` |
| Pagination | By message: search limit 5 (max 20); read 7 messages (max 30); per message 2000 chars, 12000 with `full`. **No offset inside a message, no page cursor** | [V] `internal/session/history/history.go:54-63`, `sqlite.go:403-410` |
| Output cap | min(12000 chars, 25% of remaining context), floor 1500, with a truncation note | [V] `session_history.go:17-59` |
| Tool outputs | Indexed in a separate `tools` column, searched only when `roles` contains `tool`; default roles are user + assistant | [V] `sqlite.go:157-172`, `:258-260`; `render.go:39-63` |
| Index caps | 32 KB of text and 32 KB of tool content **per message** (a tool message with several parallel results shares the 32 KB) | [V] `history.go:62`, `render.go:65-69` |
| Compaction awareness | Hits older than the boundary are tagged `[compacted]`; checkpoints, the current summary and `<system-update>` notices are not indexed | [V] `sqlite.go:29-40`, `:174-212`, `session_history.go:172-178` |
| Scope | Current session only; the session id comes from the runtime. No cross-session, no child (subagent) sessions | [V] `session_history.go:147-151`; `sqlite.go` filters `d.session_id = ?` |
| Advertised | Always, for the coder agent (both tool sets). Not given to task subagents. One system-prompt line when present. Recovery footer added to summaries/checkpoints | [V] `internal/llm/agent/tools.go:220`, `:268`, `:451-463`; `internal/llm/prompt/templates/base/tool_guidance.md.tpl:19-21`; `internal/llm/agent/context_strategy.go:28-32` |

### 2.2 Context strategies and compaction

- `contextStrategy`: `compact` (default, LLM summary), `recall` (deterministic checkpoint + verbatim tail of 15% of
  the window), `hybrid`. [V] `context_strategy.go:15-48`.
- Auto-compaction fires at `autoCompactThreshold` (default 0.85) of window minus the summary reservation; run-end
  background compaction at 0.70. Both are **fractions of the window; there is no absolute cap**.
  [V] `internal/llm/agent/agent.go:2889-2922`, `internal/config/config.go:200`, `compaction_bg.go:41-59`.
- The model catalogue has 15 entries with a 1,000,000+ token window. [V] grep count in `internal/llm/models/*.go`
  (I did not list which models).
- Per-run guard against compaction thrash exists. [V] `compaction_guard.go`, `.kb/pando/fixes/compaction-thrash-token-counters.md`.

### 2.3 Tool-result clearing (context editing)

- Anthropic server-side `clear_tool_uses_20250919` is implemented but **off by default**, per account, direct Anthropic
  only (not Bedrock, not Copilot/OpenAI/Gemini/Ollama). Defaults: trigger 0.70 of the window, keep 5 tool uses,
  `clear_at_least` unset. [V] `internal/llm/provider/anthropic_request.go:19-33`, `:106-140`;
  `internal/llm/agent/agent.go:3622-3640`; `internal/config/config.go:1471-1486`.
- There is no client-side equivalent: I found no code that replaces old tool results with a placeholder.
  [V] grep for clearing placeholders in `internal/llm` returned nothing; `sanitizeMessagesForPrompt`
  (`agent.go:2071-2090`) only sanitizes.
- When Anthropic clears a result, nothing tells the model that the original is still in `pando.db` and reachable with
  `session_history`. [V] no such text in `anthropic_request.go` or the prompt templates.

### 2.4 Tool-result cache (`cache_read`)

- Outputs over 15,000 bytes or 300 lines are replaced by a 200-line preview plus a `cache_id`; the full output lives
  only in an in-memory LRU (50 MB per session). [V] `internal/llm/tools/cache_interceptor.go:8-15`, `:66-110`;
  `cache_registry.go:9-26`; `cache.go:16`, `:103-160`.
- Consequence: the persisted message, and therefore `session_history`, holds only the preview. After a restart or an
  eviction the rest of the output cannot be recovered by any tool. [V] from the code path above; I did not reproduce it.

### 2.5 Session embeddings (remembrances)

- `initRemembrancesSessionIndexing`: 30 s idle debounce, whole conversation rendered to one text (tool inputs capped
  500 chars, results 2000), chunked at 800 chars / 100 overlap, embedded, stored as `events` rows with subject
  `session`. [V] `internal/app/remembrances_indexer.go:20-39`, `:201-285`, `:386-412`; `embeddings/chunking.go:7-11`.
- **Chunks carry no message id** (metadata: session id, title, message count, chunk index). A semantic hit cannot be
  mapped to a message. [V] `remembrances_indexer.go:237-243`, `internal/rag/events/events.go:79-84`.
- Every pass that finds a change deletes and re-inserts **all** chunks of the session (rows, vectors, FTS), although
  only new chunks are embedded. [V] `events.go:64-95`, `:133-180`.
- Session rows are found with `json_extract(metadata, '$.session_id')`; no index on it in the files I read.
  [V] `events/session_chunks.go:27-35`, `events.go:138`, `:176`. (I did not read the events schema migration.)
- Vector search is a brute-force scan of every event with an embedding, filtered by subject and time only, not by
  session. [V] `events.go:272-300`.
- Remembrances is disabled by default (`remembrances.enabled=false`); default embedder is Ollama `nomic-embed-text`.
  [V] `internal/config/config.go:3038-3046`. So semantic search cannot be a hard dependency.

### 2.6 Recall eval

- `internal/evals/recall` (build tag `recalleval`): 3 strategies x 2 models, window shrunk to 64k, 10 or 14 exact-value
  questions. All 24 valid cells scored 100%. The tool is always advertised, so no cell measures "no recovery".
  There is no no-compaction cell and no paraphrase question. [V] `internal/evals/recall/README.md`,
  `SCORECARD-2026-12-11.md`.

## 3. Findings

### P0

**F1. No absolute working-context cap; large-window models run uncompacted to about 85% of the window.**
[V] `agent.go:2904-2922`. On a 1M model that is roughly 850k tokens re-sent on every step. Cost: even with prompt
caching, cached input is billed (Anthropic lists cache reads at about a tenth of the input price [G, from memory]) and
every cache miss (TTL expiry after 5 minutes of idle, model switch) re-writes the whole prefix. Quality: mid-context
detail loss on very long contexts is a documented effect [G: I did not measure it on Pando]. This is the "no
compaction" case in the owner question, and a search tool does not fix it because the model does not know what it has
forgotten.

**F2. Large tool outputs are not recoverable beyond the 200-line preview.** [V] section 2.4. `session_history`
"covers tool outputs" only up to the preview; `cache_id` dies with the process or on LRU eviction. In a long session
this is the most likely source of "I cannot get that detail back".

### P1

**F3. A message longer than 12,000 chars cannot be read past that point.** [V] `sqlite.go:403-410` cuts from the
start; there is no offset. A tool message with several results (each up to 15 KB) is affected. The truncation note
says "call again with full=true for more" even when `full` is already set. [V] `session_history.go:192-194`.

**F4. No browse/outline mode.** The model needs a search hit to get a `message_id`. Questions such as "what did the
user ask first", "what happened between the two refactors", or a review of the session turn by turn require guessing
keywords. Hermes has scroll, read and browse shapes. [V] `hermes-agent/tools/session_search_tool.py:1-11`.

**F5. Default roles hide tool-only facts; recovery costs an extra round trip.** [V] `sqlite.go:157-172`; scorecard
finding "default roles do not find tool-only facts". The eval shows 5-16 `session_history` calls per recall turn on
gpt-6-luna. [V] `SCORECARD-2026-12-11.md`. An automatic widening to `tool` when the default search returns nothing
would remove one call per miss.

**F6. No provider-agnostic tool-result clearing, and the Anthropic one is off and does not point back.** [V] section
2.3. Claude Code replaces old results with `[Old tool result content cleared]` client-side
(`claude-code-source-v2.1.88/03-claude-code-runnable/src/services/compact/microCompact.ts:36`, `:479-483`) [V], and
has a cache-edit variant (`cachedMCConfig.ts`, `apiMicrocompact.ts` exist [V]; I did not read how they work).

**F7. Session embeddings are not usable for in-session semantic search and are write-heavy.** [V] section 2.5: no
message id in chunks, full delete + re-insert per pass, global brute-force vector scan. Size estimate [G]: 768
float32 = 3,072 bytes per 800-char chunk at a 700-char stride, so vectors are about 4.4 times the indexed text; a
session with 2 MB of indexed text gives about 2,900 chunks, about 9 MB of vectors, rewritten on every idle pass that
sees a change.

**F8. Subagent transcripts are out of reach.** Child sessions are separate sessions (`ParentSessionID`,
`internal/session/session.go:153`, `:228-245`) [V]; `session_history` filters by the current session id only [V].
The parent only sees the subagent's final tool result.

### P2

**F9. English stemmer on mixed-language sessions.** [V] tokenizer in the migration. Effect on Spanish text: no
Spanish stemming, so "configuración" does not match "configurar"; prefix matching (`sqlite.go:140-145`) hides part of
this. Size of the effect: [G], unmeasured.

**F10. Per-message index cap of 32 KB shared by all tool results of one message.** [V] `render.go:65-69`. Later
results of a parallel batch may not be indexed.

**F11. The recall eval cannot discriminate.** [V] section 2.6. No cell without the tool, no no-compaction cell, no
paraphrase, no deep-in-output fact, no cost metric per answer.

**F12. `session_history` output passes through the tool-result cache interceptor.** [V] `agent.go:2372` applies it to
every tool; the 12,000-char cap is under the 15,000-byte threshold, but a result with 300+ short lines would be
previewed and cached. [G] rare in practice.

**F13. Run-end compaction does not consult the per-run guard.** [V] already listed as open in
`.kb/pando/fixes/compaction-thrash-token-counters.md`.

## 4. Options compared: cost, latency, DB size, cache-prefix stability

| Option | Model cost | Latency | DB size | Cache-prefix impact |
|---|---|---|---|---|
| Keep everything (today below 85%) | Highest: whole history is input on every step | None added | None | Best while the cache is warm; worst on a miss |
| `session_history` calls (today) | One tool round trip, output at most 12k chars (about 3k tokens) | SQLite FTS: [G] a few ms; first call on a long, never-searched session indexes it in one transaction, [G] under 1 s | Second copy of message text + FTS index, only for sessions that were searched [V lazy sync] | None: results are appended |
| Outline / in-message paging (proposed) | Same as above | Plain indexed reads | None | None |
| Client-side tool-result clearing (proposed) | Lowers input on every later step | None | None | Invalidates the cache from the first cleared block onward, so it must run in batches at chosen moments |
| Anthropic `clear_tool_uses` (exists, off) | Same saving, Anthropic direct only | None | None | Same invalidation; `clear_at_least` exists to make a pass worth it [V `anthropic_request.go:128-130`] |
| LLM compaction (today) | One summarizer call | Seconds | One message | Full rewrite of the prefix after the system prompt |
| Hybrid semantic search (proposed, optional) | No model tokens; one query embedding per search | [G] 20-100 ms on local Ollama, more when the model is cold; needs a short timeout with lexical fallback | Vectors about 4.4x the indexed text [G, F7] | None |

Notes:
- Tool definitions are part of the cached prefix. Advertising the tool only after compaction would change the tool
  list mid-session and invalidate the cache once. Keep the schema static and steer with appended `<system-update>`
  notices instead. [G on the cache behaviour of each provider; true for Anthropic-style prefix caching.]
- Clearing in small steps is worse than not clearing: each pass discards the cached prefix after the cleared block.
  Clear at moments when the cache is already lost or about to be rewritten: after a long idle gap (older than the
  cache TTL), at run end, or together with a compaction. Claude Code's time-based variant follows this idea
  (`timeBasedMCConfig.ts` exists [V]; behaviour [G]).

## 5. Comparison with other harnesses

| Harness | In-session recall | Semantic? | Tool-result clearing | Source |
|---|---|---|---|---|
| Hermes | `session_search`: discovery, search-in-session, scroll, read, browse; FTS5; per-shape caps (read 2000 chars/message, scroll 1500/8000) | No (no LLM calls, no embeddings in the tool) | Not checked | [V] `hermes-agent/tools/session_search_tool.py:1-80` |
| Hermes eval | no compaction 96.7%; lean compaction 40.0%; lean + one search 68.3% | - | - | [V as quoted in `.kb/pando/analysis/compaction-vs-session-history-recall.md`; I did not open the Hermes scorecard] |
| OpenCode | session search/read over FTS5, messages only | No | Not checked | [V as quoted in the same KB analysis; not re-read] |
| grok-build | Compaction writes verbatim `segment_N.md` + `INDEX.md`; model reads/greps them | Embeddings exist only in cross-session memory (`xai-grok-memory`: chunker, mmr, embedding) | Not checked | [V] file list in `crates/codegen/xai-grok-shell/src/session/compaction_segments.rs`, `xai-grok-memory/src/lib.rs:1-20` |
| Claude Code | Summary points at the transcript JSONL for Read/Grep | No | Yes, client-side microcompact + API variants | [V] `services/compact/microCompact.ts:36`; transcript pointer [V as quoted in the KB analysis] |
| Codex | Not present under `/www/MCP/Pando/`; not reviewed | ? | ? | - |
| Pando | `session_history`: search + read window, FTS5 | No | Anthropic server-side only, opt-in | section 2 |

Reading: Pando is level with OpenCode and behind Hermes on browse shapes; nobody ships semantic in-session search.
The differentiator Pando could add cheaply is a turn outline plus recoverable cleared results.

## 6. Recommendation

### 6.1 What to build

1. **Extend `session_history`; do not add a second tool.** One tool keeps the schema small and stable.
2. **Make large tool outputs durable** (F2): persist the full output of cached responses on disk or in a table keyed
   by tool call id, and let `session_history` read it by line range.
3. **Working-context cap + client-side clearing of old tool results** (F1, F6), with a placeholder that names the
   message id and the tool to recover it.
4. **Offline retrieval eval first, hybrid search second** (F7, F9, F11). Ship hybrid only if the eval shows a gain on
   paraphrase and cross-language queries.

### 6.2 Tool schema proposal (`session_history` v2)

Mode is inferred, as today, with one new shape: no `query` and no `message_id` = outline.

| Param | Type | Default | Meaning |
|---|---|---|---|
| `query` | string | - | Search. Unchanged |
| `message_id` | string | - | Read window around a message. Unchanged |
| `direction` | around / before / after | around | Unchanged |
| `limit` | int | search 5 (max 20); read 7 (max 30); outline 40 turns (max 100) | |
| `roles` | array of user / assistant / tool | user, assistant; **search widens to `tool` automatically when there are no hits and says so** | F5 |
| `full` | bool | false | Unchanged |
| `offset` | int | 0 | **New.** Read: char offset inside the anchor message (continuation of a truncated message). Outline: turn index to start from |
| `region` | all / compacted / active | all | **New.** `compacted` maps to the existing `BeforeBoundaryOnly` option (`history.go:28`) |
| `tool_name` | string | - | **New.** Restrict search to calls/results of one tool |
| `scope` | session / subagents | session | **New, phase 3.** `subagents` includes child sessions of the current session |
| `ranking` | auto / lexical / hybrid | auto | **New, phase 4, only if the eval justifies it.** `auto` = hybrid when vectors are ready, otherwise lexical |

Output (plain text, as today):
- Search: unchanged lines, plus `turn=N` and, for tool hits, `tool=<name>`.
- Read: unchanged; a truncated message ends with `[truncated at char 12000 of 48213; continue with offset=12000]`.
- Outline: one line per user turn, at most 160 chars:
  `turn=12 message_id=... time=... [compacted] user: "<first 100 chars>" | 14 tool calls (view x6, bash x5, edit x3) | files: a.go, b.go`
  followed by `turns 0-39 of 212; next page: offset=40`.
- Caps: keep min(12000 chars, 25% of remaining context), floor 1500 (`session_history.go:17-22`). An outline page of
  40 turns is about 6,400 chars, about 1,600 tokens [G].

### 6.3 When to advertise and nudge

- Schema: always present for the coder (as today). Consider giving read-only access to task subagents for the
  **parent** session, so a subagent can look up what the user said instead of receiving a long brief [G on value].
- Nudges, all through the appended `<system-update>` channel so the cached prefix is untouched:
  - after compaction: exists (recovery footer);
  - when tool results are cleared: placeholder per result plus one notice;
  - when the session passes the working-context cap without compaction being possible: one notice with the number of
    messages and the outline call.
- Do not add more system-prompt text; the single guidance line is enough.

### 6.4 Evaluation

Extend `internal/evals/recall` in two layers:

1. **Offline retrieval eval (no model calls, runs in normal `go test`).** Fixture session of 300-1000 messages with
   planted facts; a table of (query, expected message id). Query classes: exact identifier, paraphrase, Spanish fact
   asked in English and the reverse, fact deep in a tool output (past 2000 chars, past line 200), fact in a subagent
   transcript, value that changed twice (the latest must rank first). Metrics: hit@1, hit@5, MRR, output chars.
   Compare lexical, lexical with auto-widening, hybrid. This is the gate for phase 4.
2. **Live cells (build tag, as today).** Add:
   - a switch to hide the tool, to get the baseline the scorecard says is missing;
   - a no-compaction cell on a large window with facts planted at 25%, 50% and 75% of a 200k-400k token context,
     asked with and without the tool, to measure mid-context loss on current models;
   - the same scenario with clearing on (client-side and Anthropic server-side);
   - per cell: input tokens, cached input tokens, cost, `session_history` calls, wall time, and wrong-but-confident
     answers counted separately from "unknown".
   Raise difficulty until `compact` falls below 90%, otherwise the matrix stays saturated.

### 6.5 Phased plan

| Phase | Content | Size [G] |
|---|---|---|
| 1 | `offset` for in-message paging (F3); outline mode (F4); auto-widen to tool roles (F5); `region`, `tool_name`; fix the truncation note; offline retrieval eval | 2-3 days |
| 2 | Durable store for large tool outputs + read by line range (F2); raise or split the 32 KB per-message cap (F10) | 2 days |
| 3 | Absolute working-context cap for compaction (F1); client-side clearing of old tool results with recovery placeholder, batched at cache-cold moments (F6); align Anthropic `clear_tool_uses` defaults and add the same pointer; live no-compaction cells | 4-5 days |
| 4 | Only if phase 1 eval shows a gain: message-aligned chunks (message id + seq in metadata, append-only writes instead of `ReplaceSessionEvents`), session-scoped cosine + RRF with FTS, query-embedding timeout with lexical fallback (F7, F9) | 3-4 days |
| 5 | `scope=subagents` (F8); cross-session search stays in remembrances (`search_events`), not in this tool | 1-2 days |

Decisions I would take by default: one tool, not two; schema always advertised; semantic search gated on the offline
eval; cross-session search kept out of `session_history` so the "current session only" guarantee in its description
stays true.

## 7. Not verified / open

- No benchmark was run: FTS sync time, embedding latency and DB sizes are estimates.
- Cache price ratios and cache TTLs are from memory, not from current provider documentation.
- I did not read the events table schema, so "no index on session id" covers only the query code.
- Codex was not available locally; OpenCode and the Hermes scorecard are quoted from the KB analysis of 2026-12-11.
- I did not check which of the 15 large-window catalogue entries are in common use.
- Mid-context detail loss on current models is assumed from general evidence; the live cell in 6.4 is meant to
  measure it.
