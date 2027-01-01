# Extension policy reaches MCP tools and every provider request

Date: 2027-01-01. Branch `alchemai-team/extension-policy-coverage`, on top of `alchemai-team/startup-gate-entries`.
Local only: security fix for builds with policy extensions, not to be published before the release and advisory.

## MCP tools

`buildMCPTools` did not apply extension `ToolFilter`, `ToolInterceptor` and `ToolProvider`, so MCP clients reached
tools a policy removes from Pando's own agents. It now calls `agent.ApplyExtensionTools` before the profile filter.
If the policy removes every tool the server stays empty; it used to fall back to its built-in Mesnada tools.

## Pando's own agent

The app built the agent's tool set before it loaded the extensions, and nothing rebuilt it until the MCP
configuration changed: contributed tools were missing and filters and interceptors did nothing. Extensions now load
before the agent and the embedded MCP server exist (`internal/app/app.go`), and still start last; the tool set is
rebuilt once after that. The same policy now covers tools that joined later or ran elsewhere:

- a session's own MCP servers (`toolsForSession`) and the agent's skill tools (`withSkillTools`, which `SetTools`
  also restores: a refresh used to drop them);
- the MCP gateway (`mcp_call_tool`, and catalogue tools run by `tool_search`), through `mcpgateway.SetCallPolicy`;
- the shared discovery registry, which forgets a tool that policy removes;
- the embedded Mesnada HTTP server, through `Config.ToolPolicy`.

`extension.ToolSession(ctx)` names the session a tool call belongs to, for tools and interceptors.

An independent review then closed these:

- a live tool missing from the newest tool set leaves the discovery registry (a contributed tool removed later was
  still offered); built-in tools are intercepted once, not twice, without an MCP gateway;
- the context-enrichment agent, the AG-UI page tools and its question tool follow the policy;
- interceptors no longer hide a tool's type (`tools.ToolWrapper`): images stay images, AG-UI lists still narrow
  `memory_search`/`memory_write`, and `fetch`/`web_search` can run in parallel again;
- a filter that drops `web_search` or `fetch` also turns the provider's own off;
- the embedded MCP server answers in full again and no longer serves contributed tools, because it has no token;
- a code index cut short by a closed gate resumes at the next start.
- on shutdown, and when the agent cannot be built, the embedded server and the schedulers stop before the extensions.

## Provider requests

`ProviderRequestDecorator` headers were missing on Gemini, Vertex AI, Bedrock Converse, the LLM proxy's Anthropic and
Bedrock passthrough, and its embeddings route. All of them now apply it; protected headers still win, and on Bedrock
the added headers are part of the SigV4 signature.

## Not covered

- `tool_search` itself, what a third-party agent does with its own tools or asks of Pando over ACP (terminals,
  files), and the calls a provider's own search makes. Stated in `pkg/extension/tool.go`.
- `mcp_query_catalog` still lists a tool the policy removes; calling it is refused.
- Embedders in `internal/rag/embeddings` and Copilot auto-model calls are not decorated.

## Verification

`cmd/mcp_server_extensions_test.go`, `internal/llm/provider/decorator_coverage_test.go`,
`internal/llmproxy/decorator_test.go`, `internal/app/extension_policy_test.go` (a whole app from start-up) and
`internal/llm/agent/extension_policy_test.go`. No real provider was called.

Related: [[pando/changes/startup-gate-every-entry-point]]
