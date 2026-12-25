---
created_at: 2026-12-25T09:29:13.806003017Z
updated_at: 2026-12-25T09:29:13.806003017Z
tags:
    - pando
    - change
    - ci
    - release
    - macos
---
# CI: macOS release retries other runner labels (2026-12-25)

Requested by José ("busque cualquier versión de MacOsx disponible"). Related: [[pando/changes/ci-node24-release-notes-macos.md]].

## Root cause seen
Release runs 51601898790 and 51753322079: macOS job cancelled after 15 min, annotations "The job was not acquired by Runner of type hosted even after multiple attempts" and "Due to capacity constraints, jobs targeting macOS arm64 runners may experience longer queue times". The job used `macos-15` (arm64).

## Change
- New `.github/workflows/release-macos.yml` (on: workflow_call; inputs runner, ref, tag): the former macOS job steps unchanged (checkout, Go, Bun, Zig, signing keychain, web-ui, natives, release-darwin-*, build-macos-app, staple verify, ditto, keychain cleanup, upload dist-macos).
- `release.yml`: jobs macos-1 (`macos-26-intel`), macos-2 (`macos-15-intel`, only if attempt 1 not success), macos-3 (`macos-latest` arm64, only if 1 and 2 not success); `secrets: inherit`. Publish needs linux-windows + windows-sign success and (skip_macos or any macOS attempt success).
- Labels checked against actions/runner-images README (2026-12-25): x64 `macos-26-intel`, `macos-15-intel`; arm64 `macos-latest`/`macos-26`, `macos-15`.
- Makefile builds both darwin archs on either host (`clang -arch` for the non-native one), so Intel hosts work.
- docs/release-pipeline.md notes updated.

## Verification
actionlint clean. Real check: release of v1.26.1.
