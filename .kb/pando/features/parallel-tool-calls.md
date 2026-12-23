---
created_at: 2026-12-23T20:12:18.530747035Z
updated_at: 2026-12-23T20:12:18.530747035Z
tags:
    - feature
    - agent
---
# Parallel tool-call execution (2026-12-23)

## What changed
The agent used to run the tool calls of one assistant turn strictly one at a time (serial loop in `streamAndHandleEvents`, internal/llm/agent/agent.go). The loop is now `agent.executeToolCalls` in the new file internal/llm/agent/tool_parallel.go. It finds runs of consecutive parallel-safe calls and runs them concurrently on a pool of up to 8 workers (`maxParallelToolCalls`). Every other call runs alone and acts as a barrier.

## Classification (`isParallelSafeTool`, allowlist `parallelSafeToolNames`)
The check uses the name of the resolved tool, so an alias such as read -> view is classified like its target. Parallel-safe tools:
- view, ls, glob, grep
- cache_read, cache_stats, session_history, diagnostics, skill, tool_search
- recall, kb_search_documents, kb_get_document, kb_related_documents
- search_events, hybrid_search_remembrances
- the read-only code_* tools

These always run sequentially:
- fetch, brave/exa/perplexity, Context7 and Sourcegraph: each raises a permission request on every call, and permission prompts must never run concurrently.
- All MCP tools (`*mcpTool`): mcpTool.Run always requests permission, whatever readOnlyHint says.
- Writes, bash, mesnada and anything else not on the allowlist.

## Semantics
- Results and ToolResult events keep the original call order. Each event is published as soon as its call and every earlier call have finished (`toolBatch.wait(k)`).
- Token estimates, todos events and image/cache post-processing all run on the main goroutine.
- Cancellation:
  - every call in a batch shares a child ctx;
  - a call that has not started yet comes back as `canceled`;
  - when the turn is cancelled, the remaining calls get "Tool execution canceled by user" and the finish reason is set to Canceled.
- Panics: runToolRecovered handles panics inside a tool, and a second recover in `invokeToolCall` covers the dispatch code around it.
- Behaviour fix: on permission denied, later calls no longer run. Before, a `break` inside `select` only left the select, so the following tools still ran and overwrote the "canceled" results.
- Kill switch: env `PANDO_PARALLEL_TOOL_CALLS=0|false|off|no`, documented in docs/configuration.md.

## Files
- internal/llm/agent/tool_parallel.go (new)
- internal/llm/agent/tool_parallel_test.go (new)
- internal/llm/agent/agent.go: loop replaced by the call, unused permission import removed
- docs/configuration.md

## Verification
- `go test ./internal/llm/agent/ -count=1 -race`: ok
- `go vet`: ok

The tests cover: overlap (barrier of 4 calls), order, write barrier, cancellation, panic isolation, kill switch, permission denied, unknown tool, and classification.

## Follow-up
To let fetch and the web searches run in parallel, add a permission API that says whether a request would prompt (auto-approve or an existing session grant, and no session handler).
