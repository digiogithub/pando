---
created_at: 2026-12-30T19:58:57.104756479Z
updated_at: 2026-12-30T19:58:57.104756479Z
---
# mcp-server: permission prompts and ask_user_question over MCP elicitation (PANDO-EP-0024 P2, PANDO-US-0138)

Date: 2026-12-30. Plan: [[pando/plans/mcp_tool_host_lightweight_agents.md]]. Previous: [[pando/changes/mcp_server_session_binding_p1.md]].

## Behaviour change
`pando mcp-server` no longer calls `SetGlobalAutoApprove(true)` unconditionally. New `--permissions` / `[MCPServer] Permissions`:
- `ask` (default): prompts go to the client's user via MCP `elicitation/create` (Allow once / Allow for this session / Deny); denied when the client did not declare `capabilities.elicitation`, when no channel is open, or after 5 min (`mcpElicitTimeout`). ForcePrompt/NeverAutoApprove requests never offer or reuse a session grant unless they carry a GrantKey (mirrors the permission service).
- `auto`: old behaviour (global auto-approve); refused when HTTP is enabled on a non-loopback host (`validateMCPPermissionMode`).
- `deny`: refuse all.
Existing MCP clients relying on silent approval (e.g. Claude Code using mcp__pando__fetch/write/bash) now get elicitation prompts, or denials if they do not support elicitation: release-note item.

## Implementation
- `internal/mesnada/server/elicitation.go` (new): `Peer` (CanElicit, Elicit), `ElicitResult`, `ErrCannotElicit`; per-session `elicitState` (capability, stack of outbound channels, pending map); `stdioOut`, `sseOut`; `deliver`, `clientCanElicit`, `isClientResponse`, `acceptsSSE`, `serveToolsCallSSE`.
- `server.go`: stdio loop routes client responses to waiters and runs `tools/call` on goroutines (other methods stay ordered; scanner buffer 16 MiB); HTTP `handleMCP` reads the body, routes client responses (202), and answers `tools/call` as SSE when the client declared elicitation and accepts `text/event-stream` (otherwise plain JSON as before); initialize records the capability; `cleanupSession` calls `binder.Release`.
- `SessionBinder.Bind` now receives the `Peer`; new `Release`.
- `cmd/mcp_server_permissions.go` (new): `mcpPermissionPolicy` registers a permission-service session handler per bound Pando session (`RegisterSessionHandler`), keeps session grants, builds the prompt text; `serveUserInput` subscribes to `userinput` and answers `ask_user_question` via elicitation (enum per question, `<id>_other` free text) or cancels it when the client cannot be asked.
- `cmd/mcp_server.go`: `--permissions` flag, mode normalisation/validation after the transport/host settings are final, policy wired into the binder; `ask_user_question` exposed via `agent.AskUserQuestionTools` (new export in `internal/llm/agent/tools.go`). Drift test updated.
- `internal/config/config.go`: `MCPServerConfig.Permissions`.
- Docs: `docs/mcp-server.md` Permissions section.

## Verification
- `internal/mesnada/server/elicitation_test.go`: round trip, no capability/channel, ctx end cleans pending, end-to-end HTTP SSE (elicitation on the stream, client POSTs answer, final result on the stream), no capability stays JSON.
- `cmd/mcp_server_permissions_test.go`: allow once, session grant reuse, ForcePrompt never offers/reuses allow_session, deny/decline/error/no-capability deny, deny mode never asks, mode validation, real permission service routes to the peer, ask_user_question answered and cancelled.
- `go test -race` on both packages; `go test ./cmd/ ./internal/mesnada/... ./internal/permission/ ./internal/config/` ok; vet ok.
- Live stdio (`/tmp/p2scripts/client.py`, `--file-tools-write`): with elicitation + allow_once the write happened; + deny gave `Error: permission denied`; without the capability: denied.
