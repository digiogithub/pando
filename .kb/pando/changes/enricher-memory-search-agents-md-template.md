---
created_at: 2026-12-24T14:15:09.673207571Z
updated_at: 2026-12-24T14:15:09.673207571Z
---
# Context enricher on memory_search + AGENTS.md template aligned (2026-12-24)

Follow-up of [[pando/changes/it11-analysed-improvements-v1.25.0.md]] (open item: enricher and agentsmd still used old recall tool names). Local jj commit 423db029, not pushed.

## What changed
- `internal/llm/agent/tools.go` `ContextEnricherAgentTools`: now memory_search (KB, facts, events, code fused by RRF) + kb_get_document, kb_related_documents (wiki links on), code_hybrid_search, code_find_symbol, code_find_references, code_get_symbols_overview, code_search_pattern, code_related_files, code_list_projects, glob/grep/ls/view. Removed kb_search_documents, recall, search_events, hybrid_search_remembrances (redundant schema tokens and round trips in a 60 s loop).
- `internal/llm/prompt/templates/agents/context-enricher.md.tpl`: triage (answer NO_RELEVANT_CONTEXT with no tools for greetings/unrelated/self-contained messages), one broad memory_search with noun-style query, drill-down list matching the real tool set (code_impact_analysis was named but never registered), parallel calls, ~6 call budget, prefer non-outdated/most recent decision, cite line numbers only after seeing them, facts only from tool output.
- `internal/llm/prompt/context_enricher.go` `ContextEnricherAgentPrompt` (legacy fallback) reads the embedded template and strips its leading comment instead of keeping a duplicated string. Template must stay free of template actions.
- `internal/llm/prompt/builder.go`: retrieval-only agent (context-enricher) skips the `capabilities/remembrances` section, which told it to save with memory_write.
- `internal/agentsmd/template.md` + `agentsmd.go` Prompt: memory_search / memory_write as primary names, with MCP-server equivalents (kb_search_documents, hybrid_search_remembrances, recall, kb_add_document, remember), because Pando's MCP server (cmd/mcp_server.go, mesnada server) does not expose memory_search/memory_write.

## Verification
New tests: prompt/context_enricher_test.go (fallback == template, no old names, enricher prompt lacks Knowledge Management), agent/context_enricher_tools_test.go (tool set), agentsmd tests extended. `go vet` touched pkgs; `go test ./internal/llm/... ./internal/app/... ./internal/agentsmd/... ./cmd/...` all ok.

## Open
- Expose memory_search/memory_write in the MCP server? Would simplify AGENTS.md wording.
- AG-UI allow-lists (internal/agui/agentpool.go) still name old recall tools.
