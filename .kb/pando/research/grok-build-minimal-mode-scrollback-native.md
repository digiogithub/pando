---
created_at: 2026-12-08T20:54:33.916423228Z
updated_at: 2026-12-08T20:54:33.916423228Z
tags:
    - research
    - tui
    - grok-build
---
# grok-build `--minimal` mode: how scrollback-native rendering works (2026-12-08)

Source: /www/MCP/Pando/grok-build (xai-org/grok-build, pulled to 2bdd1d6a, 2026-09-29; installed binary grok 1.0.106). Indexed in code tools as project_id `grok-build` (rust only).
Motivation: agentd reads agent screens as text; boxed fullscreen TUIs (grok default, Pando TUI) are hard to read. Builds on [[pando/changes/tui-plain-chat-clear-model-commands.md]] (Pando plain chat mode, 2026-11-17).

## Where
- Flag: `crates/codegen/xai-grok-pager/src/app/cli.rs:738` `--minimal` (conflicts with `--fullscreen`); config `[ui] screen_mode = "minimal"`.
- `ScreenMode::{Fullscreen, Inline, Minimal}` in `xai-grok-pager/src/app/mod.rs:~385`; `apply_screen_mode_globals` turns off mouse capture, scrollbars, inline image overlays, embeds modals.
- `init_terminal` (`app/mod.rs:~1505`): NO alternate screen, NO mouse capture (native selection/scroll works), `ratatui::Viewport::Inline(minimal_live_rows)` (small pinned region, clamp 3..rows-1). Falls back to full-height inline if probe fails.
- Implementation lives in separate crate `crates/codegen/xai-grok-pager-minimal` (~5.8k lines), wired via function-pointer hook `xai-grok-pager/src/minimal/hook.rs` to avoid cargo cycle.

## Per-frame pipeline (`xai-grok-pager-minimal/src/lib.rs::draw`)
1. autoresize, BeginSynchronizedUpdate.
2. `commit::sync_pending_marks` (permission/question pending flags).
3. `reprint::maybe_reprint` — on width change (debounced) clear screen+scrollback (`Clear(All)+Clear(Purge)`) and reprint newest 4000 rows of committed blocks; older -> "… N earlier blocks · /transcript".
4. welcome card, plan commit, `overlay::sync_viewport` (resize inline viewport height BEFORE insert).
5. `commit::commit_active` — print-once: walk the "committed frontier" (leading contiguous run of finalized entries) and emit each via `terminal.insert_before_rows` into native scrollback.
6. `live::draw_live` — pinned live region: running tail, todos, status, prompt.

## Key rules (commit.rs)
- `is_committable`: pending user input never commits; idle -> everything commits; mid-turn only non-running entries, BgTask, or agent messages whose stream is closed by a later non-thinking entry.
- Print-once contract: once inserted, text is frozen; mark committed only after a successful write (retry next frame).
- Display mode stamped at commit and also on live-tail entries so height is identical on both sides of frontier (no prompt jump): Edit=Expanded, successful Read/Search/ListDir=Collapsed, other tools=Truncated, thinking collapsed optional.
- `minimal_max_commit_rows` caps tall blocks, last row "… N more lines · /transcript to view"; Ctrl+E / `/expand` re-prints a folded block in full.
- Committed appearance: no timestamps, no padding, no block backgrounds, no accent column (flush-left plain text).
- Soft wraps preserved (`buffer_to_semantic_rows` + `row_soft_wraps`) so terminal reflow works.
- `/transcript` (Ctrl+O) builds full history in an external pager, time-budgeted per frame.

## Mapping to Pando (bubbletea v1.3.5)
Pando starts with `tea.WithAltScreen()` (cmd/root.go:295). Bubbletea equivalent: run without alt screen and without mouse capture, keep `View()` to the live region (status + streaming tail + editor), and emit finalized messages with `tea.Println` (prints above the inline program, into native scrollback). Same frontier/print-once logic needed; width-change reprint = clear + reprint committed messages.
