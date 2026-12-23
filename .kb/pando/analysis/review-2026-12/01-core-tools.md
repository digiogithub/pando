# Pando review 01 — core native tools

Date: 2026-12-23. Scope: `internal/llm/tools` core tools (bash, view, edit, write, patch, grep, glob, ls, fetch, cache, input repair, tool_search, todo) and their registration (`internal/llm/agent/tools.go`, `tool_discovery.go`, `internal/llm/tooldiscovery`). Read-only review; repo left clean (`jj status`: no changes).

## How findings were verified

- **[RUN]** = reproduced with a throwaway test compiled through `go test -overlay` (test file lived in `/tmp`, nothing written to the repo, already deleted).
- **[READ]** = established by reading the code path end to end, not executed.
- **[GUESS]** = plausible, not confirmed.

Line numbers refer to the working copy at `72b976be`.

---

## P0 — correctness bugs that corrupt files or mislead the model

### P0-1 Fuzzy edit strategies write to the wrong byte range (silent file corruption) [RUN]

`internal/llm/tools/edit_strategies.go`. Four of the five strategies find the match in a *normalised* copy of the file and then apply that offset to the *original* content:

| Strategy | Line | Defect |
|---|---|---|
| quote-normalized | 92, 97-125 | `idx` is a byte offset in the normalised string, `replaceAtNormalizedOffset` walks it as a rune count, and ignores that `…`→`...` changes length |
| line-trimmed | 153-154 | `content[:idx]` uses an offset from `trimLinesRight(content)`; any earlier line with trailing whitespace shifts it |
| indent-flex | 242 | offset from the de-indented content applied to the original |
| whitespace-normalized | 272 | "Best-effort" offset and length from the collapsed string |

Reproduced outputs:

```
quote-normalized : "// café — menu\nmsg := “hello”\nend\n"  -> "// café — menu\nmmsg := \"bye\"end\n"
line-trimmed     : "first   \nsecond\nfoo()  \nbar()\nlast\n" -> "first   \nsecobaz()bar()\nlast\n"
whitespace-norm  : "a  =  1\n\nif x {\n    foo(1,  2)\n}\ntail\n" -> "a  =  REPLACED1,  2)\n}\ntail\n"
indent case      : "...func b() {\n\t\ttwo()\n\t\tthree()\n}\n" -> "...func b() \t\tTWO()ree()\n}\n"
```

The tool reports success ("Content replaced in file"), the strategy name is only logged at debug level (`edit.go:375`), and there is no test file for `edit_strategies.go`. These strategies fire exactly when the model's `old_string` is slightly off, which is the common case for weaker/open-weight models.

**Fix:** each strategy must return the *original* `[start,end)` span. Simplest robust form: do the match line-wise (compare normalised lines, keep original line byte offsets), as opencode/Crush do. Until fixed, disable strategies 2-5 (exact only). Add table tests asserting `result` equals the hand-computed expected file. Also surface `strategyUsed` in the tool result when it is not `exact`.

### P0-2 `edit` reports failure after a successful create or delete [RUN]

`internal/llm/tools/edit.go:101-118`. The create and delete branches do not return on success, so control falls through to `replaceContent`:

- `old_string=""` (create): file is written, then `replaceContent(path, "", new)` fails -> the model receives `old_string not found in file…` with `is_error=true`. File exists on disk.
- `new_string=""` (delete): content is removed, then `replaceContent(path, old, "")` cannot find `old` any more -> same error. File is modified on disk.

Reproduced both. The model is told the edit failed, typically re-reads and retries (wasted turns, and with the read-dedup stub below it may not even see the new state). This is the inherited opencode bug; Crush fixed it with `if / else if / else` (`crush/internal/agent/tools/edit.go:84-90`).

Related, same file: `deleteContent` stores `""` as the new history version instead of `newContent` (`edit.go:314`) — file history/undo for that step is wrong [READ].

**Fix:** `switch { case old=="": resp,err = create; case new=="": resp,err = delete; default: resp,err = replace }`; fix line 314.

### P0-3 Read dedup returns an "unchanged" stub that cannot be overridden, and survives compaction [RUN + READ]

`internal/llm/tools/cache.go:306-350`, `view_modes.go:101-111`. Dedup is on by default (`config.go:1900`). A second `view` of the same `(path, offset, end)` window returns only:

```
[unchanged: X lines a-b — content identical to earlier read F3 this session; use mode=full or a different offset/limit to force a fresh read]
```

- The hint is false: when the first read was `full`, `canCollapseFidelity("full", "full")` is true, so `mode=full` returns the stub again (reproduced: `first=new second=unchanged`).
- `readWindows` is only cleared by `SessionCache.Clear()` on session unregister. Nothing resets it on compaction, on Anthropic `context_management` tool-result clearing, or on history front-trim. After any of those the earlier read is no longer in context, yet the model keeps getting the stub and has to guess that changing `limit` by one is the escape hatch.
- Combined with P1-1 the recorded window is the full 2000-line window although only 200 lines were actually delivered.

**Fix:** (a) reset `readWindows` (and bump a generation) whenever history is compacted/trimmed/cleared; (b) record only what was really delivered; (c) make `mode=full` after a stub always deliver; (d) consider keeping only the "changed -> diff" path and dropping the unchanged stub for models with large context, since the saving is small and the failure mode is expensive.

### P0-4 No byte cap on any tool result [RUN]

`internal/llm/tools/cache_interceptor.go:57-99`. The only global guard is line-based (first 200 lines). A result that is one long line passes through untouched: a 5 MB single-line body returned 5,000,394 bytes to the model. Realistic sources:

- `fetch` with `format=text` collapses the page to one line (`fetch.go:342`) and `max_length` defaults to unlimited (`fetch.go:25`), cap is 10 MB.
- `grep` match lines are not truncated (up to 64 KB each, `search/searcher.go:82`).
- `view` lines are capped at 2000 chars, so 200 lines can still be 400 KB.
- MCP tool results (JSON on one line).

There is no later cap in the agent loop (`agent.go:2368-2382`). Result: context-overflow errors or a forced compaction caused by one tool call.

**Fix:** add a byte budget to `InterceptToolResponse` (for example 40-50 KB, or a fraction of the remaining context already available through `WithRemainingContextBudget`), truncate over-long lines in the preview, and give `fetch` a default `max_length`.

### P0-5 Bash auto-approval list lets arbitrary commands and file writes run without a prompt [RUN]

`internal/llm/tools/bash.go:151-174`, `181-246`. `isReadOnlyCommand` is a prefix match on a list that contains command *wrappers* and state-changing commands, and `isSimpleCommand` explicitly allows redirections (line 241). All of these return `true` (no permission prompt in a normal session):

```
timeout 10 rm -rf /tmp/x      nice rm -rf …      env rm -rf …      time rm -rf …      nohup rm -rf …
echo pwned > ~/.bashrc        echo key >> ~/.ssh/authorized_keys
kill -9 1                     go run ./evil.go   go install …      go test (runs repo code)
git branch -D main            git remote add x y git config --get-all …
env curl http://x             (also bypasses the banned-command check, which only looks at the first token, line 409)
```

The dangerous-pattern check only removes auto-approval for explicit-approval sessions or when there is no permission service (`bash.go:432`), so `timeout 5 rm -rf ~` runs unprompted in a default session. With the host sandbox off this is a prompt-injection path to arbitrary execution.

**Fix:** remove wrappers (`env`, `time`, `timeout`, `nice`, `nohup`, `set`, `unset`), `kill`/`killall`, `go run|install|build|test|clean|mod|fmt`, and prefixes that have mutating subcommands (`git branch|tag|remote|config`) or match them with exact read-only argument forms; refuse output redirections other than `2>&1` / `>/dev/null`; when `isDangerous` is true always drop auto-approval. Crush's `safe.go` is a usable reference list.

### P0-6 Whitespace-only bash command panics the process [READ]

`bash.go:389` checks `params.Command == ""`, then `bash.go:409` does `strings.Fields(params.Command)[0]`. A command of `" "` or `"\n"` indexes an empty slice. There is no `recover()` anywhere in `internal/llm/agent` or `internal/llm/tools`, so the panic takes down the whole process (all sessions). Fix: `strings.TrimSpace` before the empty check; add a `recover` around tool execution in the agent loop that converts panics into error tool results.

---

## P1 — robustness and performance

### P1-1 Auto-cache thresholds force many round trips; `view` output is double line-numbered [RUN]

`cache_interceptor.go:8-15, 62, 88-91`. Any non-error result with >= 300 lines **or** >= 15000 bytes is replaced by a 200-line preview. Consequences:

- `view` advertises a 2000-line default (`view.go:47,53`) but can never deliver more than 299 lines. An explicit `limit=500` is also cut to 200. A 404-line, 4.8 KB file was reduced to a 4.3 KB preview: about 10% saved, one extra call required. Reading a 2000-line file takes about 10 calls.
- The preview re-numbers lines that `view` already numbered, and the `<file>` header shifts them by one:
  ```
       1|<file>
       2|     1|package x
  ```
  Costs about 8 chars per line and gives the model two disagreeing line numbers (worse with `offset`).
- Each extra round trip re-sends the conversation; with prompt caching that is cheap in tokens but costs latency and a model step. Frontier models (200K-1M context) handle 2000-line reads fine; Claude Code's Read returns up to 2000 lines / ~25K tokens.

**Fix:** exempt `view` (it already paginates with `offset/limit` and tells the model how to continue) and `cache_read`; for other tools switch to a byte/token budget (see P0-4) scaled by the model's context window; never re-number content. Make thresholds configurable.

### P1-2 Tool calls execute strictly sequentially [READ]

`internal/llm/agent/agent.go:2248` loops over `toolCalls` one at a time, after the stream has finished. Current models (Claude 5 family, GPT-5/6, Gemini) batch 5-15 read-only calls per turn, and the `edit` description itself says "send several calls in one message" (`edit.go:51`). **Fix:** run calls whose tools are read-only (`view`, `grep`, `glob`, `ls`, `fetch`, search, `cache_read`, code/KB search, `diagnostics`) concurrently with a small worker pool, keep writers and `bash` serial, preserve result order. Mark concurrency safety on `ToolInfo`.

### P1-3 `view` fails on any file with a line longer than 64 KB [RUN]

`view.go:302, 477` use `bufio.Scanner` with the default 64 KB token limit for files <= 250 KB. Result: `error reading file: bufio.Scanner: token too long` (hard error) for minified JS/CSS, single-line JSON, lockfiles. The streaming path for larger files does not have the problem. **Fix:** `scanner.Buffer(buf, MaxReadSize+1)` or reuse `readTextFileStreaming`'s splitter.

### P1-4 `grep` silently drops whole files containing one long line; default mode returns far more than documented [READ]

- `internal/search/searcher.go:81-82` + `walker.go:141`: a scanner error (line > 64 KB) discards the file, including matches found before that line. Silent false negatives.
- `grep.go:333-341`: in `files_with_matches` mode `fm.Lines` is always populated, so the output is `path:line:text` for every matching line of up to 100 files, not "file paths" as the description says. Lines are not truncated.
- `head_limit` counts files, not lines, in `content` mode.
- Sort is by mtime with `sort.Slice` (unstable) over results appended from concurrent workers, so `offset` pagination is not stable when mtimes tie (fresh checkouts).
- The whole tree is always walked and searched before truncation (no early stop).

**Fix:** raise the scanner buffer and truncate emitted lines to ~300-500 chars; make `files_with_matches` print paths only; stable secondary sort by path; print paths relative to the working directory.

### P1-5 `edit` has no `replace_all`, and ambiguity is reported as "not found" [RUN]

`edit.go:373`: when `old_string` matches several places every strategy returns false and the model is told `old_string not found in file` (reproduced). Models trained on Claude Code / opencode / Crush send `replace_all: true`; the unknown field is silently ignored (`input_repair.go` only validates declared fields). **Fix:** add `replace_all` (boolean), return "matches N locations (lines a, b, c); add context or set replace_all" for ambiguity, and return a 3-5 line snippet around the edit so the model does not need to re-read.

### P1-6 `tool_search` results cannot be called directly and carry no schema [READ]

- `tools/tool_search.go:153` marks search hits with `MarkDiscovered(name)`, which writes to the session-less bucket (`tooldiscovery/registry.go:276`). `agent.toolsForSession` reads the per-session bucket (`session_mcp.go:230`), and the base list is only rebuilt at startup / MCP config change. So a tool found by a search is **not** added to the session's tool list; calling it by name returns `Tool not found` (`agent.go:2259`, `findToolForCall` at `agent.go:3910` only looks in the visible list). Only executing it once through `tool_search(tool_name=…)` marks it per session (`registry.go:215`).
- `ToolSearchEntry` (`tool_search.go:28-34`) has name/description only, so that first execution is made with guessed parameters. Catalog-only MCP entries never become direct tools at all.
- Search-mode discoveries that do land in the `""` bucket leak into every session at the next rebuild, which contradicts the "scoped per session" goal of P3.

**Fix:** pass the session id from context into `MarkDiscoveredFor`; include the JSON input schema in search results (compact form); expose discovered catalog entries as real per-session tools on the next request.

### P1-7 One persistent shell for the whole process [READ]

`tools/shell/shell.go:101-144`. All sessions (WebUI/desktop multi-session, cron-triggered runs, in-process subagents) share one shell: `cd`, exported variables and virtualenvs leak across sessions, and a 10-minute command in one session blocks bash in all others (`execCommand` holds `s.mu`). Further issues in the same file:

- `shell.go:177-181`: uses `$SHELL` with `-l`. With fish (and some zsh setups) the wrapper script (`EXEC_EXIT_CODE=$?`, lines 338-343) is not valid, the status file is never written, and every command hangs until timeout. The tool is named `bash`; default to `/bin/bash` (fall back to `sh`) unless `shell.path` is set. [READ, not run under fish]
- `shell.go:449-466`: timeout/cancel sends SIGTERM to direct children only (`pgrep -P`), no SIGKILL escalation, grandchildren survive; a child ignoring SIGTERM leaves the shell busy and the next command queues behind it.
- `shell.go:407-408`: stdout/stderr go to temp files with no size limit and are read fully into memory.
- `shell.go:326-329`: predictable temp names in the shared temp dir.
- Login shell (`-l`) loads the user profile on every spawn (latency, noisy output).

**Fix:** one shell per session (keyed by session id, closed on session end); process-group kill with TERM -> KILL; cap captured output (stream to a capped buffer, keep head+tail); `os.CreateTemp` with 0600.

### P1-8 Bash lacks background jobs, `workdir` and `description` [READ]

No way to start a dev server/watch and read its output later; long builds block the turn up to the 10-minute cap. Claude Code (`run_in_background` + output/kill tools), Crush (`job_output`, `job_kill`), Codex (`exec_command`/`write_stdin` with yield time) and opencode (`workdir`, background jobs) all ship this. A `workdir` parameter also removes the `cd` guidance and the shared-cwd problem.

### P1-9 Read-before-edit guard only recognises the `view` tool [READ]

`edit.go:233,351`, `patch.go:92`, `write.go:110`. GPT/Codex-family models read with `cat`/`sed -n`/`rg` in the shell and then call `apply_patch`; the first patch per file is refused with "you must read the file … Use the View tool first". The earlier audit already suggested removing the gate. Recommendation: keep only the staleness check (file changed since the content the model based its edit on), which `apply_patch` context matching and `old_string` matching already enforce; or at least skip the gate for `apply_patch`. Also, `write` on an unread existing file reports "modified since it was last read … Last read: 0001-01-01" (`write.go:110`) instead of "read it first".

---

## P2 — fit to current models, token cost, cleanup

### Token cost of advertised tools [RUN — measured from `Info()`]

Core set (description + JSON schema, chars/4):

| Tool | desc | schema | ~tokens |
|---|---|---|---|
| bash | 3381 | 1044 | 1106 |
| grep | 2224 | 1910 | 1033 |
| fetch | 2117 | 758 | 718 |
| glob | 1892 | 471 | 590 |
| AskUserQuestion | 1009 | 863 | 468 |
| view | 880 | 831 | 427 |
| cache_read | 1058 | 559 | 404 |
| session_history | 500 | 942 | 360 |
| ls | 1120 | 251 | 342 |
| edit | 982 | 295 | 319 |
| image_crop / diagnostics / TodoWrite / patch / write / pando_stats / cache_stats | | | 299 / 265 / 261 / 210 / 188 / 146 / 89 |
| **Core total** | | | **~7,230** |

Other always-visible groups when enabled: design (12 tools) ~5,700; rag/code/memory (24) ~5,030; desktop (12) ~4,420; mesnada (9) ~2,770; browser (10) ~1,730; cron (4) ~850. Sum ~20,900, so a fully enabled install advertises ~28K tokens of tools before MCP.

Observations:

- `grep`, `glob`, `ls`, `fetch`, `cache_read` still use the old "WHEN TO USE / HOW TO USE / FEATURES / LIMITATIONS / TIPS" scaffold that P1 of the modernisation removed from prompts and from bash/view/edit/write. They repeat the schema and can be cut by roughly 60-70% (about 1,800 tokens).
- Stale or wrong advice inside them: glob recommends `mesnada_spawn_agent` even where it is not registered (`glob.go:54`) and tells the model to read `has_more` from metadata the model never sees (`glob.go:45`); grep says "first use Glob … then Grep"; fetch lists 9 tips.
- Design Studio tools are registered unconditionally (`agent/tools.go:224, 273`) and are never deferred because only `mcp` and `lua` sources are deferrable (`tooldiscovery/policy.go:45`). Recommendation: add `design`, `desktop`, `browser`, and the rarely used rag admin tools (`code_delete_project`, `code_reindex_file`, `kb_delete_document`, …) to the deferrable set, or gate design behind a setting. That is the largest single saving (~10K tokens) and it also sharpens tool choice.
- The bash description carries ~1,700 chars of git commit/PR procedure. Current models do not need the procedure; keep the two facts that are Pando-specific (commit only when asked, attribution trailer) and move them to the system prompt.
- `cache_stats` and `pando_stats` are user-facing diagnostics; they do not need to be model tools by default.
- `TodoWrite.priority` is required on every item; it costs output tokens on every update and no current harness keeps it.

### Schema / description details

- `view.offset` is 0-based while displayed line numbers are 1-based (`view.go:53`). Most current harnesses use 1-based offsets; expect off-by-one windows. Either switch to 1-based or accept both `start_line`/`end_line` (1-based, inclusive) explicitly.
- `ls`: `path` is required although it has a default (`ls.go:87`); the walk is recursive and depth-first with a 1000-entry cap and no depth parameter (`ls.go:162`), so one deep directory consumes the budget; `bin`, `build`, `dist`, `target`, `vendor` are skipped silently (`ls.go:183`); `.gitignore` is not honoured. Add `depth` (default 2), honour ignore files, and say what was skipped.
- `fetch`: `format` is required (`fetch.go:122`) with no useful default; `browser=auto` starts headless Chrome for every URL (`fetch.go:154`), including raw files and JSON APIs, and the browser path forces `text/html` so JSON detection relies on the body prefix [GUESS: JSON fetched through Chrome is returned as converted HTML]. Default to plain HTTP and escalate to a browser only on empty/JS-only bodies. No SSRF guard for localhost/link-local/metadata addresses when running in auto-approve modes.
- `write` rejects empty content (`write.go:88`), so `__init__.py`/`.gitkeep` cannot be created.
- `patch`/`apply_patch` claims atomicity ("if one fails, nothing is written") but `ApplyCommit` writes sequentially without rollback (`patch.go:239-254`).
- `grep.output_mode` has no `enum`; no case-insensitive flag (models send `-i`/`case_insensitive`, silently ignored).
- `bash.timeout` is `number` decoded into `int`: a fractional value fails with the opaque "invalid parameters" (`bash.go:380`).
- Hidden paths are skipped by grep/glob/ls unless the root itself is hidden, so `.github/`, `.kb/`, `.pando/` content is invisible from the project root. Skip only `.git` and ignore-file matches.
- Banned-command list (`curl`, `wget`, `nc`, …; `bash.go:109-113`) checks the first token only, so it is bypassed by `cd x && curl`, `env curl`, `/usr/bin/curl`. It blocks legitimate API testing while giving no real protection; the permission prompt and the sandbox network policy are the real controls. Recommend removing it or moving it behind the sandbox.

### Edit-tool profile (`edit_profile.go`)

- GPT/o-series/codex -> `apply_patch` only, Claude -> `edit` only: sound.
- Everything else (Gemini, Qwen, DeepSeek, GLM, Kimi, local models) gets both `edit` and the old-style `patch` description (`edit_profile.go:77, 165`). Two overlapping edit tools cost ~500 tokens and add a choice; search/replace is the more reliable format for these families. Recommend `edit` (+ `write`) only as the default, `patch` on opt-in.
- `apply_patch` is exposed as a JSON function with `patch_text`. GPT-5/6 on the Responses API are trained on the freeform (custom/grammar) `apply_patch` tool; exposing it as a custom tool with the Lark grammar avoids JSON-escaping a whole patch and the associated malformed-argument failures. Worth an eval, not a certainty [GUESS on measurable gain].
- Provider strict mode is off everywhere (`openai_responses.go:321` sets `strict:false`), and schemas have no `additionalProperties:false`. That is why unknown fields such as `replace_all` vanish silently. Rejecting unknown fields in `RepairToolInput` with a one-line note would make these visible to the model.

### Input repair (`input_repair.go`, `json_input.go`)

- Good coverage of aliases and type coercion.
- `NormalizeJSONInput` runs `jsonrepair` on invalid JSON. If a tool call is cut by an output limit, the repaired JSON can turn a truncated `write`/`edit` into a valid call with partial content [GUESS — depends on whether the loop skips tool execution when the finish reason is max_tokens; `agent.go:1806` handles continuation, I did not confirm that pending tool calls are discarded]. Recommendation: never execute a write/edit/patch whose arguments needed structural JSON repair.

### Dead code

`ACPClientConnContextKey` is never set outside one test (`grep -rn` over the repo), so `bashTool.runWithACP` (`bash.go:853-965`), `viewTool.runWithACP` (`view.go:494-593`) and `writeTool.runWithACP` (`write.go:215-262`) are unreachable, about 260 lines. The bash variant would also be wrong if revived (splits the command with `strings.Fields`, skips the banned/permission checks). Remove or wire properly.

### Smaller items

- `ViewResponseMetadata.Content` stores the whole window again in the tool-result metadata (`view.go:213, 235`): every read is persisted twice in the DB, and `estimateToolResultTokens` (`agent.go:2663`) counts metadata, inflating the live context estimate. The read-guard fallback needs only a hash.
- `fileRecords` (`file.go:15`) and `fileLocks` (`filelock.go:7`) are process-global, never pruned, and not session-scoped (a read in session A satisfies the guard for session B).
- Byte slicing of UTF-8 in truncation (`view.go:327`, `bash.go:825-826`, `fetch.go:272`) can split a rune.
- `bash` applies `truncateOutput` before `tail_lines`/`head_limit` (`bash.go:522-540`), so `TotalLines` is computed on already truncated text.
- The bash description states both "truncated at 30000 characters" and "cached over 300 lines or 15000 characters"; two overlapping mechanisms, the second always wins first in practice.

---

## Missing tools relative to current harnesses

| Capability | Claude Code | Codex CLI | opencode | Crush | Pando |
|---|---|---|---|---|---|
| Background shell + read output + kill | yes | yes (`exec_command`/`write_stdin`) | yes | `job_output`/`job_kill` | no |
| Parallel execution of read-only calls | yes | yes | yes | yes | no (serial) |
| `replace_all` / multi-edit | yes | n/a (patch) | yes | `multiedit` | no |
| Per-call `workdir` | n/a | yes | yes | yes | no |
| PDF / notebook read | yes | partial | partial | no | no (`pando convert` exists but is not wired into `view`) |
| LSP navigation (definition/references/hover) | LSP tool | no | yes | `references` | diagnostics only (code index covers part) |
| Download to file | via bash | via shell | — | `download` | no (and `curl`/`wget` are banned) |
| MCP resources (list/read) | yes | — | yes | yes | not in this tool set |

---

## Prioritised plan

1. **P0 batch (small, high value):** fix edit fall-through + history version (P0-2); disable or correct fuzzy strategies with tests (P0-1); byte cap + per-line truncation in the interceptor and default `fetch.max_length` (P0-4); trim-space check + panic recovery around tool runs (P0-6); tighten `safeReadOnlyCommands` and redirections (P0-5); reset read dedup on compaction and fix the stub (P0-3).
2. **Throughput:** exempt `view` from auto-cache and move thresholds to a context-aware byte budget (P1-1); concurrent read-only tool execution (P1-2); scanner buffer fixes in view/grep (P1-3, P1-4).
3. **Edit ergonomics:** `replace_all`, ambiguity message, post-edit snippet (P1-5); relax the read gate for `apply_patch` (P1-9); `edit`-only default for non-OpenAI/non-Claude families.
4. **Shell:** per-session shell, bash default, group kill with escalation, output cap, then background jobs + `workdir` (P1-7, P1-8).
5. **Discovery and token diet:** session-scoped `MarkDiscovered` + schemas in results (P1-6); make design/desktop/browser deferrable; rewrite grep/glob/ls/fetch/cache_read descriptions in the same style as bash/view; drop `priority`.
6. **Cleanup:** remove dead ACP branches, metadata content duplication, banned-command list.

Each item in 2-5 changes model-visible behaviour, so it should go through the golden wire-prompt tests and an evaluator run before/after, as the modernisation doc already prescribes.
