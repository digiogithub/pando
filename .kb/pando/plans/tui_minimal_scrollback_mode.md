---
created_at: 2026-12-08T20:58:08.59466821Z
updated_at: 2026-12-08T20:58:08.59466821Z
tags:
    - plan
    - tui
---
# Plan: `pando --minimal` scrollback-native TUI mode (2026-12-08)

Status: in progress (implementation delegated to a Sonnet subagent, coordinated by the main Claude session).
Based on [[pando/research/grok-build-minimal-mode-scrollback-native.md]] (grok-build `--minimal`) and extends [[pando/changes/tui-plain-chat-clear-model-commands.md]] (plain chat mode).

## Goal
A TUI mode that is easy to read when the screen is scraped as text (agentd daemon) or scrolled by a human: finished chat messages are printed ONCE into the terminal's native scrollback; only a small live region (streaming tail + working line + editor + status bar) is redrawn by bubbletea. Native mouse selection and scroll.

## Decisions
- D1 Activation: `--minimal` flag on root command, env `PANDO_TUI_MINIMAL=1`. Conflicts with nothing; combinable with `--plain` (minimal + plain = colorless markers, best for agentd).
- D2 Terminal: no `tea.WithAltScreen()`, no mouse capture, bubbletea inline renderer. Finished messages emitted with `tea.Println` (ordered; one Println per update with all newly committed blocks joined).
- D3 Commit frontier (from grok): walk `messages` from a scan cursor; a message is committable when: user message -> always; tool-result message -> always (renders nothing on its own); assistant message -> `IsFinished()` and every tool call has its result (no pending permission); when the session agent is idle everything commits. Stop at first non-committable. Print-once: never re-emit a committed message id.
- D4 Live region: only uncommitted messages + working/spinner line + editor + status bar, tail capped to a max row count (show last N lines with a "… N lines above" hint).
- D5 Session load/switch prints the loaded history once (header line with session title); `/clear`/new session resets the committed set and prints a separator.
- D6 Layout in minimal: no sidebar, no main tab header; compact height. When an overlay/dialog (permissions, ask question, help, quit, session dialog, file picker, model dialog, etc.) or a non-chat page is active, render the normal full-height view (inline region grows), then shrink back.
- D7 No width-change reprint in v1 (grok clears screen+scrollback and reprints; deferred).
- D8 Normal (non-minimal) TUI behaviour must stay byte-identical.

## Phases
- P1 flag/env + program options + global `chat.SetMinimalMode/IsMinimalMode`.
- P2 messages list minimal path (frontier, Println commit, live tail, notices, session switch/clear).
- P3 layout: chat page + app View compact/full switching, hide sidebar/tab header.
- P4 tests (unit tests for frontier + live tail), docs (README/docs flag), KB change doc.
