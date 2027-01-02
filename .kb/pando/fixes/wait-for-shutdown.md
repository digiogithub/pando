# `pando app` and `pando serve` wait for their shutdown

`http.Server` returns from `Serve` as soon as its shutdown begins. Both commands returned then and ended the process,
so `app.Shutdown` and what extensions store when they stop could be cut short.

`serveUntilShutdown` in `cmd/shutdown_signal.go` now waits for the stop, for 5 seconds at most. A server that fails to
start still returns at once, and a second Ctrl+C ends the process at once. Reported by a program built on Pando. Tests: `cmd/shutdown_signal_test.go`.
