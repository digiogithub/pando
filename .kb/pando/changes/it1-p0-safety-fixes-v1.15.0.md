---
created_at: 2026-12-23T19:52:42.848233749Z
updated_at: 2026-12-23T19:52:42.848233749Z
tags:
    - pando
    - fix
    - tools
    - release
---
# It1: P0 safety / corruption fixes (v1.15.0, 2026-12-23)

Plan: [[pando/plans/tools-harness-review-iterations-2026-12.md]]. Review: [[pando/analysis/tools-harness-learning-review-2026-12-23.md]]. Minor bump (not patch) because google_search was removed.

## Changes (one jj commit each)
- Browser: [[pando/fixes/browser-session-real-profile-deletion.md]]. startBrowserProcess no longer returns a path; only MkdirTemp fallback is deletable. Test browser_session_tempdir_test.go.
- edit (edit.go, edit_strategies.go, edit_strategies_test.go): strategies return `[]editSpan` over ORIGINAL bytes (`Find`), line-wise for line-trimmed/indent-flex/whitespace-normalized, quote-normalized keeps byte map; fail closed. Side effect: fuzzy old_string covering half a line no longer matches (exact/quote still do). Run uses exclusive switch create/delete/replace; delete stores newContent in history; ambiguity error "matches N locations (lines …)". No replace_all yet (It3).
- Tool result caps (cache_interceptor.go, cache.go, view.go, view_modes.go, fetch.go, intercept_budget_test.go): CachePreviewMaxBytes=16KB, CachePreviewMaxLineChars=2000 ("…[line truncated]"), no double numbering, notes show cache_read(cache_id, offset, limit). view exempt from 200-line cut, cached only >ViewCacheThresholdBytes=256KB. mode=full explicit always returns content (dedupViewRead force). tools.ResetReadWindows(sessionID) called in agent.compactContext after success. fetch text keeps newlines; DefaultFetchMaxLength=50000, max_length=-1 disables.
- google_search removed: tool, config fields (GoogleSearchEnabled, GoogleAPIKey, GoogleSearchEngineID), env bindings, agecrypto, init templates, llmproxy searcher, TUI/native/web-ui settings, toolmeta, acp render, prompt capability (HasGoogleSearch -> HasExaSearch; DetectWebSearchDetails returns brave, perplexity, exa). Old configs load, keys ignored. Left: tests/test_internal_tools_config.py (standalone python sim), old .kb docs.
- bash (bash.go, bash_readonly_test.go): wrappers env/nice/nohup/time/timeout out of safe list; timeout/time/nice unwrapped and inner evaluated; file redirections prompt (/dev/null and fd dups ok); kill/killall/unset/set, go run/install/clean/fmt, go mod tidy/edit, mutating git args (branch -d/-D/-m/-f, tag, remote, --output, config --add) and go -o/-exec/-toolexec/env -w prompt; dangerous never auto-approved via read-only list; prefix boundary no longer accepts '-'; whitespace command -> "missing command". bannedCommandIn checks every segment (; & | newline ( $( backticks) after assignments and wrappers, base name.
- Agent: tool_panic.go runToolRecovered wraps tools.RunWithRepair; panic -> logged + error tool result.

## Verified
go build ./... ; go vet llm/config/cmd ; go test ./internal/llm/... ./internal/config/... ./internal/api/... ./internal/llmproxy/... ./cmd/... all ok; web-ui `bun run typecheck` ok.

## Known leftovers
go test/go build still auto-approved (run repo code). Session auto-approve (non explicit-approval) can still grant dangerous commands via permission service.
