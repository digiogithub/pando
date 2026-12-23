---
created_at: 2026-12-23T23:00:08.774727314Z
updated_at: 2026-12-23T23:00:08.774727314Z
tags:
    - pando
    - change
    - release
---
# It9: closing pending items (v1.23.0, 2026-12-24)

Plan: [[pando/plans/tools-harness-review-iterations-2026-12.md]]. Previous: [[pando/changes/it7-it8-web-search-semantic-session.md]]. Details: [[pando/features/native-server-tools-persist-settings.md]], [[pando/features/session-search-multilingual-embedder.md]].

Commits:
- chore(deps): vite 6.4.6 web-ui, vite 8.4.5 vite-react example, es-toolkit 1.54.0, zod 4.6.7, semver 7.8.6, parse5 override 8.1.1 (copilotkit example, transitive, major). docker/docker alerts: no patched release; needs migration of internal/runtime/docker.go to moby/moby client modules (separate change).
- feat(browser): browser_get_content mode=snapshot (AX tree, [ref=eN] lines, 12k cap + offset); click/fill/scroll accept ref; refs stale on new snapshot/navigation.
- fix(desktop): DisplayInfo.Scale / ScreenshotInfo.BackingScale (darwin pixels->points), darwin capture crop fix, Windows PER_MONITOR_AWARE_V2, per-session last screenshot (uiauto.WithSession), desktop_click button/clicks via Manager.ClickWith. Mac mini: uiauto tests pass (non-Retina display, TCC blocks live capture); Windows untested.
- feat: server tool results persisted (server_tool:true) + nativeServerTools API (/api/v1/config/native-server-tools), TUI, WebUI section; OpenAI Responses native search hides web_search; contextBudgetTokens/toolResultClearing in WebUI + native; recovery footer mentions outline/offset.
- feat(session_history): sessionSearch config block; bge-m3 es->en R@1/MRR 0/.03 -> .20/.33, paraphrase .67 -> .50, overall MRR .77 -> .80; nomic stays default; vectorWeight 0.7 kept.

Verified: go build ./..., vet, go test ./... ok, web-ui typecheck ok.
Release CI: macos-latest (arm64) hosted runner not acquired for v1.20.0/v1.21.0/v1.22.0 (capacity) — no GitHub releases published for them yet.
