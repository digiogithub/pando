# Web UI

Pando ships a PWA Web UI written in React and embedded into the binary. Use it locally or
remotely from a browser (it pairs well with a Tailscale or ZeroTier VPN); `pando app` also opens
it inside the native desktop window.

## Features

- **Code editor**: the same editor component as Visual Studio Code, with syntax highlighting and
  LSP features.
- **File explorer**: browse and search project files.
- **Session history**: view and manage past conversations.
- **Real-time updates**: AI responses and tool output stream live over WebSockets.
- **Interactive terminal**: a real shell running in a PTY, streamed to xterm.js over a WebSocket —
  the same experience as the TUI terminal, with full-screen programs (`vim`, `htop`, `less`),
  colors, job control and Ctrl+C. Tabs are independent shells that keep running in the
  background, and a page reload reattaches to them instead of losing them. The older
  single-command endpoint (`POST /api/v1/terminal/exec`), which keeps a dangerous-command filter,
  remains as a fallback for clients that cannot use WebSockets.

> **Security:** like the TUI terminal, the Web UI terminal is an unrestricted shell — anyone who
> can reach the Web UI *and* holds its auth token gets interactive shell access as the user
> running Pando. The server binds to `localhost` by default; think carefully before exposing it
> with `--host 0.0.0.0` (prefer a VPN such as Tailscale/ZeroTier) and enable WebUI Access below.

## Project tabs and the frame origin

With `[Projects] Enabled = true`, clicking a project opens it in a tab of the main Web UI. Each
tab is an iframe showing that project's own Pando instance (a background `pando serve` child,
reached through the parent; the child's token never leaves the server).

Project frames are served from a **separate origin**: the parent opens a second listener, the
*frame listener*, on an ephemeral port next to the main one (same bind host, same certificate,
registered in the sandbox port guard). A project is mounted at
`https://<host>:<frame port>/p/<project id>/`. Because the port differs, the browser treats the
frame as another origin: a script inside a project tab (a design preview, an extension panel, a
hostile file of the project) cannot read the parent's stored token, touch the parent page or
call the parent API. The parent API refuses any request whose `Origin` is the frame origin.

How a tab authenticates:

1. The Web UI asks the parent API for a ticket (`POST /api/v1/projects/{id}/web/ticket`; the
   open and list endpoints also return one in `web_url`). A ticket is random, single use,
   valid for 30 seconds and bound to one project.
2. The iframe loads `…/p/<id>/?ticket=…`. The frame listener redeems it, sets an `HttpOnly`,
   `SameSite=Strict` cookie scoped to `/p/<id>/` and redirects to the clean URL. The cookie is
   an HMAC with a per-process secret, never an API token, and stops working when the parent
   restarts (the tab then fetches a new ticket).
3. Writes and websocket upgrades authenticated only by that cookie must come from the frame
   origin itself (`Sec-Fetch-Site: same-origin` or a matching `Origin`).

The frame listener follows the main listener: it moves with the external-access toggle (keeping
its port when it can), it is closed on shutdown, and when the server is exposed behind
**WebUI Access** a frame without a session answers `401 basic_auth_required`. The session can
only be minted through the parent API, which is itself behind basic auth.

Trade-off: there is one frame origin for all projects. Children are isolated from the parent
UI, **not from each other**: a script in one project tab could request another open project
through the shared origin. Per-project ports would close that gap at the cost of one listener
(and, in a plain browser, one certificate acceptance) per open tab.

Design previews work inside project tabs: they are served through the frame origin. The
parent-origin path `/api/v1/projects/{id}/web/` remains for header-authenticated API clients
(the native desktop shell) and still refuses previews.

If the browser cannot reach the frame origin (closed port, or a self-signed certificate not yet
accepted for that port), the tab shows the frame address with **Open** (accept the certificate
there) and **Retry**. Importing Pando's local CA (`~/.config/pando/tls/ca.crt`) avoids the
prompt altogether.

## Decision model settings

**Settings > Decision model** (AI group) configures the shared [decision model](decision-model.md)
once for every feature that needs a quick classifier: provider (Ollama, TypeSafe Jev or a custom
gateway), base URL, API key (never shown, with keep/clear), extra headers, keep-alive, timeout,
model discovery with **Pull** for suggested Ollama models, **Test connection** and a privacy note
for hosted providers. Model auto mode, the `persona-selector` agent and Remembrances show a
read-only "decision model in use" row that links to this page and warns when their option is on
and no model is configured. Remembrances also gains the relevance filter toggles, threshold,
candidate limits and the "allow hosted providers" switch, and the chat shows a
`Context filter: kept N/M` notice when the filter dropped context.

> The page was implemented and unit-tested (Vitest) with the decision-model work; it has not been
> exercised by hand in a browser or the desktop app as part of this documentation.

## WebUI Access (protecting a remotely exposed server)

`pando serve` and `pando app` expose the agent over HTTP — including the bash tool, the
terminal and file writes — so a server bound to anything other than localhost must be
protected. **WebUI Access** adds HTTP Basic Auth in front of the API:

```bash
pando app --host 0.0.0.0   # reachable from the network: credentials are required
pando app                  # bound to localhost: credentials are never asked for
```

Manage it from **Settings → Services → WebUI Access** in the Web UI: switch it on and add
one or more username/password pairs. The rules are:

- Only the `/api/` surface is guarded; static assets stay public so the PWA service worker
  can precache them.
- Credentials are only demanded once the server is exposed, i.e. started on a non-loopback
  host. Bound to localhost the setting stays inert and local development is unaffected.
- Where the request comes from makes no difference: on a `0.0.0.0` bind the browser on your
  own machine is asked to sign in too, because the port is open to the network either way.
- Passwords are stored **age-encrypted** in your config file (`age1:` prefix), exactly like
  provider API keys, using the key set in `~/.config/pando/keys/`.
- Access control cannot be enabled without at least one user, and deleting the last user
  turns it off, so the server can never demand credentials that do not exist.
- The Web UI shows its own login dialog; CLI clients get a standard challenge:

```bash
curl -u admin:secret http://my-host:9999/api/v1/token
```

```toml
[Server]
Enabled     = true
Host        = '0.0.0.0'
Port        = 9999

[Server.BasicAuth]
Enabled = true

[[Server.BasicAuth.Users]]
Username = 'admin'
Password = 'age1:...'   # written by the panel, never by hand
```
