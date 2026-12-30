---
id: PANDO-EP-0024
type: epic
title: Pando as MCP tool host for lightweight agents
status: done
priority: high
labels: [mcp, tools, security]
created: 2026-12-30T19:33:47Z
updated: 2026-12-30T20:09:28Z
started: 2026-12-30T19:39:10Z
closed: 2026-12-30T20:09:28Z
---

## Description
Expose every Pando internal tool over MCP so a lightweight agent (still to be developed, with no built-in tools) can use them, like the rest of Pando's MCP tools. Plan: KB `pando/plans/mcp_tool_host_lightweight_agents.md`.

Decisions (José, 2026-12-30):
- Primary endpoint inside the running instance (`pando serve`/`app`); `pando mcp-server` stays as the standalone mode.
- Default permissions `ask`: MCP elicitation, else Pando UI, else deny. `auto` only when explicit and on loopback.
- Compact meta-tool mode is required: the target agent has a small context.

## Acceptance Criteria
- One tool catalog shared by the internal agent and MCP, with a drift test.
- MCP sessions bound to real Pando sessions; session-bound tools work.
- Permission prompts honoured over MCP; dangerous and chained commands always ask.
- In-instance endpoint with LSP; compact mode; `pando mcp config --client`.
