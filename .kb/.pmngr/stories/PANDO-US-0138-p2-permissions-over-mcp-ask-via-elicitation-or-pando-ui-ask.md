---
id: PANDO-US-0138
type: story
title: "P2: permissions over MCP (ask via elicitation or Pando UI), ask_user_question"
status: done
priority: high
parent: PANDO-EP-0024
labels: [mcp]
created: 2026-12-30T19:34:00Z
updated: 2026-12-30T19:58:44Z
closed: 2026-12-30T19:58:44Z
---

## Description
Replace SetGlobalAutoApprove(true) with mcpServer.permissions ask|auto|deny (default ask). Ask goes through MCP elicitation/create when the client supports it, else Pando UI (in-instance), else deny. auto only explicit and loopback. ask_user_question via elicitation.
## Acceptance Criteria
- Dangerous and chained commands always ask; tests for each path.
