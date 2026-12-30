---
id: PANDO-US-0140
type: story
title: "P4: compact meta-tool mode and pando mcp config --client"
status: done
priority: high
parent: PANDO-EP-0024
labels: [mcp]
created: 2026-12-30T19:34:03Z
updated: 2026-12-30T20:09:26Z
closed: 2026-12-30T20:09:26Z
---

## Description
Compact mode exposes search_tools, describe_tool, call_tool over the catalog (reuse internal/mcpgateway catalog and pagination) for small-context agents. pando mcp config --client <x> prints the client snippet.
## Acceptance Criteria
- Compact tools/list stays under a fixed token budget; call_tool honours permissions.
