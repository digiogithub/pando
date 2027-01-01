# The embedded MCP listener stays on loopback and refuses other web pages

Date: 2027-01-01. Fixed in v1.30.3.

With `mesnada.enabled`, the app serves MCP over HTTP without a token. Three defects let others reach it:

- An empty `mesnada.server.host` bound every network interface, and the configuration templates wrote one. An empty
  host now means `127.0.0.1` (`internal/app/app.go`), and the templates name it (`cmd/init.go`,
  `internal/config/init.go`).
- CORS refused the preflight of an unknown origin, but a page can send a "simple" POST that needs none, and the
  server ran it: a web page open in the user's browser could call `tools/call`, which includes `spawn_agent`.
  `internal/mesnada/server/browser_guard.go` checks `Origin`, `Sec-Fetch-Site` and, without a token, `Host` (DNS
  rebinding).
- Another site could put the task UI in a frame. It now sends `X-Frame-Options` and `frame-ancestors`.

Clients that are not browsers send none of those headers and keep working. `pando mcp-server` always has a token.

Behaviour changes: to serve other machines set the host explicitly (`0.0.0.0` or an address), and do so only on a
trusted network, because there is still no token. On such a listener the task UI must be opened by IP address, not
by name. On a loopback listener `Host` must be a loopback name or `host.docker.internal`. A page on another local
port gets 403.

Limit: on a listener exposed on purpose, a rebound page can still read GET routes.

Tests: `internal/app/mesnada_listener_test.go`, `internal/mesnada/server/cross_origin_test.go`,
`internal/config/init_mesnada_host_test.go`.
