---
created_at: 2026-12-25T07:13:44.900593082Z
updated_at: 2026-12-25T07:13:44.900593082Z
---
# Fetch prompt: dedicated `fetch` agent model (2026-12-25)

Closes the It11 open item "fetch prompt uses summarizer model (no dedicated small-model setting)" ([[pando/changes/it11-analysed-improvements-v1.25.0.md]]).

## Design
- New built-in agent `config.AgentFetch = "fetch"`, appended to `KnownAgentNames` (so TUI settings, `/api/v1/config/agents` and validation pick it up automatically).
- `config.FetchPromptAgent(cfg)` resolves the agent answering the fetch tool `prompt`: `fetch` when it has a model, else `summarizer`, else none (fetch returns the content with a note).
- Defaults: `setDefaultModelForAgent(AgentFetch)` seeds (in memory, load path) the summarizer model, else the coder model. `propagateCoderModel` skips `fetch`, so selecting a coder model never pins it; it keeps following the summarizer until set explicitly.
- Utility role: `IsUtilityRole`, builder `isUtilityAgent` (minimal prompt), AutoBudget 4096, ceiling 8192, always-thinking floor 16k, Copilot interaction type background. The fetch system prompt still comes from the `withSystemPromptOverride` context.
- `runFetchPrompt` uses `newFetchPromptProvider` (test seam) with the resolved agent.

## Files
- internal/config/config.go: AgentFetch const, KnownAgentNames, FetchPromptAgent, role budgets, setDefaultModelForAgent, propagateCoderModel skip.
- internal/llm/agent/fetch_prompt.go: resolve agent via FetchPromptAgent; newFetchPromptProvider seam.
- internal/llm/agent/agent.go: copilotAgentOptions background for fetch.
- internal/llm/prompt/builder.go: isUtilityAgent includes fetch.
- internal/llm/tools/fetch.go, fetch_extract.go: descriptions and ErrFetchPromptUnavailable text ("no fetch or summarizer model configured").
- cmd/schema/main.go + pando-schema.json (regenerated with `go run cmd/schema/main.go`): `agents.fetch` property.
- docs/configuration.md: "Built-in agents" section.
- web-ui/src/components/settings/AgentsSettings.tsx: fetch in AGENT_NAMES/labels/budget/description (sources only, bun build not run).
- Tests: internal/config/fetch_agent_test.go (new), internal/llm/agent/fetch_prompt_test.go (dedicated agent used), agui_profiles_test.go pinned list updated, fetch_extract_test.go message.

## Verification
go build ./...; go vet on touched packages; go test ./internal/config/... ./internal/llm/... ./cmd/... ./internal/api/... ./internal/tui/... ./internal/agui/... all pass.

## Notes
- WebUI saving the agents list persists every agent, so a save from the Web UI pins fetch to its current (summarizer-derived) model.
