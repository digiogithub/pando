---
created_at: 2026-12-08T21:10:38.276987773Z
updated_at: 2026-12-08T21:10:38.276987773Z
tags:
    - feature
    - tui
---
# TUI `--minimal` scrollback-native mode (2026-12-08)

Implements [[pando/plans/tui_minimal_scrollback_mode.md]], modelled on [[pando/research/grok-build-minimal-mode-scrollback-native.md]]. Extends [[pando/changes/tui-plain-chat-clear-model-commands.md]].

## What
`pando --minimal` (or `PANDO_TUI_MINIMAL=1`): bubbletea runs inline (no alt screen, no mouse capture). Finished chat messages are printed once into the terminal's native scrollback with `tea.Println`; only a small live region is redrawn (streaming tail capped at max(3, height/2) rows with "… N lines above", working line, editor, status bar). Combine with `--plain` for agentd screen scraping.

## Files
- `cmd/root.go`: `--minimal` flag, `minimalFromEnv()`, program without `tea.WithAltScreen()`, `chatcmp.SetMinimalMode`.
- `internal/tui/components/chat/minimal.go` (new): mode global, commit frontier (`flushCmd`), `printScrollback`, `minimalSeparator`, `cleanBlock`, `capTail`, `LiveView`, `resetCommitted`.
- `internal/tui/components/chat/list.go`: committed set + scan cursor, minimal branches in Update/renderView/View/SetSession; nil-safe helpers for tests.
- `internal/tui/components/chat/message.go`: no zone-marked copy button row in minimal.
- `internal/tui/page/chat.go`: `View()` compact vs `FullView()`, no tab header / sidebar in minimal.
- `internal/tui/tui.go`: no `EnableMouseCellMotion` in minimal; full-height view while any overlay/dialog/terminal panel is open.
- `README.md`, `docs/usage.md`: flag docs.

## Frontier rules
User and tool messages always commit; an assistant message commits when finished and all tool calls have results; idle session commits everything; stop at first blocked message; never re-emit an ID. Notices print immediately. Session load prints history under `-- session: <title> --` (only when it has messages); `/clear` prints `-- new session --`.

## Verification
- `go test ./internal/tui/... ./cmd/...` green; unit tests in `minimal_test.go`.
- PTY smoke test with pyte emulator (110x30, `--minimal --plain`): chat turns commit to scrollback; `/` popup compact; Ctrl+H help and Ctrl+S sessions render full-height then shrink back; `/clear` works (first Enter completes, second runs, same as normal mode).

## Known limitations
No reprint on width change; committed blocks rendered at width-2; first run in a fresh dir opens Settings (generic behaviour). Pre-existing: an empty completion popup swallows Enter (e.g. `/help`, not a command) in both modes.
