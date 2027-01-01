# Start-up gate covers every entry point (ALCH-T-0127, formerly ALCH-T-0101)

Date: 2027-01-01. Status: implemented on `alchemai-team/startup-gate-entries`, pending owner review.
Generic core change (label `enterprise-hook`): a build with no gate extension behaves as before.

## Problem

`extension.StartupGateProvider` closed the HTTP API, the agent loop and the provider layer only.
MCP tools, the LLM proxy, Mesnada engines, cron jobs and embedders kept working, and a run already
in flight survived the gate closing. `pando llm-proxy` and `pando launch` did not load extensions
at all, so they ignored the gate, the configuration overlay and the request decorator.

## What changed

- `internal/hostgate` (new leaf package): `Check`, `OnClose`, `WaitOpen`. `extensions.RegisterStartupGate`
  installs the check. `OnClose` asks the gate once per second, only while a gate exists and something
  is registered.
- MCP: `mesnada/server.handleToolsCall` refuses every tool before a session is bound; listing stays open.
- LLM proxy: `gateMiddleware` answers 403 on POST routes and cancels a request in flight.
  `extensions.LoadStandalone` loads the extensions in `llm-proxy` and `launch` (not with `--print-env`).
- Mesnada: `Orchestrator.Spawn` refuses (cron jobs go through it), `startTask` fails a task whose turn
  comes after the gate closed, and running tasks are cancelled when it closes.
- Embedders: `NewEmbedder` returns a gated embedder. The refusal also matches `ErrBackendUnavailable`,
  so indexers pause. The one-off start-up KB import waits for the gate to open.
- Agent: runs and summaries in flight are cancelled when the gate closes.

## Limits

- A closure is noticed within about a second.
- A warm ACP delegation is not cancelled by the orchestrator; the target instance has its own gate.
- `llm-proxy` and `launch` have no sign-in screen: the step that opens the gate runs elsewhere.
- Extensions now also start in the proxy processes, with their background work.

## Verification

- New tests per entry, run with `-race`; full `go test ./...` with a clean HOME passed.
- Alchemai Agent composed with this branch, `requireSignIn` on and no session: proxy `/v1/messages` and
  `/v1/embeddings` answer 403 and an MCP `tools/call` is refused. With v1.30.2 all three were served.
- Not run: a real Control, a gate closing mid-run in the composed binary, Windows and macOS.

Related: [[pando/analysis/extension_system_state_and_gaps]]
