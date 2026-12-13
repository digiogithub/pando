---
created_at: 2026-12-13T09:32:33.153283098Z
updated_at: 2026-12-13T09:32:33.153283098Z
tags:
    - fix
    - security
    - dependabot
    - dependencies
---
# Dependabot triage 2026-12-13 (release v1.11.2)

Previous rounds: [[pando/fixes/dependabot-pr30-bun-lock-sync-codeql-dismiss-2026-10-29.md]], [[pando/fixes/dependabot-bun-lock-go-modules-2026-10-13.md]].

## Why
35 open alerts (11 high, 23 moderate, 1 low) and three open PRs: #34 (Go excelize), #36 (hono in the CopilotKit example), #35 (KB front-matter dates, see [[pando/fixes/kb_frontmatter_dates_preserved.md]]).

## Changed
- `go.mod`: klauspost/compress 1.20.2, excelize 2.11.1 (supersedes PR #34), OpenTelemetry 1.47.0, and golang.org/x/* through them.
  - x/sys 0.49 renamed `unix.LandlockRulesetAttr` fields to `Handled_access_fs` / `Handled_access_net`: `internal/sandbox/helper/landlock_linux.go` and its test follow.
- `web-ui`: i18next 25 to 26, react-i18next 17.1, react-router-dom 7.18.5+, eslint 10.17, typescript-eslint 8.75. Overrides: cross-spawn, dompurify, terser, glob ^15 (workbox-build wants ^11; glob 11 pulled the vulnerable minimatch 10). `bun.lock` and `package-lock.json` in sync.
- `examples/copilotkit`: next 16.5.1, hono 4.13.26 (supersedes PR #36). Overrides: @hono/node-server ^2.1.3, cross-spawn, dompurify, ws, graphql-scalars pinned to 1.24.0 (vulnerable range starts at 1.24.1; the 2.x fix is outside what CopilotKit accepts).

## Not fixable
- docker/docker #231: no patched release.
- zod #180: CopilotKit and @ag-ui need zod 3.x, the fix exists only in 4.6.6.

## Verification
- `go build`, `go vet`, full `go test ./...`; `-race` on rag, llm/tools, sandbox, telemetry. Real Landlock sandbox test passes.
- web-ui: `bun audit` and `npm audit` report 0; build (PWA precache still 32 entries), eslint 0 errors, 190 vitest tests, built UI renders in headless Chrome.
- CopilotKit example: `next dev --webpack` against a real `pando agui-serve` answers runtime `info` with 200.

## Known, older than this change
- `next build` in `examples/copilotkit` fails before and after: Turbopack cannot resolve the symlinked `@pando-ai/sdk/agui`, and `app/page.tsx` uses `PandoTodo.id`, which the local SDK does not declare.
- `next dev` writes `AGENTS.md` and edits `tsconfig.json` in the example: discard them.
