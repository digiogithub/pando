---
created_at: 2026-12-25T07:21:00.153838665Z
updated_at: 2026-12-25T07:21:00.153838665Z
tags:
    - pando
    - change
    - ci
    - release
---
# CI: Node 24 actions + release notes without macOS (2026-12-25)

Approved by José (agentd ask #5860 -> #5863 "Sí, incluir"). Related: [[pando/changes/it11-analysed-improvements-v1.25.0.md]], [[feature_release_pipeline_ci_actions]].

## What changed
- `.github/workflows/release.yml`, `build-matrix.yml`, `sandbox-e2e.yml`: actions/checkout v4->v7, actions/setup-go v5->v7, actions/upload-artifact v4->v7, actions/download-artifact v4->v8 (v8: digest mismatch fails by default), azure/login v2->v3. Unchanged: oven-sh/setup-bun@v2 (already node24), azure/trusted-signing-action@v0 (composite, no Node runtime; v1/v2 rebrand to artifact-signing — not touched to avoid signing risk).
- release.yml publish job: new step `Release notes header` (id notes) writes the header to GITHUB_OUTPUT from the files in dist/: with .pkg files it advertises macOS + "Install script (Linux and macOS)"; without, it says "This release has no macOS build" and "Install script (Linux)". `notes-header: ${{ steps.notes.outputs.header }}`.

## Why
Runs warned "Node.js 20 is deprecated ... forced to run on Node.js 24: actions/checkout@v4, actions/setup-go@v5, actions/upload-artifact@v4". Release v1.25.0 (skip_macos) notes advertised a .pkg that was not attached.

## Verification
actionlint on all workflows: clean; YAML parses. Not run on GitHub yet (first real check = next tag). No workflow does git push, so checkout v6+ credential-file change has no effect.

## Also found
On-demand macOS run 51601898790 (2026-12-24, tag v1.25.0, skip_macos=false) was cancelled after 15 min with no steps: no macOS runner acquired (same root cause as before, org runner/billing). v1.25.0 release untouched.
