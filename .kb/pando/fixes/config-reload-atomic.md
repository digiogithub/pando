# A reload replaces the configuration at once

`config.Reload` set the global configuration to nil and `Load` then filled a new one in place. For as long as a load
lasts (files, overlay providers, a check of local model servers) every other goroutine read nil or an unfinished value:

- the process crashed (`LSPRegistry` on nil, `WorkingDirectory` with "config not loaded");
- a web server open to the network with a user and password answered without asking for them (confirmed by a test);
- the user's or the organization's values for the sandbox and forbidden commands were missing (read in the code).

Now `build` works on a value of its own, passed on as `cfg`, and `loadAndPublish` puts it in effect with its locks, its
changed keys and the copy that saves compare with. A load that fails, or panics, leaves all of the previous one. Loads run
one at a time and events are sent once the new one is in effect.

Rules for new code:

- A function that runs during a load takes `cfg *Config`. It must not call `Get`, `IsKeyLocked` or `LockedKeys`: those
  answer for the configuration in effect. Use `isKeyLockedFor(cfg, …)` and `lockedKeysFor(cfg)`.
- A `*Config` is a snapshot. It used to be rewritten in place, which was a data race. Long-lived code calls `config.Get()`
  each time it reads. Changed for this: the view of extensions, the browser registry, the model resolver of subagents, and
  the commands that kept the value they loaded before extensions applied their overlays.

- `extensions.Options.Config` and `tools.InitBrowserRegistry` take nil to follow the configuration in effect. Only a test
  gives them a fixed one.
- Code that cannot read the configuration must close, not open: without one, the web server asks for the password.

Not covered, and older than this: `Update*` functions still change the configuration in effect in place, so a reader can
meet a half-done update, and an update made while a reload runs can be missing in memory until the next reload. The flags
of `pando mcp-server` are written the same way and a reload drops them.

Tests: `internal/config/reload_test.go`, `TestBasicAuthHoldsDuringAReload`. All but the subscriber and panic ones were
seen to fail with the previous code.
