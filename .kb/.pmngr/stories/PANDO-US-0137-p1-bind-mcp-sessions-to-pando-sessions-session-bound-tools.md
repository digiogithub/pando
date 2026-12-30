---
id: PANDO-US-0137
type: story
title: "P1: bind MCP sessions to Pando sessions; session-bound tools"
status: done
priority: high
parent: PANDO-EP-0024
labels: [mcp]
created: 2026-12-30T19:33:58Z
updated: 2026-12-30T19:53:15Z
closed: 2026-12-30T19:53:15Z
---

## Description
Create a Pando session on MCP initialize or reuse one from header X-Pando-Session; SessionIDContextKey becomes that id. Expose todo_write, session_history, skill, skill_propose, mesnada_await/note/swarm.
## Acceptance Criteria
- Tool calls recorded in the Pando session and visible in WebUI/TUI/desktop.
- Read-before-edit guard works per bound session.
