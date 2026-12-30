---
created_at: 2026-12-30T15:08:57.000184903Z
updated_at: 2026-12-30T15:09:20.848766984Z
importance: 0.5
---
# docs: web_search max_results default is 5; go install limits

Date: 2026-12-30

- `docs/configuration.md`: web_search `max_results` said default 8; code uses `webSearchDefaultResults = 5` (`internal/llm/tools/web_search.go`, cap 20). Fixed to "default 5, max 20".
- `docs/installation.md` ("Using Go"): added that a `go install` binary includes the native MyGo desktop (purego, no cgo), whose terminal panel downloads libghostty-vt into the user cache on first use (`internal/nativeui/natives` only tracks `.keep`), and does NOT include the Web UI: `internal/api/ui_assets_app.go` embeds `webui/**`, but only the placeholder `internal/api/webui/index.html` ("Pando WebUI not built") is tracked, so `pando app`/`pando serve` show that page.
- Why: found by the pando-docs agent while updating the docs site for v1.2.7..v1.29.0 ([[pando/changes/llm-proxy-usage-responses-launch-codex-opencode.md]]).
- Verified: source reading (constant, go:embed, git ls-files). Not verified with a live `go install`.
