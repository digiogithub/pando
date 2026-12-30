---
created_at: 2026-12-30T19:34:15.387988763Z
updated_at: 2026-12-30T19:34:15.387988763Z
---
# Plan: Pando as MCP tool host for lightweight agents (PANDO-EP-0024)

Date: 2026-12-30. Status: DONE 2026-12-30 (P0 commit 2466dccc; P1-P4 see pando/changes/mcp_*_p1..p4). Decisions approved by José on 2026-12-30.

## Goal
A lightweight agent (to be developed by José, no built-in tools, small context) uses every Pando internal tool over MCP, like the rest of Pando's MCP tools.

## Current state (analysis 2026-12-30)
- `pando mcp-server` (stdio + HTTP, `cmd/mcp_server.go`) builds its tool list by hand in `buildMCPServerTools` (line ~346). The internal agent builds its own in `CoderAgentTools` (`internal/llm/agent/tools.go:138`). The two lists have drifted.
- Not exposed today: image_crop, code_find_references, kb_mark_outdated, diagnostics, pando_setup, tool_search, todo_write, session_history, skill, skill_propose, ask_user_question, cron_create/list/delete, schedule_wakeup, mesnada_await/note/swarm, Lua tools, agentd tools.
- `SetGlobalAutoApprove(true)` (`cmd/mcp_server.go:134`): no permission prompts; only opt-in flags (FileTools, SystemExecution, Design, GatewayExpose, SelfImprovement) and the HTTP token limit exposure.
- `SessionIDContextKey` is the MCP transport session id (`internal/mesnada/server/server.go:708 withToolContext`), not a pando.db session.
- Standalone process with `SkipLSP`: no diagnostics or LSP-based tools.
- The running app also embeds a Mesnada HTTP server with `/mcp` (`internal/app/app.go:800`), which does not carry the agent tool catalog.

## Tool classification
- Stateless, expose directly: image_crop, kb_mark_outdated, Lua tools. LSP-backed (need P3): diagnostics, code_find_references.
- Session-bound (need P1): todo_write, session_history, skill, skill_propose, mesnada_await/note/swarm.
- Agent-loop-coupled: ask_user_question via MCP elicitation (P2); cron/schedule_wakeup excluded (they inject prompts into Pando's loop; maybe a webhook later); agentd tools excluded (agentd has its own MCP).
- Sensitive: pando_setup only in an admin profile.

## Decisions
1. Primary endpoint inside the running instance (`pando serve`/`app`); `pando mcp-server` stays standalone.
2. Permissions `mcpServer.permissions: ask|auto|deny`, default `ask`: MCP elicitation, else Pando UI (in-instance), else deny. `auto` only explicit and on loopback. Dangerous and chained commands always ask.
3. Compact meta-tool mode is required (search_tools, describe_tool, call_tool over the catalog, reusing `internal/mcpgateway` catalog and pagination).
4. The lightweight agent does not exist yet: design for small context, and recommend it implements MCP elicitation.

## Phases (stories)
- P0 PANDO-US-0136: single `ToolCatalog(deps, profile)` used by agent and MCP; profiles coder/readonly/research; missing stateless tools; drift test.
- P1 PANDO-US-0137: bind MCP sessions to Pando sessions (create on initialize or `X-Pando-Session`); session-bound tools; calls visible in UIs.
- P2 PANDO-US-0138: permissions over MCP; ask_user_question via elicitation.
- P3 PANDO-US-0139: in-instance endpoint with LSP, token auth like `ensureMCPHTTPToken`.
- P4 PANDO-US-0140: compact mode; `pando mcp config --client <x>`.

## Risks
P2/P3: exposing bash and file writes over HTTP without prompts is a serious attack surface; today only opt-in flags and the token protect it.

Related: [[pando-mcp-gateway-implementation.md]], [[pando/changes/uiauto_exposure_docs_phase8.md]], [[pando/reports/mcp_server_context7_sourcegraph_exposure.md]].
