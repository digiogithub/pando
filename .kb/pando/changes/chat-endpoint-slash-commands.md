# `POST /api/v1/chat` runs slash commands (ALCH-T-0132, formerly ALCH-T-0106)

Date: 2027-01-01. Status: implemented on `alchemai-team/chat-slash-commands`, pending owner review.

## Problem

`POST /api/v1/chat/stream` intercepted slash commands; `POST /api/v1/chat` sent them to the model as text.

## What changed

- `internal/api/handlers_chat.go` (`handleChat`): a prompt `commands.Parse` recognises goes to
  `handleSlashCommandSync`. `ChatResponse` gains an optional `goal`.
- `internal/api/slash_sync.go`: runs the stream handler against a collector and answers one JSON document,
  so both endpoints share one implementation (built-in, custom and extension commands).
- Errors: 422 when the command is refused before a run, 409 when the session is busy, 500 when its run fails.

## Behaviour to know

- A prompt that only starts with a slash (a path) still goes to the model.
- A run started by a command outlives a client that disconnects, as on the stream.
- `response` of such a run is all the streamed text, not only the last message.
- The `profile` field does not apply to runs started by a command, as on the stream.

## Verification

`internal/api/slash_sync_test.go` (with `-race`) and the full Go suite. Not tried over HTTP with a real model.
