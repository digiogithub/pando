# Slash command streams end with "done"

Date: 2027-01-01. Branch `alchemai-team/slash-command-done`, pending owner review.

`POST /api/v1/chat/stream` ended a slash command without the `done` event. The WebUI takes that for a dropped
connection: it attached again, which cleared the command's error and replayed the previous answer under it. Seen with
`/compact` when the summary model refuses; every command that starts no run was affected.

- `internal/api/handlers_chat.go`: `handleSlashCommandStream` sends `done` at the end, also after an early error. A
  run started by a command already sends its own.

Test: `internal/api/slash_stream_done_test.go`.
