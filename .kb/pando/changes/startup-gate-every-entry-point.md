# Start-up gate covers every entry point (ALCH-T-0127, formerly ALCH-T-0101)

Date: 2027-01-01. Status: implemented on `alchemai-team/startup-gate-entries`, pending owner review.
Generic core change (label `enterprise-hook`): a build with no gate extension behaves as before.

## Problem

`extension.StartupGateProvider` closed the HTTP API, the agent loop and the provider layer only.
MCP tools, the LLM proxy, Mesnada engines, cron jobs and embedders kept working, and a run already
in flight survived the gate closing. `pando llm-proxy` and `pando launch` did not load extensions
at all, so they ignored the gate, the configuration overlay and the request decorator.

## What changed

- `internal/hostgate` (new leaf package): `Check`, `OnClose`, `WaitOpen`, `Context` (a context a closing gate
  ends, with `Refusal` to recognise it) and `Middleware` for HTTP listeners. `extensions.RegisterStartupGate`
  installs the check. The gate is asked once per second, only while one exists and something is registered.
- MCP: `mesnada/server.handleToolsCall` refuses every tool before a session is bound and ends a call in flight;
  listing stays open. The embedded Mesnada listener and the dedicated AG-UI listener refuse everything but
  health, the UI's own files and the MCP endpoint.
- HTTP API: requests, streams and terminals already open end too. A terminal's shell is kept.
- LLM proxy: `internal/llmproxy/gate.go` answers 403 on POST routes. A request it cuts gets the 403, an error
  event inside a stream, or a broken connection inside a plain body, never an empty 200.
- CLI: `extensions.LoadStandalone` loads the extensions in `llm-proxy`, `launch`, `cli-assist`, `doctor` and
  `evaluate --judge`. `launch` does not start the agent behind a closed gate. `cmd/gate_commands_test.go` makes
  a new command that loads the configuration decide about it. The decision-model client checks the gate.
- Mesnada: `Spawn`, `Relaunch` and `Retry` refuse. A task whose turn comes while the gate is closed stays
  pending and starts when it opens. Running tasks and warm delegations end when it closes.
- Embedders: `NewEmbedder` returns a gated embedder whose refusal matches `ErrBackendUnavailable`. The start-up
  KB import, the code index and the code watcher wait for the gate. A file stored without its vectors because
  the backend was unavailable loses its stored hash, so the next pass embeds it.
- Agent: the run or summary in flight is cancelled, and never a later run of the same session.
- A gate whose extension was unloaded (shutdown) stays closed.

## Limits

- A closure is noticed within about a second.
- Out of scope, because they only show what is already on the machine: loading an old session over ACP and the
  session and message lists of the inter-process socket. `session/new` over ACP still starts the client's MCP
  servers.
- `llm-proxy` and the other commands have no sign-in screen: the step that opens the gate runs elsewhere.
- Extensions now also start in those processes, with their background work.
- Declare the gate in `PhaseConfig`: one that loads later is not asked during the start-up before it.

## Verification

- New tests per entry, run with `-race`; full `go test ./...` with a clean HOME passed.
- Alchemai Agent composed with this branch, `requireSignIn` on and no session: proxy `/v1/messages` and
  `/v1/embeddings` answer 403 and an MCP `tools/call` is refused. With v1.30.2 all three were served.
- Not run: a real Control, a gate closing mid-run in the composed binary, Windows and macOS.

Related: [[pando/analysis/extension_system_state_and_gaps]]
