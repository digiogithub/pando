---
created_at: 2026-12-25T08:18:32.382168795Z
updated_at: 2026-12-25T08:20:03.442985065Z
tags:
    - fix
    - acp
importance: 0.5
---
# Fix: ACP system notices glued to surrounding agent text (+ notices hiding non-streaming answers)

Date: 2026-12-25. Status: implemented in a worktree on top of b4fe081b, not committed.

## Problem 1: notices glued to text
In ACP mode, system notices (AgentEventTypeSystemMessage) were TrimSpace'd and streamed as agent_message_chunk under the current assistant messageId with no separator. Clients concatenating chunks (agentd chat, Zed, Xcode) showed e.g. "✉ agentd message #3 from human:sevir🧠 Context enrichment agent gathering project context...✓ Context enrichment done — no additional context found." Session/load replay of several routing notices under the shared `<session>-routing` id glued the same way.

## Problem 2 (pre-existing, reproduced): notices hid whole non-streaming answers
A shared-id notice set `sentContentDeltas = true`. With a non-streaming provider (no content deltas, only the final AgentEventTypeResponse), `processAgentResponse` then skipped sending the full response content, so the answer never reached the ACP client. The context enricher emits notices on every turn, so this could drop every answer for non-streaming providers. Reproduced by `TestNoticeDoesNotSuppressNonStreamingResponse` (failed before the fix: only the two notices arrived).

## Change
- New `internal/mesnada/acp/notice_separation.go`: `agentTextTracker` remembers, per messageId, whether text was already sent, how many trailing newlines it ended with, and whether the last chunk was a notice. `notice()` pads a notice to a paragraph break ("\n\n", counting newlines already present) when text was already sent for that messageId; `text()` pads the first text chunk after a notice the same way; `record()` updates state after a successful send. A messageId change resets the state, so a message never starts with blank lines.
- `prompt_handler.go` `processAgentEventStream`: content deltas, summarize progress and shared-id notices go through the tracker. Shared-id notices no longer set `sentContentDeltas` (fix for problem 2). The Response case calls new `processAgentResponseTracked(..., &agentText)`, which pads/records the full non-streamed content; `processAgentResponse` keeps its signature and delegates with a nil tracker. Notices carrying their own MessageID (session resumed marker) are untouched. messageIds are never changed (Xcode/Zed grouping preserved, see [[pando/fixes/acp_xcode_message_ids.md]]).
- `session_state.go` `streamSessionHistory`: replayed routing notices are separated with the same tracker.
- "Compacting..." / "\n\nCompacting completed." output is byte-identical.

## Tests
`internal/mesnada/acp/notice_separation_test.go`: notice then notice, text-notice-text (ids unchanged), existing newlines respected, notice at message start (no leading newlines, new id resets), compaction unchanged, standalone notice unchanged, routing notice replay separated, notice does not suppress non-streaming response, notice then non-streaming response under the same id separated.
Verified: go build ./..., go vet ./internal/mesnada/acp, go test ./internal/mesnada/... ./cmd/... all pass.

## Residual
- A notice sent before the first assistant delta (currentMessageID "" or previous id) is followed by the answer under a new id without padding; clients that ignore messageId still see notice+answer glued.
- The out-of-band notification broadcast in agent.go (UpdateAgentMessageText without id) is unchanged.
- `sentContentDeltas` is still per turn: once any delta streamed, later full responses in the same turn are skipped (unchanged behaviour).
