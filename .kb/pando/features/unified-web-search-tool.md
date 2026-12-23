---
created_at: 2026-12-23T21:34:56.223293123Z
updated_at: 2026-12-23T21:34:56.223293123Z
tags:
    - feature
    - web_search
    - tools
---
# Unified `web_search` tool (2026-12-23)

Owner decision 2026-12-23: replace brave_search / exa_search / perplexity_search with one model-facing `web_search` tool. Review ref: /tmp/pando-review/02-advanced-tools.md P2 (overlap; Exa 4000 chars x up to 100 results).

## Schema
- `query` (required), `max_results` (int, default 8, cap 20), `recency` (day|week|month|year), `domains` (string array; `site` string/CSV also accepted).
- `mode` (links|answer): only in schema when Perplexity is configured.
- `engine` (auto + configured engines): only in schema when >= 2 engines configured.
- Legacy params accepted: count, num_results, freshness (pd/pw/pm/py), search_recency_filter (hour -> day).

## Routing
- Configured engines = enabled + key, order brave, exa, perplexity (`config.InternalToolsConfig.WebSearchEngines()`).
- answer mode -> perplexity first; links -> brave, exa, perplexity. Explicit engine first, others as fallbacks. Unconfigured explicit engine -> error listing available.
- Engine error -> next engine, output carries "Note: X failed (...); fell back to Y". All fail -> error response.
- answer mode without Perplexity -> links + note.
- Legacy call name (call.Name brave_search/exa_search/perplexity_search via alias) prefers that engine; perplexity_search defaults to answer mode.

## Output
`web_search (engine): query`, notes, numbered `N. Title (date)\n   url\n   snippet` (snippet <= 300 runes, HTML stripped). Answer mode: answer (<= 4000 chars) + Sources [n] title - url. Exa requests numResults = max_results (<= 20) and highlights maxCharacters 1000.

## Other changes
- Backends: internal/llm/tools/search_{brave,exa,perplexity}.go are now plain functions (URL vars for tests); old tool structs removed.
- aliases.go: brave_search, exa_search, perplexity_search, google_search, search_web, websearch -> web_search.
- builtin_names.go: web_search added (legacy names kept). Not deferred.
- agent/tools.go + cmd/mcp_server.go register NewWebSearchTool when any engine configured; nativeSearchDuplicates now hides web_search.
- Permission: one request per call, ToolName web_search, Action web_search (sequential, not in parallel-safe list). Users who "always allowed" an old tool name get re-prompted once.
- Prompt: capabilities.DetectWebSearchDetails reads config engines when `web_search` present; web_search.md.tpl rewritten (mentions answer mode if Perplexity). Goldens unaffected.
- toolmeta + ACP tool_render: legacy names render like web_search (Fetch kind, query title).
- Settings labels (TUI, web-ui, nativeui): "Web search · Brave/Perplexity (answer mode)/Exa" + explanatory text. Config keys/env unchanged.
- Docs: docs/configuration.md new "Web search (`web_search`)" section, native tools note, prompt-templates.md, agentsmd template.
- llmproxy/search.go unchanged (no tool names).

## Token delta
Old three schemas 4328 bytes (~1080 tokens) when all configured; new 1120 bytes (~280 tokens) all configured, 815 bytes with one engine.

## Verification
internal/llm/tools/web_search_test.go: routing table, fallback, all-fail, answer mode, explicit engine, legacy names/params, aliases, schema enum, output caps, Exa request caps (httptest), Brave error status. go build ./..., vet, go test ./internal/llm/... ./internal/config/... ./internal/llmproxy/... ./internal/api/... ./internal/toolmeta/... ./internal/mesnada/... ./cmd/... pass; web-ui typecheck pass.

Open: OpenAI Responses native web_search does not hide Pando's web_search (NativeWebSearchActive is Anthropic-only); pando-docs site not updated.
