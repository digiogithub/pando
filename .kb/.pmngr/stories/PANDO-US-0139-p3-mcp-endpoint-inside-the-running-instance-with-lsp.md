---
id: PANDO-US-0139
type: story
title: "P3: MCP endpoint inside the running instance with LSP"
status: done
priority: high
parent: PANDO-EP-0024
labels: [mcp]
created: 2026-12-30T19:34:02Z
updated: 2026-12-30T20:06:06Z
closed: 2026-12-30T20:06:06Z
---

## Description
Serve the tool host from pando serve/app (token auth like ensureMCPHTTPToken), with LSP so diagnostics and code_find_references work. pando mcp-server keeps the standalone mode.
## Acceptance Criteria
- Live test from an MCP client against a running instance.
