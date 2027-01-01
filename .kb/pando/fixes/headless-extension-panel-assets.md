# Headless server serves the extension panel assets it announces (ALCH-T-0133, formerly ALCH-T-0107)

Date: 2027-01-01. Branch `alchemai-team/serve-extension-assets`, pending owner review.

`pando serve` listed extension panels in `GET /api/v1/extensions/ui`, but their modules under `/ext/` answered
404: extension assets were only mounted over the embedded WebUI, which `serve` does not have.

- `internal/extensions/frontend.go`: new `Assets(mgr)`, the asset subtrees only.
- `internal/api/server.go`: without a WebUI, `NewServer` mounts them through `extensionAssetHandler` (GET and
  HEAD under `/ext/`). As with the WebUI, they need no token. Every other path keeps its behaviour, and a build
  without extension assets keeps the previous handler.

Tests: `internal/api/extension_assets_test.go`. See [[pando/fixes/extension-panels-load-retry]].
