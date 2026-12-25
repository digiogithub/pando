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
| `PANDO_DISABLE_AGENTD` | Set to `1` to disable native agentd messaging: the tools (`send_message`, `list_agents`, `read_inbox`, `reply_message`, `agentd_ask`, `agentd_tasks_set`, `agentd_task_update`), in-process delivery and peer registration (see [agentd.md](agentd.md)). Config: `agentd.enabled` (default `true`) |
| `PANDO_DISABLE_SESSION_CRON` | Set to `1` to disable session-scoped cron (`cron_create`, `/loop`; see [session-cron.md](session-cron.md)). Config: `sessionCron.enabled` (default `true`) |
| `PANDO_PARALLEL_TOOL_CALLS` | Set to `0`/`false`/`off` to run every tool call of a turn one at a time. By default, consecutive read-only calls that never prompt (`view`, `ls`, `glob`, `grep`, `cache_read`, `session_history`, `diagnostics`, `skill`, `tool_search`, KB/memory/code search tools) run concurrently, up to 8 at once; writes, `bash`, permission-gated tools (`fetch`, web searches, Context7, Sourcegraph), subagents and all MCP tools run alone as barriers. Results keep the call order. |

Native agentd messaging (`agentd.enabled`, default `true`) only takes effect when Pando
is an agentd peer: started by agentd (`AGENTD_TOKEN` in the environment) or, with agentd
0.27.0 or later (feature `external`), registered by an interactive Pando started by hand
as `pando@<project>` (`agentd.registerExternal`, default `true`). A peer receives its
messages in-process: each one starts a turn in the instance's chat session when the agent
is idle. With `agentd.enabled = false` no agentd tool is registered and the daemon is
never dialed. See [agentd.md](agentd.md).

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

## Built-in agents

`agents` holds one entry per built-in agent: `coder`, `summarizer`, `task`, `title`,
`cli-assist`, `persona-selector`, `context-enricher` and `fetch`. Any other key is dropped on
load. An agent without a `model` inherits the coder model, except `fetch`.

`fetch` answers the `prompt` parameter of the `fetch` tool: the page (main content, capped at
100k characters) is sent to this model with a minimal prompt and only its answer is returned.
Without a model of its own it follows the `summarizer` model, so set it only to use a
different (usually smaller or cheaper) model for reading web pages:

```toml
[agents.fetch]
model = "anthropic.claude-haiku-4-5-20251001"
```

It is listed with the other agents in the TUI and Web UI settings.

## Nested project instructions

The root project instruction file (`AGENTS.md` > `PANDO.md` > `CLAUDE.md`, plus the other
`contextPaths`) is part of the system prompt. Instruction files in subdirectories are loaded
on demand, Codex style: the first time in a session the agent views, edits, writes or patches
a file, every instruction file in the directories between that file and the project root
(the root itself excluded) is appended once to that tool result as a `<system-reminder>`
note, ordered from the outermost directory to the nearest one; the nearest file wins on
conflicts. Per directory the same rule as the root applies (the first of `AGENTS.md`,
`PANDO.md`, `CLAUDE.md`), plus any bare file names listed in `contextPaths` such as
`CLAUDE.local.md`. Search tools (`glob`, `grep`, ...) do not trigger it.

- Each file is shown at most once per session (again after a compaction) and capped at 8 KB;
  a longer file is truncated with a note and a warning is logged.
- The system prompt never changes, so the provider prompt cache stays valid.
- `nestedContextFiles` (top level, default `true`): set to `false` to disable.

```json
{ "nestedContextFiles": false }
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

## Session search embedding model (`sessionSearch`)

`session_history` ranks hybrid (lexical + vectors) when remembrances is enabled, using
the remembrances document embedder (`nomic-embed-text` by default, English-only). To use
another model for session search only, for example a multilingual one so a Spanish query
finds an English message:

```json
{ "sessionSearch": { "embeddingModel": "bge-m3" } }
```

`embeddingProvider`, `embeddingBaseURL` and `embeddingAPIKey` default to the remembrances
document settings; `semantic: false` makes session search lexical only. Also exposed as
`session_search_embedding_model` in `GET/PUT /api/v1/settings`. Applies on restart;
sessions are re-embedded lazily on their next search and vectors of different models are
never mixed. Size, speed and scorecards: [session-history.md](session-history.md).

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

## Web search (`web_search`)

Pando exposes one web search tool, `web_search`. Brave, Exa and Perplexity are
its engines; each is configured with the existing `internalTools` keys
(`braveSearchEnabled`/`braveApiKey`, `exaSearchEnabled`/`exaApiKey`,
`perplexitySearchEnabled`/`perplexityApiKey`, or the `BRAVE_API_KEY`,
`EXA_API_KEY`, `PERPLEXITY_API_KEY` environment variables). The tool is
registered when at least one engine is enabled and has a key.

Parameters: `query` (required), `max_results` (default 8, max 20), `recency`
(`day`/`week`/`month`/`year`), `domains` (restrict to these sites), `mode`
(`links`/`answer`, only shown when Perplexity is configured) and `engine`
(`auto` plus the configured engines, only shown when two or more are configured).

Routing (`engine: auto`):

- `mode: answer` → Perplexity (synthesized answer + citations), else links.
- links → Brave, then Exa, then Perplexity.
- An explicit `engine` is tried first; the others stay as fallbacks.
- When an engine fails, the next configured one is tried and the result says so.

Output is compact: numbered results with title, URL, date and a snippet of at
most 300 characters (Exa highlights are requested at 1,000 characters). Every
call asks for permission (`web_search`), as the old per-engine tools did.

The old tool names `brave_search`, `exa_search` and `perplexity_search`
(Pando <= v1.15) are aliases of `web_search`: old sessions and models that still
call them keep working, and such a call prefers the engine its name refers to
(`perplexity_search` keeps answer mode). Their legacy parameters (`count`,
`num_results`, `freshness`, `search_recency_filter`) are accepted.

## Provider-native web tools (`nativeServerTools`)

Off by default. When on, the model provider runs web search / web fetch on its
own servers and returns the results in the same response; Pando never executes
these calls. Set it at the top level or per agent
(`agents.<name>.nativeServerTools`, which replaces the top-level block):

```json
"nativeServerTools": {
  "webSearch": true,
  "webFetch": true,
  "maxUses": 5,
  "allowedDomains": ["go.dev", "pkg.go.dev"],
  "blockedDomains": []
}
```

| Provider | Tools sent | Notes |
|---|---|---|
| Anthropic (Claude 4.6+ / 5.x) | `web_search_20260318`, `web_fetch_20260318` with `allowed_callers: ["direct"]` | Direct calls (no dynamic-filtering container, ZDR-eligible). |
| Anthropic (Claude 4.0-4.5) | `web_search_20250305`, `web_fetch_20250910` | Basic versions. |
| Anthropic on Bedrock, Claude 3.x, unknown models | none | Not supported. |
| OpenAI Responses API | `{"type":"web_search"}` (+ `filters`, top-level `max_tool_calls`) | Chat Completions has no equivalent: skipped. No web fetch. |

- `allowedDomains` and `blockedDomains` are mutually exclusive in the APIs; when
  both are set only `allowedDomains` is sent.
- Anthropic `web_fetch` only fetches URLs already present in the conversation
  and refuses private addresses; Pando's own `fetch` tool stays available.
- With native web search on for an Anthropic model, Pando's own `web_search`
  tool is not advertised to that agent (one search tool avoids arbitrary picks
  and double cost; native search ranks better and returns citations). It remains
  callable by name.
- Server calls appear in the session as tool calls with a short result summary.
  Turns containing them are stored verbatim (search results carry
  `encrypted_content`, citations carry `encrypted_index`) and replayed unchanged.
- Cost: Anthropic web search is $10 per 1,000 searches on top of tokens (added to
  the session cost); web fetch has no extra charge. Counts come from
  `usage.server_tool_use`.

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

## Browser tools

The `browser_*` tools (`[InternalTools] BrowserEnabled`) drive a Chromium-family browser over
the DevTools protocol.

| Key | Default | Meaning |
|-----|---------|---------|
| `BrowserUserDataDir` | `''` | Empty: an isolated, persistent Pando profile at `~/.config/pando/browser-profile/<browser>` (`$XDG_CONFIG_HOME` honoured). It is never deleted when a session closes, so logins made inside it survive. A directory of your own browser profile (for example `~/.config/google-chrome`) is ignored, with a warning in the log, unless `BrowserUseSystemProfile` is on. |
| `BrowserUseSystemProfile` | `false` | `true` drives your real browser profile (its cookies, logins and extensions): the one in `BrowserUserDataDir`, or the detected one when that is empty. |

When a second Pando session needs the browser while the persistent profile is in use, or the
profile is locked by a browser running outside Pando, that session gets a throw-away profile that
is deleted when it closes.

Permissions: `browser_navigate` asks once per new origin in a session ("allow for session" covers
that origin), and `browser_evaluate` asks for every script unless allowed for the session. Clicks,
typing and scrolling on pages opened with permission do not ask again.

Other limits: tool calls stop on Esc or the call timeout (`BrowserTimeout`); `browser_screenshot`
captures the viewport unless `full_page` is set, and full-page captures are clipped to 1920x4096
CSS px; console and network logs keep the newest 500 entries each and report how many were dropped.

Migration: earlier versions auto-detected your real profile, and the settings screens wrote it
into `BrowserUserDataDir`. That value is now ignored. To keep using your real profile, set
`BrowserUseSystemProfile = true`. Close that browser first: Chromium refuses a profile that another
browser process holds, and Pando then falls back to a throw-away profile.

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
