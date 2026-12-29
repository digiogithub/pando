---
created_at: 2026-12-29T10:46:15.173644984Z
updated_at: 2026-12-29T10:46:15.173644984Z
tags:
    - projects
    - security
    - webui
    - api
---
# PANDO-US-0116: project frames from a separate origin (2026-12-29)

Resolves finding M4 of [[pando/fixes/project_workspaces_security_hardening.md]]; replaces [[pando/fixes/project_web_proxy_cookie_auth.md]]. Implemented by a subagent, core reviewed by the main agent.

## Decision: one shared frame listener, path per project
A second listener (`internal/api/project_frames.go`) on an ephemeral port, same bind host and TLS cert as the main listener, portguard `project-frames`, follows `Rebind` (keeps port when possible), closed in `Shutdown`, never opened in project-child mode. Serves `/p/{id}/…` -> child proxy. Trade-off: children are isolated from the parent, not from each other (a script in one project tab can request another open project over the shared origin, since cookies are sent by request URL). Per-project ports were rejected: one listener, rebind and certificate acceptance per tab. Documented in docs/webui.md "Project tabs and the frame origin".

## Auth
- Tickets: `POST /api/v1/projects/{id}/web/ticket` (also in `web_url` of `web/open` and `GET /projects/web`): random 32 bytes, single use (any attempt burns it), 30 s TTL, bound to project id, max 256 kept.
- Frame listener redeems `?ticket=` -> cookie `pando_frame` (HttpOnly, SameSite=Strict, Secure on TLS, Path `/p/{id}/`, value base64(parent origin) + HMAC-SHA256(per-process secret, id \0 parent origin)) -> 303 to clean URL with no-referrer. Reload with a spent ticket + valid cookie just redirects; otherwise 401 `invalid_frame_ticket`.
- Cookie-only writes/websockets need the same-origin proof (`cookieRequestAllowed`). Parent API token not accepted on the frame listener. Exposed with basic auth and no session: 401 `basic_auth_required` (no WWW-Authenticate).
- Old same-origin cookie path removed (`pando_project_web`, setProjectWebCookie...). `/api/v1/projects/{id}/web/` kept for header-token clients (native desktop via client.Derive), previews there refused with 403 `preview_requires_frame_origin`.

## Frame responses, CORS, bridge
- Child `PANDO_PUBLIC_BASE=/p/{id}`; HTML gets `frame-ancestors 'self' <parentOrigin>`, no X-Frame-Options; `window.__PANDO_PARENT_ORIGIN__` injected (not into previews). Previews go through the frame proxy (old 403 `not_available_in_project_tab` gone); child web UI rewrites preview URLs with `rebasePreviewURL`.
- `corsMiddleware` answers 403 `frame_origin_forbidden` to any Origin on the frame port (incl. OPTIONS).
- Bridge (`web-ui/src/lib/projectFrameBridge.ts`): parent checks `event.origin === frame origin` and posts to it; child checks/posts to the injected parent origin (silent without it). `projectFrameOrigin()` refuses same-origin frames and non-http URLs.
- WebUI: ProjectFrameHost uses ticket from open/list on first mount, else requests a fresh one; probes `<frameOrigin>/health` (no-cors); ProjectWorkspace shows frame address with Open (accept certificate) / Retry, 7 locales; `projectTabsStore` holds frameStatus/frameOrigin. API rows no longer carry `web_url`; open/list/ticket return absolute `web_url` with ticket + `frame_origin`.

## Verification
go test ./internal/api/... ./internal/project/... ./cmd/... -count=1, -race on internal/project and frame tests in internal/api, vet, gofmt; web-ui typecheck, lint (0 errors), test 222/222, build; Playwright e2e `web-ui/scripts/e2e-project-tabs.sh` PASS, asserting from inside the frame: parent localStorage/document throw SecurityError, credentialed fetch to parent API fails, no parent token on frame origin, `pando_frame` not JS-readable, ticket stripped from URL; plus PTY terminal, keep-alive, reload restore, close-with-stop. Main agent: full `go test ./...` exit 0 after syncing internal/nativeui/i18n/locales from web-ui (TestLocalesInSyncWithWebUI).

Not verified: chat SSE through the frame in e2e (unit-level only), previews live in e2e, desktop webviews (native desktop uses header path), bridge theme/lang/title live. Risks: certificate acceptance per port with self-signed TLS; frame port changes each restart (fixed FramePort config = follow-up); `isFrameOrigin` matches any host on the frame port.
