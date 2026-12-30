---
created_at: 2026-12-30T20:22:42.482482064Z
updated_at: 2026-12-30T20:22:42.482482064Z
---
# Dependabot 2026-12-30: OpenTelemetry 1.48.0, minimatch 11.0.31

Date: 2026-12-30. Five new moderate alerts appeared on main right after the v1.30.0 push (new advisories, not caused by the change):
- #271-#274 go.opentelemetry.io/otel/exporters/otlp/otlptrace(/otlptracehttp) < 1.48.0 (credential disclosure in exporter header logs, retry budget bypass, malformed HTTP losing spans).
- #275 minimatch 11.0.0-11.0.24 in web-ui (compile-time CPU DoS).

Fix (local commit "fix(deps): OpenTelemetry 1.48.0 and minimatch 11.0.31", after v1.30.0):
- `go get` otel, otlptracehttp, otlptrace, sdk, trace @v1.48.0 + `go mod tidy`. Tidy also moved x/crypto 0.59, x/net 0.63, x/sys 0.50, grpc 1.85 (indirect), backoff v5->v7 (indirect), added `golang.org/x/crypto/openpgp v0.1.0-deprecated` (openpgp split into its own module in x/crypto 0.59), pflag became direct (cmd imports it).
- web-ui: `npm update minimatch --package-lock-only` (11.0.31; filelist keeps minimatch 5.1.9) and `bun update minimatch` (bun.lock minimatch 11.0.31, @isaacs/nonrecursive-glob-match 1.1.14). package.json unchanged. Both lockfiles matter: Dependabot reads package-lock.json and bun.lock.

Verification: `go build ./...`; full `go test ./...` exit 0; otel packages (internal/llm/provider, internal/observability) ok; `bun run lint` 0 errors (6 pre-existing warnings).
