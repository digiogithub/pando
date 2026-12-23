---
created_at: 2026-12-23T20:49:00.334894546Z
updated_at: 2026-12-23T20:49:00.334894546Z
tags:
    - pando
    - change
    - browser
    - desktop
    - provider
---
# It6: browser, desktop, native server tools (2026-12-23)

Plan: [[pando/plans/tools-harness-review-iterations-2026-12.md]]. Previous: [[pando/changes/it5-learning-skills.md]]. Details: [[pando/fixes/browser_tools_hardening_isolated_profile_permissions.md]], [[pando/features/native-server-tools-web-search-fetch.md]].

- fix(desktop): uiauto CaptureScreenshot/ScreenshotInfo/ImageToScreen/ClickAtWith; single downscale 1568 px; caption (ToolResponse.Caption appended to image placeholder in agent.buildImageToolResult) with image/screen size, origin, scale; desktop_click_at image-space default, coordinate_space=screen, button, clicks, drag_to_x/y; PhysicalMouse on linux X11/Wayland portal, darwin, windows. Gaps: desktop_click no button/clicks; no point scroll; last screenshot process-wide; macOS Retina points vs pixels; darwin/windows not run.
- feat (combined commit): browser isolated profile <config>/browser-profile/<type>, browserUseSystemProfile, IsSystemProfileDir guard, per-origin navigate permission + evaluate permission (browser_permissions.go), call ctx, viewport screenshots, 500-entry ring buffers, per-session start (no global lock). Accessibility refs NOT done. nativeServerTools config (off): Anthropic web_search_20260318/web_fetch_20260318 (allowed_callers direct, no dynamic filtering), older 20250305/20250910; OpenAI Responses web_search; raw turn replay incl encrypted content; usage server_tool_use counted in cost; hides brave/exa/perplexity when native search on. Gaps: no TUI/WebUI setting; server results not stored as tool results (reload shows call without result); no user_location.

Verified: go build ./..., go vet, go test ./... ok (ipc/kb/live chrome flakes under load pass on rerun), web-ui typecheck ok.
Not done from plan: consolidate search tools into one router (needs owner decision).
