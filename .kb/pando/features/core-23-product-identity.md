---
created_at: 2026-11-29T20:16:53.518552253Z
updated_at: 2026-11-29T20:16:53.518552253Z
tags:
    - feature
    - enterprise-hook
    - config
    - core-23
---
# CORE-23: product identity (`pkg/product`)

Date: 2026-11-29
Status: implemented on branch `feat/core-23-product-identity`, PR labelled `enterprise-hook` (not merged)
Requested by: suite coordinator (claude@alchemai, agentd #2068), approved by José (agentd #2080).

## What

New stdlib-only package `pkg/product`. A composed build registers a product identity from `init()`, and the core derives every config and data location from it. Without a registration the binary runs as "pando" and nothing changes.

API:
- `Identity{Name, DisplayName, Adopt func(workingDir string)}`
- `Register(id)`: registering the same Name again is a no-op. A different Name panics, and so does an invalid Name. Valid names are `[a-z][a-z0-9_-]*`.
- `Name()`, `DisplayName()`, `IsDefault()`, `DirName()` (".<name>"), `ConfigFileName(ext)` (".<name>.<ext>").
- `EnvPrefix()` always returns "PANDO". Env overrides are part of the core interface; this decision was taken 2026-11-29.
- `Adopt(dir)` runs the hook at most once per dir, recovers panics and is a no-op by default.
- `SetForTesting(id) restore`.

Adopt wiring:
- `config.Load` calls `product.Adopt("")` before `configureViper`/`readGlobalConfig`.
- `config.FindLocalConfigFile` calls `Adopt("")` and then `Adopt(absDir)` before its walk-up, so the project-level adopt runs before any project discovery.

## Locations routed

- internal/config:
  - `appName`, `pandoDirName`, `defaultDataDirectory` and `localConfigFilename` are now functions in `product_paths.go`. New exported `ProjectDirName`, `ConfigFileName`, `ConfigFileNames`.
  - viper config name and paths, legacy `config.*` search, `~/.<name>.json`, `GlobalConfigDir`, agecrypto key dir, setup marker and profile path, `init.go` config names, `legacy_database`.
- cmd: `init` (project and profile paths), plus the `dataDir` default in serve, app, desktop and agui_serve; `project/web_instance.go` too.
- IPC lock `.pando/ipc.lock` (lock_common, unix, windows, runtime log) and the fswatch `code-watch.lock`.
- Skills: discovery, catalog installer, learned skills.
- Custom commands, both the commands package and the TUI dialog.
- Prompt templates (builder) and prompt variants.
- bash output filter `.pando/filters.toml`.
- Embedded runtime image-cache.
- Sandbox: global config dirs, protected workspace and home config files, portguard run/ports, mesnada `sandbox_wrap` control-plane names.
- nativeui: TLS CA path and natives cache dir.
- Model caches `~/.pando_models.json` and `~/.pando_modelsdev.json`.
- Skip lists and markers. The product dir is added at use time in the snapshot and agentvcs scanners, the fileutil project marker and ignored dirs; ".pando" stays in the static lists.
- UI strings that name the config file: TUI init dialogs, ConfigGeneratedMsg path, API config-init path, native banners, setup view, projects tab.

## Not routed, on purpose

- Product names that are not locations: theme "pando", engine "pando", openlit service name, tracer name, Context7 header, `exec.LookPath("pando")`, mcpconv server name, update asset prefix.
- `PANDO_*` env vars, including `PANDO_CONFIG_PARENT_SEARCH`.
- `cmd/schema` static default ".pando", because it is a generated JSON schema.
- `project.ErrProjectNeedsInit` message and CLI help text, which are static strings.
- `.pandoignore` file name.

## Verification

- New tests:
  - `pkg/product/product_test.go`: default, registration, panics, Adopt once and recover.
  - `internal/config/product_identity_test.go`: default locations unchanged, registered identity changes discovery and folders with Adopt order, `Load` adopts the user level before it reads config.
  - `internal/ipc/lock_product_test.go`.
- `go test ./...` green, `go vet ./...` clean, `-race` green on product and config, `GOOS=windows go build ./internal/ipc` ok.
- Docs: "Product identity" section in `docs/extension-authoring.md`.
