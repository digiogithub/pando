# Pando advanced tools review (web search, fetch, browser, desktop, RAG/memory, misc)

Date: 2026-12-23. Scope: `internal/llm/tools` (search_*, context7, sourcegraph, fetch*, browser_*, desktop_*, remembrances_*, graph_tools, design*, image_crop, lua_tools, mesnada*, pando_setup, session_cron, skill), `internal/browser`, `internal/uiauto`, `internal/rag`, plus how these tools are assembled and shown to the model (`internal/llm/agent/tools.go`, `internal/llm/tooldiscovery`). This was a read-only review. No repo files were changed.

How claims were checked:
- **[V]** = verified. Either I read the code path end to end, or I ran it through a throwaway test injected with `go test -overlay` (file kept in `/tmp/pando-review/overlay/`, nothing written to the repo).
- **[G]** = guess or external knowledge that needs confirming.

---

## 0. Measurements [V]

Overlay test `TestZZReviewToolSizes`: every built-in tool constructed, then `{name, description, input_schema}` serialised the way providers receive it.

| | value |
|---|---|
| Built-in tools when all features are on (no MCP, no Lua) | **96** |
| Schema bytes | **131 KB, about 33k tokens** sent on every request |
| Biggest groups | design 24 KB (~6k tok), desktop 19 KB (~4.7k), code_* 12 KB (~3k), mesnada 11.6 KB (~2.9k), browser 7.6 KB (~1.9k), kb 6.5 KB, sourcegraph 4.7 KB |
| Biggest single tools | sourcegraph 1180 tok, mesnada_spawn_agent 1175, bash 1151, grep 1065, design_critique 862, fetch 748 |

Overlay test `TestZZReviewFetchClean`:
- `cleanHTMLContent` on `<pre><code>… loadConfig(content="abc"); window.foo = bar;</code></pre><p>font="Arial" is set</p>` gives `loadConfig(c);`. The `window.foo = bar;` line is deleted, and `font="Arial"` becomes `f`. `<header><h1>Title</h1></header>` is dropped entirely.
- A JSON body that goes through the browser/curl path turns into `<html><head></head><body>{&#34;a&#34;…`. With `format=json` the result is **"Failed to format JSON: invalid character '<'"**. With `format=auto` the result is markdown-escaped (`\[1,2\]`).
- `fetch format=text` on a 420 KB HTML page returns **one line of 420 KB**. After `InterceptToolResponse` the output is **420,393 bytes**: auto-caching makes it slightly *larger* instead of shorter.

---

## 1. Bugs and robustness

### P0

**B1. Closing a browser session deletes the user's real Chrome/Edge profile. [V by code reading]**
- `ResolveBrowserInstall` → `detectBrowserProfile` fills `UserDataDir` from real profiles: `~/.config/google-chrome`, `~/Library/Application Support/Google/Chrome`, `%LOCALAPPDATA%\…\User Data` (`internal/browser/detect.go:72-75,227-235`). The settings UIs also auto-fill it (`internal/tui/page/settings.go:3064,5572`).
- `startBrowserProcess` returns that `userDataDir` as its "tempDir" result (`internal/llm/tools/browser_session.go:246`). It is stored in `sess.tempDir` (`:160,183`).
- `CloseBrowserSession` and `CloseAllBrowserSessions` then run `os.RemoveAll(sess.tempDir)` (`:281`, `:302`). They are called on session delete (`internal/session/session.go:417`), on mesnada session end (`internal/mesnada/server/server.go:394`) and on app shutdown (`internal/app/app.go:2592`).
- This only happens when the user's browser was **not** running when Pando launched it. Otherwise the profile lock forces the temp-profile fallback.
- Fix:
  - Keep `tempDir` only for directories Pando created (`startBrowserWithTempProfile`). `startBrowserProcess` must return `""` when it uses a caller-supplied directory.
  - Add a regression test.
  - Separately, stop defaulting to the user's real profile (see B6).

**B2. `google_search` uses the Google Custom Search JSON API (`search_google.go:20`). That API shuts down on 2027-01-01, 9 days from today. [V by web search]** It is already closed to new customers, so new users cannot get a key today. Fix: mark it deprecated in the description and settings, stop exposing it after the date, and point users at Brave, Exa or provider-native search (§3).

### P1

**B3. In the default `browser=auto` mode, fetch practically never uses plain HTTP. [V]**
- `getDefaultFetchBrowser` tries chrome, then firefox, then **curl**, and curl is installed almost everywhere (`fetch_browser.go:170-185`).
- The output is always parsed as `text/html` (`fetch.go:217`). As a result, JSON APIs, raw source files and plain text are HTML-wrapped and escaped, and `format=json` fails (measured above).
- Every default fetch also starts a full headless Chrome (1–3 s, and `--virtual-time-budget=5000` can add up to 5 s).
- The Content-Type logic in the HTTP path is dead code in the default configuration.
- Fix:
  - Default to HTTP first.
  - Fall back to a browser only for `text/html` responses that look JS-rendered (empty `<body>`, `<noscript>`, very low text-to-markup ratio), or on 403/challenge pages.
  - Never route curl output through the HTML cleaner.

**B4. The HTML cleaner corrupts content. [V]**
- `fetch_browser.go:214` uses `(?i)(on\w+)="[^"]*"` with no word boundary. It removes any `…on<word>="…"`, which hits `content=`, `font=`, `config=` and `json=` inside text and code samples.
- `:221` and the following line-anchored `window.x = …;` / `var x = …;` patterns delete lines of JS documentation examples.
- `skipHTMLNode` drops every `<header>` (`:287`), which loses article titles.
- The regexes are compiled on every call.
- Fix: remove the regex pass. `html.Parse`, then drop `script`, `style` and `on*` *attributes* on element nodes only. Use a readability-style main-content extractor (for example `go-shiori/go-readability`) before markdown conversion.

**B5. Browser fetch timeouts leak processes, and fetch ignores cancellation. [V]**
- `exec.Command` is used without a context (`fetch_browser.go:76,111,144`).
- `fetchWithBrowser` returns on `time.After` (`:368`) but leaves Chrome, Firefox or curl and the goroutine running.
- The user's Esc (ctx) is ignored.
- Fix: `exec.CommandContext(ctx)` with `WaitDelay`, and kill the process group.

**B6. Browser tools have no permission checks, and they run on the user's real logged-in profile by default.**
- [V] `browser_navigate`, `browser_evaluate` (arbitrary JS), `browser_click` and `browser_fill` have no permission service (`agent/tools.go:176-186`), unlike fetch and desktop.
- [V] Together with the profile auto-detection in B1, a prompt-injected page can make the agent run JS with the user's cookies.
- Fix:
  - Default to an isolated temp or Pando-owned profile, and make the real profile an explicit opt-in.
  - Ask permission for `browser_evaluate` and for cross-origin `browser_navigate`, or reuse the fetch permission keyed by domain.

**B7. Browser operations cannot be cancelled. [V]** `getBrowserCtxWithTimeout` derives from `sess.ctx` and not from the tool ctx (`browser_session.go:512`), so Esc waits up to `BrowserTimeout`. Fix: merge the two contexts (`context.AfterFunc(pandoCtx, cancel)`).

**B8. `browser_screenshot` always takes a full-page screenshot. [V]** The default branch also calls `FullScreenshot` (`browser_screenshot.go:94-95`), so `full_page=false` does nothing. Long pages are then shrunk to a 1568 px long side by the image pipeline and become unreadable. Fix: default to a viewport `CaptureScreenshot`.

**B9. A single long line defeats the cache preview, so a fetch result can bloat the context without limit. [V]**
- `InterceptToolResponse` previews 200 *lines* with no byte cap (`cache_interceptor.go:70`, `cache.go:217`).
- `fetch format=text` collapses the whole page into one line (`fetch.go:342`), and minified JSON or HTML is also one line. Up to `FetchMaxSizeMB` (10 MB) can therefore reach the prompt in one tool result. The preview is bigger than the original (measured).
- Fix: cap the preview at about 8–12 KB, cut on a rune boundary, and paginate long lines by byte offset in `cache_read`.
- Also, `applyFetchMaxLength` slices bytes and can split a UTF-8 rune (`fetch.go:272`).

**B10. Screenshot coordinates do not match `desktop_click_at` coordinates. [V by code reading]**
- `uiauto.Manager.Screenshot` downsizes to a 1568 px long side (`internal/uiauto/manager.go:953`; `imageopt/tiers.go:11`). `desktop_screenshot.go:100` then normalises a second time, which wastes CPU.
- `desktop_click_at` expects real screen pixels, but the result carries no scale information. On a 4K display the image is about 2.45x smaller.
- Only `grid:true` helps. The grid is drawn *before* the downscale, so its labels shrink too ([G] they may be illegible on 4K).
- Fix: either return `{scale, width, height}` text next to the image, or (better) accept coordinates in screenshot space and rescale on the server, as Anthropic's computer-use reference implementation does.

**B11. Unbounded waits and buffers. [V]**
- `mesnada_wait_task` with no `timeout` waits forever (`mesnada.go:641-650` → `orchestrator.go:1295`), and it blocks the serial tool loop (P1-6).
- Browser `consoleLogs` and `networkLog` grow without a cap until the model reads them with clear (`browser_session.go:322,342`).
- `GetOrCreateBrowserSession` holds the global registry mutex while starting the browser, for up to about 10 s (`:91`). This blocks every other session's browser tools.
- `lastUsed` is recorded but nothing reaps idle sessions.

### P2

- **[V] `image_crop` is missing from `builtinToolNames`** (`builtin_names.go`). `ClassifySource` therefore sees its underscore and labels it `mcp` (`tooldiscovery/policy.go:203`), so it is deferred whenever discovery activates.
- **[V] The gateway path in `CoderAgentToolsWithMesnada` does not register `image_crop` or `pando_stats`**, while the non-gateway path does (`agent/tools.go:248-262` vs `:205-221`). The two paths duplicate about 80 lines of internal-tool wiring. Extract one `internalTools(cfg, perms)` helper.
- **[V] Error and status handling in search and fetch:**
  - Non-200 search responses return the full API error body, up to 5 MB (`search_brave.go`, `search_exa.go`, `context7.go`).
  - A non-200 fetch returns only the status code, with no body excerpt (`fetch.go:249`), so the model cannot see 404 or 403 pages or challenge text.
  - Transport errors are returned as Go errors without a hint about retrying.
- **[G] `firefox --dump-dom` is not a Firefox CLI flag**, as far as I know (Firefox headless supports `--screenshot`), so the Firefox backend likely never works.
- **[V] `browser_navigate` returns the requested URL, not the final one**, plus a constant `"status":"loaded"`. There is no HTTP status and no redirect info.
- **[V] `hybrid_search_remembrances`:**
  - It runs the KB, events and per-project code searches one after another (`rag/hybrid.go:47-117`).
  - It sorts raw scores from different retrievers together (`:119`). [G] These scores are on different scales. Use RRF over per-source ranks instead.
  - Code hits only carry `DocString` as content, which is often empty.
  - Session hits return the full `Event.Content` and metadata maps as JSON.
- **[V] `mesnada_wait_task` returns the whole `task` object and also a separate `output_tail`.** [G] The task likely already includes the tail.

---

## 2. Performance and token cost

1. **[V] Tools run one at a time** (`agent/agent.go:2248`, a plain `for` loop). Modern models emit parallel calls: several `web_search`, `kb_search` + `code_hybrid_search`, `view` ×N. Run read-only tools (search, fetch, view, grep, glob, kb/code search, desktop_observe/read, browser_get_content) concurrently with `errgroup`. Keep mutating tools and permission prompts serial, and preserve result order.
2. **[V] About 33k tokens of tool schema on every request**, and none of it is ever deferred. `DefaultPolicyConfig` only defers `mcp` and `lua` (`tooldiscovery/policy.go:45`), and `ClassifySource` marks every built-in as `internal`/`rag`/`mesnada`, which are always visible. `tool_search` already exists but only helps with MCP.
   - Recommended default deferred set: design_* (12), desktop_* (12), browser_* except navigate/get_content, code admin tools (index_project, index_status, delete_project, reindex_file, get_project_stats, list_projects), kb_delete_document / kb_mark_outdated, mesnada_swarm/note/cancel/list, cron_*.
   - That saves roughly 15–20k tokens per request. Prompt caching hides the cost but not the attention and selection overhead.
   - With Anthropic models, consider the native `defer_loading` + tool search tool, so deferred tools stay inside the cached prefix. [G] Check the current API version.
3. **Shrink descriptions.**
   - Sourcegraph (1.2k tok) for a niche tool.
   - The search tools spend lines on "REQUIREMENTS: set API key", which is useless once the tool is registered.
   - The fetch description has 40 lines of FEATURES/TIPS.
   - Target ≤ 400 tokens per tool, and move tips into a skill.
4. **Fetch:**
   - No response cache. Claude Code caches for 15 minutes; add a per-session LRU keyed by URL+format.
   - No readability extraction.
   - No prompt-directed extraction. Claude Code's WebFetch(url, prompt) runs a small model over the page and returns only the answer. Pando already has a `decisionModel` and Fable/Haiku-class models; a `prompt` parameter would cut 10–50k-token pages to under 1k.
5. **Search result sizes:**
   - Exa asks for 4000-char highlights per result, up to 100 results (`search_exa.go:146`), so the worst case is about 400 KB. [G] `maxCharacters` may not be a valid highlights option in the current Exa API. Default to 5 results and about 1k chars.
   - Context7 defaults to 10,000 tokens per call (`context7.go:206`). Default to 3–5k.
   - Perplexity defaults to `sonar-pro`, the expensive one. [G] `sonar-reasoning` may be deprecated in favour of `sonar-reasoning-pro`, and the cheap `sonar` model is not offered.
6. **Output format:**
   - Structured responses use TOON. That works well for uniform arrays (search hits, kb results).
   - Desktop already renders a compact text tree, which is the right choice.
   - Hybrid and KB search embed free-form `metadata` maps, which TOON cannot tabulate, so they fall back to verbose JSON. Project the metadata to a few fixed columns (path, score, updated_at, tags) and keep `chunk_content` last.
7. **Browser:**
   - Each browser session is a full Chrome with network and console listeners.
   - Obscura and Lightpanda are good lightweight defaults for read-only browsing. Consider making the fetch "JS-render fallback" use the existing session browser (or Obscura) instead of spawning a new `chrome --dump-dom` each time.

---

## 3. Tool UX for modern models

### 3.1 Overlap and confusion

| Need | Pando exposes | Problem |
|---|---|---|
| Web search | google_search, brave_search, exa_search, perplexity_search, sourcegraph, c7_* | Up to 4 engines with near-identical "WHEN TO USE" text. The model picks arbitrarily or calls several. |
| Read a URL | fetch (5 backends), browser_navigate + browser_get_content, desktop_observe(app_id=browser) | Three paths. Fetch's own "browser" parameter duplicates the browser tools. |
| Recall prior knowledge | kb_search_documents, hybrid_search_remembrances, recall, search_events, session_history, code_hybrid_search, kb_related_documents | Seven entry points. CLAUDE.md itself needs a paragraph to explain which one to use. |
| Store knowledge | kb_add_document (with a `memory` tag + key mode), remember, save_event | Three write paths, and two of them (remember, and kb_add with tag memory) share the same storage. |

Recommendations:
- **One `web_search` tool** with an internal provider router: provider-native when available, otherwise whichever key is configured (Brave, then Exa, then Perplexity), plus an optional `provider` enum for power users. The `mode` options would be `links | answer` (Perplexity or Exa answer) and `code` (Sourcegraph).
- **One `web_fetch(url, prompt?, format?, offset?)`**, HTTP-first with automatic JS fallback. Browser automation then stays a separate, deferred toolset for interaction.
- **One `memory_search(query, sources=[kb,memory,sessions,code], limit)`** backed by RRF, and **one `memory_write`**. Keep `kb_get_document` and the `code_*` navigation tools. Defer the admin tools.

### 3.2 Comparison with other harnesses (from public docs at my knowledge cutoff, [G] for exact current versions)

| Harness | How it exposes search, fetch and computer use |
|---|---|
| Claude Code | `WebSearch` is Anthropic's server-side `web_search`. `WebFetch(url, prompt)` gets an HTML→MD conversion plus small-model extraction, a 15-minute cache, HTTP→HTTPS upgrade, cross-host redirects reported back, and an `offset` for paging. MCP tools are deferred behind ToolSearch. Computer use is a separate skill/tool (screenshot + coordinates). |
| Codex (OpenAI) | The native Responses `web_search` tool. No generic fetch. Shell is the fallback. |
| opencode | `webfetch` (text/markdown/html, 5 MB cap, timeout), and `websearch`/`codesearch` backed by Exa. Few tools overall. |
| Hermes Agent | `web_search` / `web_extract` (Firecrawl, Tavily and others, with LLM summarisation of long pages). Browser tools are driven by **accessibility snapshots with element refs** (agent-browser / Browserbase), not CSS selectors. |
| Playwright MCP | `browser_snapshot` returns an ARIA tree with `ref`s, and every action takes a `ref` and returns a fresh snapshot. This is the de-facto standard that models are trained on. |

Gaps in Pando:
- `browser_click`/`browser_fill` need the model to guess **CSS selectors**. Pando already has ref-addressed accessibility snapshots in `uiauto` with a CDP backend. Exposing a `browser_snapshot` that returns `@snap:eN` refs, and letting browser actions take refs, would unify browser and desktop.
- Desktop has no right-click, double-click, drag, hover or mouse-move, and no "type at coordinates". These are all standard computer-use actions.

### 3.3 Provider-native server tools Pando does not use [V: no references in code]

A grep for `web_search_*`, `web_fetch_*`, `computer_*`, `defer_loading` and `google_search` grounding found nothing.

- **Anthropic** (Claude 5 family): server-side `web_search` and `web_fetch` (with citations, domain allow/deny lists and `max_uses`), the `computer` tool (the model is trained on its exact action schema and coordinate space), and `tool_search` + `defer_loading`.
- **OpenAI**: the Responses `web_search` tool.
- **Gemini**: `google_search` grounding and `url_context`.
- **Others**: xAI live search and Perplexity are search-native.

Proposal:
- Add a provider capability flag. When the active model supports native search or fetch, send the server tool instead of (or ahead of) Pando's `web_search`/`fetch`. Results are billed per search but need no keys and give better ranking, and they stream citations.
- For computer use on Claude models, offer an optional adapter that maps the native `computer` tool onto `uiauto` (screenshot, coordinate actions with server-side scaling), and keep the accessibility tools for structured work. Hybrid works best: accessibility-tree first, vision fallback.

---

## 4. Other tools (short notes)

- **skill.go**: fine. Truncation is UTF-8-safe and resource paths are checked against the skill's resource list or resolved safely.
- **lua_tools**: names come from user Lua. When they contain `_` they are classified as `mcp`, which is the intended deferral.
- **session_cron, pando_setup, design_\***: no robustness issues found in a skim. Design (12 tools, ~6k tokens) should be deferred until a design task starts, or loaded by a `/design` skill.
- **mesnada**: `mesnada_spawn_agent` description is 1.2k tokens. Move the engine and model guidance into a skill or the system prompt section shown only when delegation is enabled.
- **sourcegraph**: [G] check that the unauthenticated public sourcegraph.com stream API is still offered. Its terms changed in 2024–2025.
- **context7**: uses `/api/v1` with no API key. [G] Context7 has moved to keyed v2 endpoints, and v1 may be rate-limited or deprecated. Add a `Context7APIKey` setting.

---

## 5. Prioritised improvement list

| # | Pri | Change | Files |
|---|---|---|---|
| 1 | P0 | Never `RemoveAll` a non-temp user-data dir; default the browser to an isolated profile | `browser_session.go:160,246,281,302`; `internal/browser/detect.go` |
| 2 | P0 | Deprecate and auto-disable `google_search` before 2027-01-01; migration notice in settings | `search_google.go`, `agent/tools.go:156,298` |
| 3 | P1 | Fetch: HTTP-first, browser only as JS-render fallback; keep Content-Type; `CommandContext`; drop the regex cleaner; readability extraction; add `prompt` (small-model extraction) and a 15-minute URL cache | `fetch.go`, `fetch_browser.go` |
| 4 | P1 | Cap the cache preview by bytes and support byte-offset paging of long lines | `cache_interceptor.go:70`, `cache.go:217` |
| 5 | P1 | Defer the built-in long-tail toolsets by default (design, desktop, most browser, code admin, cron, mesnada extras); trim descriptions to ≤400 tokens | `tooldiscovery/policy.go:30-46,183-207`, tool descriptions |
| 6 | P1 | Run read-only tool calls in parallel | `agent/agent.go:2248` |
| 7 | P1 | Browser: permission for evaluate and navigate, ctx cancellation, viewport screenshot by default, bounded log buffers, idle reaper, no global lock while launching | `browser_*.go`, `browser_session.go:91,512` |
| 8 | P1 | Desktop: return the screenshot scale, or accept image-space coordinates and rescale; normalise only once; add right/double-click and drag | `desktop_screenshot.go`, `desktop_click_at.go`, `uiauto/manager.go:921-958` |
| 9 | P1 | Provider-native server tools (Anthropic web_search/web_fetch/computer/tool_search, OpenAI web_search, Gemini grounding) behind a capability flag | providers + `agent/tools.go` |
| 10 | P2 | Merge search engines into one `web_search` router; merge recall tools into `memory_search` (RRF, parallel per source) + `memory_write` | `search_*.go`, `remembrances_*.go`, `rag/hybrid.go` |
| 11 | P2 | Browser ARIA snapshot with refs (reuse the uiauto CDP backend) instead of CSS selectors | `browser_interact.go`, `uiauto/platform/browser` |
| 12 | P2 | Lower result-size defaults (Exa 5 results / 1k chars, Context7 4k tokens); truncate error bodies to 2 KB; add `image_crop` to builtins; dedup the gateway and non-gateway wiring; timeout default for `mesnada_wait_task` | various |
