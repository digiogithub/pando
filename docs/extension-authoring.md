# Writing a Pando extension

An extension is a Go package compiled into the Pando binary. It registers itself
at `init()` time, the manager provisions it at startup, and core subsystems find
what it can do by asking for the interfaces it implements.

Before writing one, check
[docs/extension-mechanisms.md](extension-mechanisms.md) — an MCP server, a Lua
hook or a skill is cheaper than a compile-time dependency, and most ideas fit
one of them.

The contract lives in `pkg/extension`. That package imports nothing but the
standard library, which is what lets a private module in another repository
depend on it. Nothing under `internal/` is reachable from an extension, by
design: `internal/extensions` is the only bridge between the two, and core is
free to refactor behind it.

## The smallest extension

```go
package hello

import (
	"context"
	"fmt"

	"github.com/digiogithub/pando/pkg/extension"
)

type Hello struct {
	greeting string
}

func (h *Hello) ExtensionInfo() extension.Info {
	return extension.Info{
		ID:          "tools.acme.hello",
		Name:        "Hello",
		Description: "Says hello.",
		Version:     "1.0.0",
		Author:      "ACME",
		License:     extension.LicenseMIT,
		New:         func() extension.Extension { return &Hello{} },
	}
}

func (h *Hello) Provision(_ context.Context, host extension.HostServices) error {
	h.greeting = host.String("Greeting", "hello")
	return nil
}

func (h *Hello) Validate() error {
	if h.greeting == "" {
		return fmt.Errorf("Greeting must not be empty")
	}
	return nil
}

func init() { extension.Register(&Hello{}) }
```

The registry stores the **factory**, never the instance you registered. Each
manager builds its own instances through `New`, so an extension may hold state
without two managers (a CLI command and a running app, say) sharing it by
accident.

### IDs

Dot-separated, most general segment first, lowercase `[a-z0-9_-]`:

```
tools.acme.jira
api.acme.audit
memory.sink.corp
ui.acme.dashboard
```

The first segment is what the extension mainly does. It is the namespace core
uses to talk about groups of extensions, and it is what license entitlements
match on (`memory.*`).

An invalid ID, a missing factory or a duplicate registration **panics at
`init()`**. That is deliberate: these are build mistakes, and a binary that
starts with a silently missing feature is worse than one that refuses to start.

## Lifecycle

```
Register (init)  →  Provision  →  Validate  →  Start  →  … running …  →  Stop  →  Cleanup
```

- **Provision** receives `HostServices`, including this extension's own config
  subtree. Do configuration reading and object construction here. Returning an
  error aborts this extension only.
- **Validate** rejects bad configuration. It runs after Provision, and a failure
  triggers `Cleanup` so a half-built extension does not leak.
- **Start / Stop** (`Lifecycle`) is for background work. Both must return
  promptly — start a goroutine, do not block in `Start`.
- **Cleanup** releases resources. It runs on shutdown and on unload.

Every one of these is optional. An extension that only declares tools implements
none of them.

A failing extension never aborts the others, and never stops Pando from
starting. Its error is recorded in its `Status` and logged. One broken optional
feature must not take down the editor.

## Configuration

```toml
[Extensions.Entries."tools.acme.hello"]
Enabled = true

[Extensions.Entries."tools.acme.hello".Config]
Greeting = "hola"
```

`HostServices.Raw` is that `Config` table, and `Bool`, `String`, `Int`,
`Float64`, `Duration`, `StringSlice` and `Map` are typed readers over it with
defaults. Read the config in `Provision`, validate it in `Validate`, and never
read it again — configuration is a startup input, not a live channel.

**Keys are case-insensitive.** The configuration system lowercases every key it
reads, so a `baseURL` in the file arrives in `Raw` as `baseurl`. The accessors
fold the key you ask for the same way, so `host.String("baseURL", "")` finds a
value written as `baseURL`, `baseurl` or `BASEURL`. Two option names in one
`Config` table that differ only in case are a mistake: the host keeps one,
ignores the other and logs a warning. Prefer the accessors over indexing `Raw`;
if you index it directly, use a lower-case key.

**Every option can be overridden from the environment**, which is how a
container configures an extension with no file at all. The variable is the
prefix, `EXT`, the extension ID and the key, uppercased with everything that is
not a letter or a digit replaced by an underscore:

```
PANDO_EXT_TOOLS_ACME_HELLO_GREETING=hola
```

`HostServices.ConfigEnvVar("Greeting")` returns that name, so an extension can
name it in an error message. An environment value wins over the file, matching
the precedence the host applies to core settings. Numbers, booleans and
durations are parsed from the string, and a list is comma-separated.

Two rules decide whether an extension loads at all:

- **Writing a `Config` table is itself an opt-in.** Configuring an extension
  without setting `Enabled = true` still loads it: configuring something you did
  not want on is a rarer mistake than forgetting the flag.
- **`[Extensions] Disabled = ["id"]` always wins.** It is the stronger switch,
  and it also turns off extensions that would otherwise load by default.

Bundled MIT extensions are on by default. Everything else must be switched on
explicitly, so that adding a private module to a build never silently changes
behaviour.

## Capabilities

Implement the interface, and the subsystem finds you. There is no registration
step per capability.

| Interface | What it does |
|---|---|
| `ToolProvider` | Adds tools the model can call |
| `ToolFilter` | Removes tools from the set (policy, allow-lists) |
| `ToolInterceptor` | Wraps every tool call (audit, quotas, redaction) |
| `CommandProvider` | Adds `pando ext <name>` CLI commands |
| `SlashCommandProvider` | Adds slash commands to the chat surfaces |
| `SkillCatalogDecorator` | Adds headers (a credential) to requests to the skill catalogue |
| `SkillInstallPolicy` | Allows or refuses each skill installation and update |
| `HTTPEndpointProvider` | Mounts routes under `/api/ext/<base>/` |
| `HTTPMiddlewareProvider` | Wraps the HTTP stack (auth, headers) |
| `EventSubscriber` | Receives internal events (sessions, messages, tools, MCP, skills, …) |
| `ConfigOverlayProvider` | Imposes configuration on the host and locks keys |
| `MemorySink` | Observes remembrance and KB writes |
| `RemembranceSearchWrapper` | Adds to or reorders remembrance search results |
| `FrontendProvider` | Ships WebUI assets and panels |
| `FrontendOverlay` / `FrontendReplacer` | Overrides parts of, or all of, the WebUI |
| `LicenseProvider` | Gates non-MIT extensions (one per build) |

Tool middleware sees **every** tool, core tools included — a policy extension
that could only filter other extensions' tools would be useless. `Priority()`
orders middleware; ties break on extension ID, so the order is identical in
every process for a given build.

A core tool always wins a name clash. An extension cannot shadow `bash` or
`edit`; the attempt is logged and dropped.

### Governing skill installations: `SkillInstallPolicy`

Every surface installs catalogue skills through one function, `catalog.Install`: content from
the configured catalogue first, the skill's GitHub repository only as a fallback, then the
installation is written with its lockfile entry. A `SkillInstallPolicy` is asked twice: before the
GitHub fallback (`Origin` is `github`, no checksum; refusing keeps the fallback closed) and right
before writing (with the content's `Origin` and SHA-256 `Checksum`). A non-nil error refuses, and
its message is what the user reads, so say who can change the decision. A panicking policy
refuses; a panicking `SkillCatalogDecorator` only loses its headers.

### Slash commands that steer their own turn: `SlashResult.Metadata`

A slash command returns a `SlashResult`. `Output` is shown to the user;
`Prompt` starts a model turn as if the user had typed it. `Metadata` travels
with that turn: the host starts it with `extension.WithTurnMetadata`, so every
provider request the turn makes — the first one and the ones after each tool
call — can read it with `extension.TurnMetadata(ctx)`. The usual reader is a
`ProviderRequestDecorator` that turns a value into a header:

```go
func (e *routing) RunSlashCommand(ctx context.Context, name, args string) (extension.SlashResult, error) {
    return extension.SlashResult{
        Prompt:   expand(name, args),
        Metadata: map[string]string{"routing.acme/task-type": "code-review"},
    }, nil
}

func (e *routing) DecorateProviderRequest(ctx context.Context, req extension.ProviderRequest) (map[string]string, error) {
    if t := extension.TurnMetadata(ctx)["routing.acme/task-type"]; t != "" {
        return map[string]string{"X-Acme-Task-Type": t}, nil
    }
    return nil, nil
}
```

The host passes the keys through without interpreting them, so namespace them
with your extension id. Metadata is ignored when `Prompt` is empty (no turn
starts) and when the prompt is queued as steering into a turn that is already
running (that turn keeps the metadata it started with).

### Imposing configuration: `ConfigOverlayProvider`

Most capabilities add something to Pando. This one changes what Pando *is
configured to be*, so it works differently: an extension does not get a write
handle on the configuration, it returns a document, and the host merges that
document on top of what it read from files and the environment.

```go
func (e *policy) ConfigOverlay(ctx context.Context) (extension.ConfigOverlay, error) {
    doc, ok := e.cache.Current() // whatever the extension fetched, out of band
    if !ok {
        return extension.ConfigOverlay{}, errors.New("no policy cached yet")
    }
    return extension.ConfigOverlay{
        Source:   "acme-policy",
        Values:   doc,                          // shaped like the config file
        Locked:   []string{"internalTools", "container"},
        Additive: []string{"bash.bannedCommands"},
    }, nil
}
```

Merge semantics, per key: a scalar replaces the loaded value; a map merges key
by key; a list of objects that all carry an `id` merges by that id, the overlay
entries first; any other list replaces, unless its path is named in `Additive`,
in which case the lists are unioned with the loaded values first.

`Locked` is the half that makes an overlay authoritative rather than merely a
default. A configuration mutator that would change a locked path fails, the
REST surfaces answer `409` with `"code": "config_key_locked"`, the TUI settings
page refuses the save, and `GET /api/v1/config/locked-keys` tells a UI which
fields to draw as managed. Locking a path the document does not set is
meaningful too: it freezes whatever the file says.

Four rules to build against:

- **`ConfigOverlay` is called during configuration load**, which happens before
  `Start` and can happen again at any time. Answer from a cache; never block on
  the network. Returning an error means "nothing to say", and the host keeps
  the configuration it already has — an overlay can never stop Pando starting.
- **Nothing is persisted.** The overlay lives in memory and is rebuilt from the
  provider on every load, so the configuration file keeps saying what the user
  wrote and stops fighting the provider.
- **To publish a new document, call `host.ConfigOverlays.ReapplyOverlays(ctx)`**
  (`extension.ConfigOverlayController`, on `HostServices`). It re-runs the whole
  load path. Do not call it from inside `ConfigOverlay`: reapplies are
  serialised, so you would be waiting for yourself.
- **Announcements land on the config event bus.** A load that merged an overlay
  publishes a `ConfigChangeEvent` with `Event: "overlay_applied"` and the
  changed keys, which is how a subsystem that copied a value out at startup
  learns to refresh it. `HostServices.Config.LockedKeys()` reads the live lock
  list.

### Observing what happens: `EventSubscriber`

`Topics()` names what you want (an empty list means everything, including
topics added later) and `HandleEvent` receives it. The topics core publishes:

| Topic | Types | ID | What it reports |
|---|---|---|---|
| `session`, `message`, `permission` | `created`, `updated`, `deleted` | resource id | the resource in its JSON form, the same shape the REST API exposes |
| `config` | `updated`, `overlay_applied`, `config_reloaded` | empty | which section moved, which keys changed, the current lock list |
| `tool` | `started`, `completed` | tool call id | tool name and agent, plus duration, outcome and failure reason on completion |
| `mcp` | `connected`, `auth_required`, `failed` | server name | the outcome of an MCP server handshake, with the transport and the connecting component |
| `skill` | `activated` | skill name | a skill switched on for a run, and what activated it |
| `provider` | `created`, `updated`, `deleted` | account id | the set of configured provider accounts moved |

Payload field names are documented on each topic constant in
`pkg/extension/event.go` and are a contract of that package.

What is deliberately **not** in a payload: tool arguments and results, skill
instructions, provider keys, tokens and base URLs. These topics are for
accounting and inventory, not for copying the conversation or the credentials
out of the process. An extension that must see tool arguments uses
`ToolInterceptor`, where the interception is explicit.

Publishing never blocks the work it reports, and events are dropped rather than
queued when a subscriber is slow, so an extension that must not lose an event
buffers it itself.

### Running a prompt: `HostServices.Prompts`

An extension that automates Pando (a schedule, a webhook, a batch job) can run
a turn through the host's own agent:

```go
res, err := host.Prompts.RunPrompt(ctx, extension.PromptRequest{
    Prompt:      "summarise today's commits",
    AutoApprove: true, // nobody is watching to answer a permission request
    OnProgress:  func(p extension.PromptProgress) { log.Print(p.Delta) },
})
```

It is the non-interactive contract, the same one `pando -p` uses: one prompt
in, one answer out, with token totals and cost on the result. Sessions,
messages, models and the tool loop stay inside core. `Prompts` is nil in a
process with no agent, so check it before calling; `AutoApprove` applies to the
run's own session and is lifted when the turn ends.

## What the host guarantees

Extensions run **in-process, unsandboxed, with full access**. There is no
security boundary here; there is a reliability one, and it works in one
direction only.

- **Every call from core into extension code is panic-guarded.** A panicking
  extension loses its turn — its tools are dropped, its event is skipped, its
  command exits with an error — and Pando keeps running. See
  `internal/extensions/guard.go`.
- **Declarative calls have a deadline** (30s): listing tools, naming panels,
  answering which topics you want, handling an event. These must return
  promptly by contract. Past the deadline the *caller* is released and your
  result is ignored — a wedged goroutine cannot be killed in Go, so it is
  abandoned. Do not do slow work in a declaration.
- **Tool `Run` has no deadline.** It may legitimately take minutes, for the same
  reasons `bash` does. Honour the context you are given: that is how the host
  tells you the user gave up.

None of this makes a bad extension safe. It makes a *broken* one survivable.

## Licensing

Non-MIT extensions can be gated by an entitlement check. The rules:

- MIT extensions are never gated.
- A build with no `LicenseProvider` compiled in gates nothing, and logs that it
  is not gating. The absence of the gate is a fact about how the binary was
  built, not something a customer did; refusing to start every enterprise module
  over a packaging mistake would turn it into an outage.
- A `LicenseProvider` is never gated by its own check, and loads before
  everything else.
- A refused extension gets `Status.Unlicensed` and shows as `unlicensed` in
  `pando extensions list`, separately from a load error. The two need different
  answers: one is a bug report, the other is a question for whoever owns the
  contract.

Core owns the format and the verification (`pkg/extension/license.go`: Ed25519
over the license claims, entitlements matched exactly, by namespace `ns.*`, or
`*`). The enterprise module owns the trusted public keys and decides where the
license file comes from. **No public key belongs in the OSS core** — a key
anyone can rebuild core with is a key anyone can mint entitlements against.

Embed `extension.LicenseGate` rather than reimplementing the expiry and
entitlement rules, so every build answers the same way:

```go
claims, err := extension.VerifyLicense(data, trustedKeys)
if err != nil {
	return extension.NewUnlicensedGate(path, err), nil
}
return extension.NewLicenseGate(claims, path), nil
```

This is entitlement gating, not tamper protection. A binary handed to a customer
is in their hands. The protection that matters is that enterprise source lives
in a private module.

## Product identity

A composed build that ships as its own product, rather than as Pando with extra
features, registers a product identity with `pkg/product`. The core derives every
configuration and data location from it, so the product never reads or writes the
files of a plain Pando on the same machine:

| Location | Default (`pando`) | Registered `acme` |
| --- | --- | --- |
| Project and home config file | `.pando.toml`, `.pando.json` | `.acme.toml`, `.acme.json` |
| Project state (database, Mesnada, locks, caches) | `<project>/.pando/` | `<project>/.acme/` |
| User state (skills, commands, image cache) | `~/.pando/` | `~/.acme/` |
| User config (age keys, profile config, templates, LSP, TLS, tokens) | `$XDG_CONFIG_HOME/pando` or `~/.config/pando` | `$XDG_CONFIG_HOME/acme` or `~/.config/acme` |

```go
package acme

import "github.com/digiogithub/pando/pkg/product"

func init() {
	product.Register(product.Identity{
		Name:        "acme",
		DisplayName: "Acme",
		UpdateMessage: "Ask your administrator for the new version of Acme.", // optional
		Adopt:       importLegacyLayout, // optional
	})
}
```

Rules:

- Register from `init()`, before the core loads any configuration. A binary is one
  product: registering the same `Name` again is a no-op, a different `Name`
  panics, and so does an invalid one (lowercase ASCII letters, digits, `-`, `_`,
  starting with a letter).
- Without a registration the binary is plain Pando, with exactly the locations
  above.
- Environment overrides keep the `PANDO_` prefix for every identity
  (`product.EnvPrefix()`): they are part of the core's interface.
- `Adopt`, when set, runs once with `""` before the user-level config is read and
  once per working directory (absolute path) before project config discovery, so
  the product can import a layout it used before. It must not fail the start: log
  and return. A panic inside it is recovered and logged.
- A registered product is never updated from Pando's releases, which would replace
  it with plain Pando: `update` refuses with `UpdateMessage` (or a generic text)
  and no surface announces new versions.
- Product names in the UI (theme names, the `pando` engine, CLI help) are not
  locations and do not change.

In tests, `product.SetForTesting(id)` swaps the identity and returns a restore
function.

## Testing

Use a private registry so your tests never see whatever the rest of the binary
registered:

```go
reg := extension.NewRegistry()
reg.Register(&Hello{})
mgr := extension.NewManager(extension.Options{
	Registry: reg,
	Entries:  map[string]extension.Entry{"tools.acme.hello": {Enabled: true}},
})
if err := mgr.Load(context.Background()); err != nil {
	t.Fatal(err)
}
defer mgr.Cleanup()
```

Test what happens when your extension fails, not only when it works: an
extension is optional by definition, and how it degrades is part of its
behaviour.

## Building

Extensions are linked in at build time. Composing a binary from the core plus
private modules is `xpando`'s job — see
[docs/extension-builds.md](extension-builds.md).

## Gotchas

- **`//go:embed` cannot cross module boundaries.** A private module must embed
  its own assets and hand them over as an `fs.FS`.
- **Viper splits dotted keys.** `[Extensions.Entries."a.b.c"]` decodes to nested
  maps; `internal/config` puts the segments back together. Do not read
  `Entries` directly.
- **Do not blank-import a private module from the public repo.** It would force
  a `require` on a module OSS users cannot fetch, and break `go mod tidy` for
  them. Composition happens in a generated main module.
- **Adding a field to `HostServices` is backwards compatible. Removing or
  retyping one is not.** The same goes for `MemoryEvent`: widening it later
  means a coordinated release of core and every private module.

## See also

- [docs/extension-mechanisms.md](extension-mechanisms.md) — extension, MCP, Lua, or skill?
- [docs/extension-builds.md](extension-builds.md) — `xpando` and the build matrix
- [docs/extension-frontend.md](extension-frontend.md) — panels and assets
- [docs/extension-memory.md](extension-memory.md) — the memory capability
