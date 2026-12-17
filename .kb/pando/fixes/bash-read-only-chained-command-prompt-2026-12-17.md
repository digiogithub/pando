---
created_at: 2026-12-17T09:48:28.263475598Z
updated_at: 2026-12-17T09:48:28.263475598Z
tags:
    - fix
    - permissions
    - bash
    - pando
---
# Chained commands no longer skip the bash permission prompt (2026-12-17)

Follow-up of [[session-explicit-approval-api-2026-12-17]]; approved by José on 2026-12-17.

## Problem
`safeReadOnlyCommands` in `internal/llm/tools/bash.go` matched by prefix only, so `echo x; <anything>` or `git status && git push` ran without a permission prompt in every session.

## Change
- `isReadOnlyCommand(command)`: a listed prefix AND `isSimpleCommand(command)`.
- `isSimpleCommand` is a conservative quote-aware scan. It rejects `;`, `&`, `&&`, `|`, `||`, newlines, parentheses, `$(...)`, backticks, `${ cmd; }`, unbalanced quotes and backslashes inside single quotes (`$'...'` gives them a meaning). Separators inside quotes and redirections (`2>&1`, `>file`) stay allowed; `&>file` prompts, because a POSIX sh reads it as a background job.
- It applies to all sessions and clients (TUI, WebUI, API). Session auto-approve, yolo and an enforced sandbox with auto-allow still answer as before, so only sessions that ask see more prompts.
- The explicit-approval rule stays: a simple listed command that matches a configured dangerous pattern still prompts there.

## Known gaps (not changed)
- Listed entries that run or change things still pass as simple commands: `env`, `nohup`, `time`, `timeout`, `nice`, `kill`, `killall`, `go run`, `go test`, `go install`, `git branch -D`, `git tag -d`.
- Redirections to files (`echo x > file`) still pass.
- The ACP client path (`runWithACP`) does not use this list and was not changed.

## Verification
`internal/llm/tools/bash_readonly_test.go` (table of simple and chained commands, plus a prompt test in an ordinary session), `go vet`, and `go test -race -count=1` on the touched package and the agent, api, agui, app and cmd packages.
