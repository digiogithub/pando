# AG-UI always asks for its token on the network

Date: 2027-01-02.

Config files saved by versions before v1.31.0 can hold `RequireToken = false` although nobody chose it (see
[[config-save-keeps-defaults]]). A wrong `false` cannot be told from a chosen one, so it now applies only to requests
that arrive on a loopback address. From the network the token is needed, and the error says why.

- `internal/agui/deps.go`, `Config.NetworkToken`; `internal/agui/server.go`, `authorize` and `onLoopback`, which look at
  the connection, so the rule follows the server when external access is switched on while it runs.
- `internal/api/server.go` sets it. `agui-serve --no-token` does not: there it is an explicit choice.
- `cmd/agui_notice.go`: `serve` and `app` print a warning at start-up; the log has it too.

Limit: behind a reverse proxy on the same machine, every request looks local.

Tests: `internal/agui/network_token_test.go`; checked with the real program on localhost, on 0.0.0.0 and with AG-UI on
its own port.
