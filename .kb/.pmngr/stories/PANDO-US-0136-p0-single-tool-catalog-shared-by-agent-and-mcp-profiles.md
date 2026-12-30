---
id: PANDO-US-0136
type: story
title: "P0: single tool catalog shared by agent and MCP, profiles, missing stateless tools"
status: done
priority: high
parent: PANDO-EP-0024
labels: [mcp]
created: 2026-12-30T19:33:57Z
updated: 2026-12-30T19:39:09Z
closed: 2026-12-30T19:39:09Z
---

## Description
Refactor CoderAgentTools (internal/llm/agent/tools.go) and buildMCPServerTools (cmd/mcp_server.go) into one ToolCatalog(deps, profile). Profiles: coder, readonly, research. Expose missing stateless tools: image_crop, kb_mark_outdated, Lua tools (code_find_references/diagnostics need LSP, see P3).
## Acceptance Criteria
- Drift test: every internal tool is exposed or explicitly excluded with a reason.
- Excluded: agentd tools (agentd has its own MCP), cron/schedule_wakeup (need agent-loop delivery), pando_setup outside an admin profile.
