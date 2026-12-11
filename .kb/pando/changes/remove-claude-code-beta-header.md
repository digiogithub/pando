---
created_at: 2026-12-11T20:12:47.798969068Z
updated_at: 2026-12-11T20:12:47.798969068Z
tags:
    - pando
    - change
    - anthropic
---
# Remove claude-code-20250219 beta header (2026-12-11)

Owner decision (2026-12-11): Pando no longer sends the `claude-code-20250219` anthropic-beta flag; it identified the client as Claude Code and adds nothing for Pando.

- `internal/llm/provider/anthropic.go` `anthropicBaseBetaHeader`: list starts empty; keeps interleaved-thinking only for manual-budget models, plus context-1m, prompt-caching-scope, redact-thinking. context-management only per request when enabled.
- `internal/llm/provider/anthropic_beta_header_test.go`: asserts the flag is absent.
- Verified: `go test ./internal/llm/provider` ok. Folded into the local harness commit (jj zprqzpuo). Related: [[pando/changes/harness-modernization-p0-p6.md]].
