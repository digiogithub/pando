# Extension policy reaches MCP tools and every provider request

Date: 2027-01-01. Branch `alchemai-team/extension-policy-coverage`, on top of `alchemai-team/startup-gate-entries`.
Local only: security fix for builds with policy extensions, not to be published before the release and advisory.

## MCP tools

`buildMCPTools` did not apply extension `ToolFilter`, `ToolInterceptor` and `ToolProvider`, so MCP clients reached
tools a policy removes from Pando's own agents. It now calls `agent.ApplyExtensionTools` before the profile filter.
If the policy removes every tool the server stays empty; it used to fall back to its built-in Mesnada tools.

## Provider requests

`ProviderRequestDecorator` headers were missing on Gemini, Vertex AI, Bedrock Converse, the LLM proxy's Anthropic and
Bedrock passthrough, and its embeddings route. All of them now apply it; protected headers still win, and on Bedrock
the added headers are part of the SigV4 signature.

## Not covered

- The embedded Mesnada HTTP server (`internal/app/app.go`) builds its own tools before extensions load: filters and
  interceptors do not apply there. The start-up gate does.
- Embedders in `internal/rag/embeddings` and Copilot auto-model calls are not decorated.

## Verification

`cmd/mcp_server_extensions_test.go`, `internal/llm/provider/decorator_coverage_test.go`,
`internal/llmproxy/decorator_test.go`. No real provider was called.

Related: [[pando/changes/startup-gate-every-entry-point]]
