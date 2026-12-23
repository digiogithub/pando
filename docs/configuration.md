# Configuration

Pando looks for configuration in the following locations:

- `$HOME/.pando.json` or `$HOME/.pando.toml`
- `$XDG_CONFIG_HOME/pando/.pando.json` or `$XDG_CONFIG_HOME/pando/.pando.toml`
- `./.pando.json` or `./.pando.toml` (local directory)

Both JSON and TOML formats are supported. Pando auto-detects the format based on the file extension.

## Environment Variables

You can configure Pando using environment variables (prefixed with `PANDO_` for app-specific settings):

| Environment Variable       | Purpose                                                                          |
| -------------------------- | -------------------------------------------------------------------------------- |
| `ANTHROPIC_API_KEY`        | For Claude models                                                                |
| `OPENAI_API_KEY`           | For OpenAI models                                                                |
| `GEMINI_API_KEY`           | For Google Gemini models                                                         |
| `GITHUB_TOKEN`             | For Github Copilot models                                                        |
| `VERTEXAI_PROJECT`         | For Google Cloud VertexAI (Gemini)                                               |
| `VERTEXAI_LOCATION`        | For Google Cloud VertexAI (Gemini)                                               |
| `GROQ_API_KEY`             | For Groq models                                                                  |
| `AWS_ACCESS_KEY_ID`        | For AWS Bedrock (Claude)                                                         |
| `AWS_SECRET_ACCESS_KEY`    | For AWS Bedrock (Claude)                                                         |
| `AWS_REGION`               | For AWS Bedrock (Claude)                                                         |
| `AZURE_OPENAI_ENDPOINT`    | For Azure OpenAI models                                                          |
| `AZURE_OPENAI_API_KEY`     | For Azure OpenAI models (optional when using Entra ID)                           |
| `AZURE_OPENAI_API_VERSION` | For Azure OpenAI models                                                          |
| `LOCAL_ENDPOINT`           | For self-hosted models                                                           |
| `PANDO_DEV_DEBUG`          | Enable dev debug mode (`true`)                                                   |
| `SHELL`                    | Default shell to use (if not specified in config)                                |
| `PANDO_SANDBOX`            | Host command sandbox override: `off`, `workspace-write`, `read-only`, `strict` (see [sandbox.md](sandbox.md)) |
| `PANDO_TELEMETRY_TOKEN`    | Ingest token for a self-hosted telemetry sink (see [telemetry.md](telemetry.md)) |
| `PANDO_TELEMETRY_ENDPOINT` | Custom telemetry endpoint; requires `PANDO_TELEMETRY_TOKEN` |
| `PANDO_BETTERSTACK_TOKEN`  | Build-time Better Stack ingest token (maintainer builds only) |
| `PANDO_DELEGATION_REUSE_WARM_INSTANCES` | Route delegated tasks to warm per-project instances (see [delegation.md](delegation.md)) |
| `PANDO_DELEGATION_AUTO_START_WARM_INSTANCE` | Auto-start a warm instance when none is running |
| `PANDO_DELEGATION_WARM_INSTANCE_IDLE_TIMEOUT` | Stop idle router-started warm instances after this duration (`0` disables) |
| `PANDO_DELEGATION_ALLOW_EXTERNAL_WARM_TARGETS` | Caller side of hot-peer IPC delegation |
| `PANDO_DELEGATION_ACCEPT_DELEGATIONS` | Target side of hot-peer IPC delegation |
| `PANDO_DISABLE_SESSION_CRON` | Set to `1` to disable session-scoped cron (`cron_create`, `/loop`; see [session-cron.md](session-cron.md)). Config: `sessionCron.enabled` (default `true`) |
| `PANDO_PARALLEL_TOOL_CALLS` | Set to `0`/`false`/`off` to run every tool call of a turn one at a time. By default, consecutive read-only calls that never prompt (`view`, `ls`, `glob`, `grep`, `cache_read`, `session_history`, `diagnostics`, `skill`, `tool_search`, KB/memory/code search tools) run concurrently, up to 8 at once; writes, `bash`, permission-gated tools (`fetch`, web searches, Context7, Sourcegraph), subagents and all MCP tools run alone as barriers. Results keep the call order. |

The model of the low-latency `voice` chat profile is set with `voice.model` (default
`copilot.claude-haiku-5.5`); see [voice-profile.md](voice-profile.md).

## Configuration File Structure (JSON)

```json
{
  "data": {
    "directory": ".pando/data"
  },
  "providers": {
    "anthropic": {
      "apiKey": "your-api-key",
      "disabled": false
    }
  },
  "agents": {
    "coder": {
      "model": "claude-3.7-sonnet",
      "maxTokens": 5000
    }
  },
  "shell": {
    "path": "/bin/bash",
    "args": ["-l"]
  },
  "mcpServers": {},
  "lsp": {},
  "debug": false,
  "autoCompact": true
}
```

## Configuration File Structure (TOML)

```toml
[data]
directory = ".pando/data"

[providers.anthropic]
apiKey = "your-api-key"
disabled = false

[agents.coder]
model = "claude-3.7-sonnet"
maxTokens = 5000

[shell]
path = "/bin/bash"
args = ["-l"]

debug = false
autoCompact = true
```

## Context strategy

The global `contextStrategy` (`compact` default, `recall`, `hybrid`) can be changed from
**Settings > General** in the web app, the native desktop and the TUI (`PUT /api/v1/settings`
with `context_strategy`). It applies to new compactions without a restart; per-agent
`agents.<name>.contextStrategy` overrides still win.

## Working-context budget and tool-result clearing

Auto-compaction fires at `autoCompactThreshold` (0.85) of the model window. On a 1M-token
model that is ~850k tokens re-sent on every step, so an absolute cap applies on top:

- `contextBudgetTokens` (top level, default `200000`; per agent `agents.<name>.contextBudgetTokens`):
  compaction fires at `min(autoCompactThreshold x window, contextBudgetTokens)`. `0` disables the
  cap. Windows up to ~235k are unaffected by the default. The run-end background compaction and
  the `recall` verbatim tail scale with the capped value.
- `toolResultClearing` (top level, default `true`; per agent `agents.<name>.toolResultClearing`):
  once the estimated context passes 60% of that trigger, old tool results are replaced in the
  outgoing request (never in the stored session) by
  `[tool result cleared to save context — <tool> <args>; recover with session_history(message_id="…", full=true) or cache_read(cache_id="…")]`.
  Clearing works on every provider and runs in batches: one pass clears the oldest results until
  the context is at 40% of the trigger, then nothing changes until it grows past the trigger again,
  so the prompt-cache prefix stays stable between batches. The 8 most recent results, the results
  of the step the model has not answered yet, results under 2 KB and state tools (todos, memory,
  plans) are never cleared.

Both can be changed from **Settings > General** in the TUI or with `PUT /api/v1/settings`
(`context_budget_tokens`, `tool_result_clearing`). Anthropic's server-side `clear_tool_uses`
(`providerAccounts[].anthropicContextManagement`) stays off by default; client-side clearing
supersedes it.

## Provider accounts

`providerAccounts` (TOML: `[[providerAccounts]]`) declares named provider accounts. Each has an
`id`, a `type` (`anthropic`, `openai`, `openai-compatible`, `ollama`, ...), an optional `baseUrl`,
an optional `apiKey` and optional `extraHeaders`.

```toml
[[providerAccounts]]
id      = 'local-llm'
type    = 'openai-compatible'
baseUrl = 'http://127.0.0.1:11434/v1'
apiKey  = 'env:LOCAL_LLM_KEY'

[providerAccounts.extraHeaders]
X-Tenant = 'env:LOCAL_LLM_TENANT'
```

**OpenAI options.** `openaiResponsesApi` (bool) forces the Responses API on or off for the
account; unset keeps the automatic choice per model. `openaiVerbosity` (`low`, `medium`, `high`,
`off`) sets the Responses API text verbosity; empty keeps the provider default.

**Anthropic options** (both off by default; context management is never sent to Bedrock):

```toml
[[providerAccounts]]
id                  = 'anthropic'
type                = 'anthropic'
anthropicCacheTtl1h = true          # 1 hour prompt-cache TTL instead of 5 minutes

[providerAccounts.anthropicContextManagement]
enabled            = true           # server-side clear_tool_uses context editing
triggerFraction    = 0.70           # fraction of the context window that starts clearing
keepToolUses       = 5              # most recent tool uses kept intact
clearAtLeastTokens = 0              # minimum tokens a pass must free (0 = no minimum)
excludeTools       = ['memory', 'todo_write']  # never cleared (empty = built-in list)
```

**Secret references.** `apiKey` and every `extraHeaders` value may be `env:NAME`, where `NAME`
matches `[A-Za-z_][A-Za-z0-9_]*`. The variable is read from the process environment each time the
account is used, so the file never holds the secret and a restart with a different environment
takes effect. The reference, not the resolved value, is what is saved and what the API returns.
An unset or empty variable resolves to an empty value (the account behaves as if it had no key)
and a warning naming the variable, never a value, is logged once.

**Providers from the environment.** Providers whose credentials exist only in the environment
(`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`, `OPENROUTER_API_KEY`, ...) stay available
when `providerAccounts` is present: an in-memory account with `id` equal to the provider type is
added for each type that has no account yet. A type that already has an account is never
duplicated or overridden. These added accounts are not written to the configuration file.

## Edit tools and agent harness settings

`editTools` (`auto` default, `both`, `edit`, `patch`) selects which file-editing tools are
advertised to the model; `auto` picks per model family.

Each entry under `agents` accepts these optional harness settings (JSON keys shown):

| Key | Default | Meaning |
|-----|---------|---------|
| `maxSteps` | 0 | Cap on model requests per run. 0 = unlimited for the interactive coder, 200 for non-interactive runs and other agents; negative = unlimited everywhere. On the last step the model is told to wrap up. |
| `completionCheck` | `off` | `light` adds one reminder when a run ends with unfinished todo items. |
| `runEndCompactThreshold` | 0.70 | Context usage fraction above which a finished run compacts in the background; negative disables. |
| `elapsedNoticeMinutes` | 0 (off) | Adds a wall-time `<system-update>` notice to long runs every N minutes. |
| `contextBudgetTokens` | 200000 (global) | Absolute working-context cap; compaction fires at min(`autoCompactThreshold` x window, this). 0 = no cap. Unset inherits the top-level value. |
| `toolResultClearing` | `true` (global) | Clear old large tool results from outgoing requests with a recovery placeholder. Unset inherits the top-level value. |
| `contextStrategy` | `compact` | How compaction builds the boundary. `compact`: LLM summary. `recall` (experimental): no summarizer call; a deterministic checkpoint (goal, todos, user requests, anchor index, edited files, last assistant text) plus a verbatim tail of recent messages. `hybrid`: a lean LLM summary plus the same checkpoint sections. Empty inherits the top-level `contextStrategy`. With the `session_history` tool available, summaries and checkpoints point the model at it to recover compacted details. |

## Decision model

Features that need a small, fast classifier (model auto mode, persona auto-select and the context
relevance filter) share one provider configured in the top-level `[DecisionModel]` block:

```toml
[DecisionModel]
TimeoutMs = 0             # 0 = 1500 ms (ollama) / 3000 ms (remote)

[DecisionModel.Router]
Provider  = 'ollama'      # ollama | typesafe | custom
Model     = 'tev1:0.8b'   # ollama pull tev1:0.8b (Ollama >= 0.35)
KeepAlive = '30m'
```

Older files that still carry `[ModelAutoMode.Router]` are migrated into this block on load. See
[decision-model.md](decision-model.md) for the providers, REST endpoints, privacy notes and the
relevance filter options under `[Remembrances]`.

## Data Directory and Legacy Database Migration

Pando keeps its SQLite database at `<Data.Directory>/pando.db`, which for a project
initialized by Pando is `.pando/data/pando.db`. Older versions stored it directly at
`.pando/pando.db`; that path is obsolete.

On every startup — before any database connection is opened — Pando reconciles the two
paths:

- If only the obsolete `.pando/pando.db` exists, it is **moved** to the configured data
  directory together with its SQLite sidecars (`-wal`, `-shm`, `-journal`), so no
  committed WAL transaction is lost.
- If the current database already exists, it is **authoritative**: it is never modified,
  and the obsolete files are deleted.
- If migration or cleanup fails, startup fails instead of silently creating a fresh,
  empty database. Nothing is overwritten in any case.

The migration is idempotent and a no-op for configurations that still set
`Data.Directory` to `.pando` (there the obsolete and current paths are the same file) and
for projects that never used the old path. Don't start a second Pando instance while the
first migration is running.

## Related configuration guides

- [Language servers (LSP)](lsp.md)
- [MCP server authentication](mcp-authentication.md)
- [Host command sandbox](sandbox.md)
- [Output compression filters](output-filters.md)
- [Remote diagnostics (telemetry)](telemetry.md)
- [Web UI access control](webui.md)
- [Model catalog (models.dev)](model-catalog.md)
- [Decision model](decision-model.md) and [Model auto mode](model-auto-mode.md)
- [Model auto mode](model-auto-mode.md)
- [Knowledge Base](knowledge-base.md)
