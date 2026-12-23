---
created_at: 2026-12-23T20:43:29.384521107Z
updated_at: 2026-12-23T20:43:29.384521107Z
---
# Browser tools hardening (2026-12-23)

Source: review /tmp/pando-review/02-advanced-tools.md (B1 follow-up, B6, B7, B8, P1 browser items). Uncommitted, jj working copy.

## Changes
1. **Isolated profile by default.** `planBrowserProfile` (internal/llm/tools/browser_session.go) picks `config.BrowserProfileDir()/<type>` (~/.config/pando/browser-profile/<type>, persistent, never deleted). Real profile only with new `InternalTools.BrowserUseSystemProfile` (json `browserUseSystemProfile`). A `BrowserUserDataDir` that `browser.IsSystemProfileDir` recognises (auto-filled by old settings UIs) is ignored with a warning unless opted in. Persistent dirs are claimed per session (`claimBrowserProfile`); a second session or a lock error gets a temp profile (only temp dirs are RemoveAll'd). TUI settings and web-ui no longer auto-fill the detected profile. API GET/PUT carries `browserUseSystemProfile` (kept when client omits it).
2. **Permissions** (browser_permissions.go): `browser_navigate` asks once per new origin (GrantKey = origin, approved origins remembered per browser session, cleared on close; redirect targets auto-approved); `browser_evaluate` asks every call unless allow-for-session. Constructors now take `permission.Service` (nil = no check). Wired in agent/tools.go (both paths) and cmd/mcp_server.go. Navigate now returns final `url` + `requested_url`.
3. **Cancel**: `mergeBrowserCtx` = WithTimeout(sess.ctx) + `context.AfterFunc(callCtx, cancel)`.
4. **Screenshot**: default viewport `page.CaptureScreenshot`; `full_page` clipped to 1920x4096 CSS px (metadata `truncated`).
5. **Console/network**: `ringBuffer[T]` 500 entries each, dropped counter; tools return `{entries, dropped, note}` when drops happened.
6. **Locking**: registry lock no longer held during launch; per-session single-flight (`starting` map), in-flight starts count toward max sessions, close-while-starting discards. `launchBrowser` var is the test seam.
7. Accessibility snapshot refs: skipped (uiauto owned by another agent).

## Files
internal/browser/detect.go(+test), internal/config/{config.go,global_projects.go,init.go}, cmd/init.go, internal/llm/tools/browser_{session,navigate,evaluate,screenshot,devtools,permissions}.go, browser_hardening_test.go, browser_test.go, internal/api/handlers_config.go, internal/tui/page/settings.go, web-ui InternalToolsSettings.tsx, docs/configuration.md (Browser tools section).

## Verification
`go test ./internal/llm/tools/ -run Browser -race`, all of ./internal/llm/tools, ./internal/api, ./internal/browser pass; vet clean. Live Chrome overlay test confirmed redirect final URL, viewport 780x437 vs full 780x4096 clipped, console drop note. internal/config has one unrelated failure (Agent field count, another agent's NativeServerTools).
