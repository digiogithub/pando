---
created_at: 2026-12-23T20:15:15.235568233Z
updated_at: 2026-12-23T20:15:15.235568233Z
tags:
    - pando
    - change
    - tools
    - performance
---
# It3: tool surface performance (2026-12-23)

Plan: [[pando/plans/tools-harness-review-iterations-2026-12.md]]. Previous: [[pando/changes/it2-prompt-cache-models-memory.md]]. Detail: [[pando/features/parallel-tool-calls.md]].

Commits (jj, on top of It2):
- fix(fetch): fetch.go/fetch_browser.go/fetch_test.go — auto = net/http first, browser fallback only for JS-rendered pages (tiny text+scripts, noscript javascript, #root/#__next/ng-app), 401/403/429/503, network errors; content-type classification + sniffing (JSON pretty for json/markdown/auto, raw text/xml/source, office/PDF via internal/convert, binary message); html parse cleaner (no regex; pre/code verbatim; header kept if it has h1-h6); exec.CommandContext + procgroup kill; 15 min cache 64 entries keyed url+format+browser.
- fix(tools): internal/search/linescan.go NewLineScanner (1 MiB line cap, truncates); view/grep long lines; grep files_with_matches paths only, content lines cut at 500 chars; edit replace_all (exact only, "(N occurrences)"); mesnada_wait_task default 10 min cap 60 → still_running; glob/grep descriptions trimmed (~630 tokens).
- perf(tools): tools.IsDeferredBuiltin + DeferredBuiltinSummary; policy defers design_/desktop_/browser_, cron/schedule_wakeup, code index admin, mesnada list/cancel/output/note/swarm, kb_delete_document, kb_mark_outdated, pando_setup, pando_stats, sourcegraph in auto mode regardless of maxDirectTools (only when tool_search available); MCP/Lua keep threshold. Force-load via toolDiscovery.nonDeferredTools. tool_search uses session bucket (SessionToolDiscoverer/MarkDiscoveredFor) and returns parameters/required. 56 builtins 21.2k -> 6.8k schema tokens (chars/4).
- perf(agent): tool_parallel.go executeToolCalls — consecutive parallelSafeToolNames run up to 8 concurrently, others are barriers, ordered publish, per-call panic recovery, cancel stops all; fetch/web search/MCP stay sequential (permission prompts). Permission denial now stops remaining calls. PANDO_PARALLEL_TOOL_CALLS=0 disables (docs/configuration.md).

Verified: go build ./..., go test ./... -count=1 all ok, agent tests with -race ok.
Follow-ups: web searches can't parallelise until permission service can pre-check; skill/tool_search shared state assumed thread-safe.
