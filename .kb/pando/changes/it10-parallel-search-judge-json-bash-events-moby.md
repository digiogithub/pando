---
created_at: 2026-12-24T09:29:14.679273912Z
updated_at: 2026-12-24T09:29:14.679273912Z
tags:
    - pando
    - change
    - permission
    - evaluator
    - rag
    - deps
---
# It10: parallel searches, judge JSON, bash hardening, events index, moby (2026-12-24)

Plan: [[pando/plans/tools-harness-review-iterations-2026-12.md]]. Previous: [[pando/changes/it9-pending-closure-v1.23.0.md]]. Target tag v1.24.0 (local, not pushed yet).

Commits (on top of main 5dbb4f78 "ci(release): run macOS job on macos-15"):
- fix(bash) 3927ca9f: `go test` / `go build` no longer auto-approved (removed from isReadOnlyCommand + safeReadOnlyArgs). Read-only kept: go version/help/list/env (no -w/-u)/doc/vet/mod graph|why|verify; `gofmt -l|-d` only (letters l,d,e,s,x). go vet kept read-only: analyzers only, never runs package code; -vettool/-toolexec/-exec refused. New `CreatePermissionRequest.ForcePrompt` (bash sets it = isDangerous): bypasses per-session auto-approve and unscoped "allow for session" grants; global auto-approve (--yolo, ACP stdio, MCP server, autoApproveTools) still approves; headless (no subscribers) still auto-approves. Files: internal/llm/tools/bash.go, bash_readonly_test.go, internal/permission/permission.go, never_auto_approve_test.go.
- perf(agent) 421f1324: optional `permission.Prechecker` (Check(req) never prompts/publishes/records). tools.PermissionPrechecker + fetch/web_search `PermissionPreGranted` built from the same request builder as Run. tool_parallel.go `isParallelSafeCall`: allowlist OR pre-granted now; MCP always serial; prompts serial, denial cancels rest, order kept, PANDO_PARALLEL_TOOL_CALLS=0 still disables. Sessions with handlers (ACP, AG-UI) answer false -> serial. Owner web_search rule (never contact unconfigured/disabled engines) unchanged.
- chore(deps) 62c99919: github.com/docker/docker removed from root module; moby/moby/client v0.6.4 + moby/moby/api v1.57.1 direct; docker/go-connections v0.7.0 -> v0.8.2 (forced). internal/runtime/docker.go ported (client.New, option structs, cerrdefs.IsNotFound); new docker_test.go with fake API. Closes Dependabot #247, #231. Smoke test vs Docker 27.5.1 ok.
- perf(rag/events) 5298e583: migration 20261224000002_add_events_session_index.sql (expression index on subject + json_extract(metadata,'$.session_id')); SyncSessionEvents diff writes (100-chunk session +1 msg: 4 writes instead of 202); searchVector streams id+embedding, cosine on raw bytes, top-k heap, SearchOptions.SessionID. Indexer is internal/app/remembrances_indexer.go. Behaviour change: event_at of kept chunks = first indexed time.
- feat(evaluator) 932e0b48: per-call structured output via context (provider.WithStructuredOutput): OpenAI chat response_format json_schema strict, Responses text.format (merged with verbosity), Copilot non-Claude, Anthropic output_config.format json_schema (raw override, SDK v1.4.0), Gemini ResponseJsonSchema. Judge strict schema; 400 -> retry once without schema, remembered per provider+model; lenient parser kept.
- fix(permission) a69aa80b: Check treats ForcePrompt as bypass (session auto-approve + unscoped grants) so dangerous commands never go parallel.

Verified: go build ./..., go vet on touched packages, go test ./... -count=1 all ok, -race agent+permission ok.
Open: ACP/AG-UI handlers don't pre-check; AG-UI AutoApprove ignores ForcePrompt (internal/agui/hitl.go one-liner); judge schema not tested on live APIs; global events vector search still linear (no ANN).
Release CI: v1.23.0 Linux+Windows ok; macOS job (macos-15) still not acquired by hosted runner.
