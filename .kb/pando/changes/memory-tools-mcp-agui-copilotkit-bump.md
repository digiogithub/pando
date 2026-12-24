---
created_at: 2026-12-24T23:06:20.879065561Z
updated_at: 2026-12-24T23:06:20.879065561Z
---
# memory_search/memory_write over MCP, AG-UI legacy lists, CopilotKit example bump (2026-12-25)

Follow-up of [[pando/changes/enricher-memory-search-agents-md-template.md]]. Local jj commits, not pushed.

## feat(mcp) f6420815
- cmd/mcp_server.go and internal/mesnada/server/tools.go (buildRemembrancesLLMTools) now list memory_search and memory_write next to the finer tools (kept for compatibility).
- AGENTS.md template (internal/agentsmd/template.md) names the unified pair first; finer tools as "older setups" fallback.
- Test: internal/mesnada/server/tools_memory_test.go.

## fix(agui) da8ee804
- Problem: tool discovery defers the legacy recall tools behind tool_search before the AG-UI allow/deny filter runs, and an allow-list drops tool_search, so a list naming kb_search_documents left no memory tool.
- internal/llm/tools/memory_scope.go ScopeUnifiedMemoryTool narrows memory_search legs / memory_write modes to what the legacy names allow (kb_search_documents->kb, recall->memories, search_events->events, hybrid_search_remembrances->kb+events+code; kb_add_document->document mode, remember->fact mode). tools.SupersededTools is the inverse of SupersedingTool.
- internal/agui/agentpool.go filterAGUITools uses scopeUnifiedAGUITool: unified name matched => whole tool; legacy names => scoped, never widened; deny on a legacy name removes that capability.
- Tests: internal/llm/tools/memory_scope_test.go, internal/agui/agentpool_test.go.

## chore(deps) 5c20d118 (examples/copilotkit)
- @ag-ui/client ^1.0.7, @copilotkit/* ^1.93.1, next ^16.5.3, react ^19.3.1, hono ^4.13.28, @types/node ^24, @types/react ^19.3.4; TS stays 5.
- zod: global override ^4.6.6; zod 3.25.76 remains nested under @a2ui/web_core (0.19.1) and @copilotkit/a2ui-renderer (1.93.1) which pin zod 3 and break under zod 4 (ZodType.prototype.describe at prerender). Dependabot #180 may stay open until upstream moves.
- next.config.mjs turbopack.root/outputFileTracingRoot = repo root (linked SDK); page.tsx key by index; tsconfig rewritten by next build.
- next build needs a reachable Pando AG-UI endpoint (registerPandoCopilotKit at module load) - pre-existing.

Verified: go build ./..., go vet touched packages, go test ./internal/agui ./internal/llm/... ./internal/mesnada/... ./cmd ./internal/agentsmd all ok; example tsc + next build ok (subagent, worktree).
