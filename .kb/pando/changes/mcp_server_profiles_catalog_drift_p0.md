---
created_at: 2026-12-30T19:39:07.564766817Z
updated_at: 2026-12-30T19:39:07.564766817Z
---
# mcp-server: tool profiles, missing tools, catalog drift test (PANDO-EP-0024 P0, PANDO-US-0136)

Date: 2026-12-30. Plan: [[pando/plans/mcp_tool_host_lightweight_agents.md]].

## What changed
- `cmd/mcp_server.go` `buildMCPServerTools`: now also exposes `image_crop`, `kb_mark_outdated`, `code_find_references` and the Lua filter tools (`agent.LuaTools()`), then applies `filterMCPToolsByProfile`. New flag `--profile`; `validateMCPToolProfile` runs after the flag overrides and stops start-up on an unknown name.
- `cmd/mcp_server_profiles.go` (new): profiles `coder` (default, everything enabled), `readonly`, `research`. The restricted ones are allow-lists (`readOnlyMCPTools` = research + file reading, desktop/browser observation, mesnada task status, pando_stats; `researchMCPTools` = web, docs, KB, code search). Proxied MCP and Lua tools never enter them. Unknown profile in the filter fails closed (nil).
- `internal/config/config.go`: `MCPServerConfig.Profile` (`[MCPServer] Profile`).
- `internal/llm/agent/tools.go`: exported `LuaTools()`.
- `cmd/mcp_server_catalog_test.go` (new): `TestMCPServerToolCatalogDrift` scans tool constructors used in `internal/llm/agent/*.go` vs `cmd/mcp_server.go` (design tools via `agent.DesignTools(`, Lua via `agent.LuaTools()`) and requires every agent tool to be exposed or listed in `mcpServerExcludedTools` with a reason; stale exclusions fail too. Plus profile filter/validation tests and a check that every readonly name exists under internal/llm.
- Excluded with reasons: agentd tools, ask_user_question (US-0138), cron_*/schedule_wakeup, diagnostics (US-0139), mesnada_await/note/swarm, session_history, todo_write, skill, skill_propose (US-0137), pando_setup. tool_search is built by `NewToolSearchToolWithExecutor` in tool_discovery.go and is not matched by the scan (compact mode US-0140 replaces it).
- Docs: new `docs/mcp-server.md` (groups, flags, profiles, exclusions, permissions caveat); `docs/usage.md` example.

## Verification
- `go build ./...`, `go vet ./cmd/`; `go test ./cmd/ ./internal/config/` ok.
- `internal/llm/agent` `TestBackgroundCompactionOwnsRunSlot` failed once under parallel load; passes alone (count=3) in the repo and on a clean HEAD snapshot: pre-existing flake, unrelated.
- Live stdio `tools/list` with the built binary: research 29 tools, readonly 42, coder 130 (includes proxied MCP servers); `--profile bogus` exits with `unknown MCP tool profile "bogus" (want coder, readonly or research)`.
