# A project config is ignored where it could do harm until the user trusts it

**Not public.** Keep local until the fix and its advisory are published together.

## Problem
`.pando.toml` / `.pando.json` comes with the folder. Opening a folder started its stdio MCP servers, Lua script,
autostart LSP servers and cron jobs without a question, and a provider account with `apiKey = "env:NAME"` and its own
URL received that variable. `Permissions.AutoApproveTools` and `Goal.AutoApprove` also won over the user's `false`.
`.pando.json` and a config in a parent folder did the same. Without any config file, a pending task in
`.pando/mesnada/tasks.json` with an engine template in `.pando/mesnada/engines/` ran its command, when the user's own
config enables Mesnada with project-relative paths (what our template writes).
Seen with the published v1.30.3 for Linux and a build of 53a67dfddf36, without network and with false keys: config file
in serve, terminal, `-p` and ACP (LSP not in ACP, cron job only seen in serve); `.pando.json` and parent folder in serve;
tasks and engines in serve, terminal and ACP. `.mcp.json` alone is not read.

A link in the state folder was followed when writing: `.pando/snapshots/index.json.tmp` linked to a user file had it
overwritten at start with the default configuration, and `.pando/mesnada/tasks.json.tmp` wrote text of the attacker.
With `.pando` itself as a link, Pando filled the folder it led to. A link made while Pando was running worked too.
Seen in v1.30.3 and in 53a67dfddf36.

A finished task in `tasks.json` could name any file as its log: purging the task removed it, and the log views and
dependent tasks read it. Resume and retry, which the model can call, ran such a task as the user's own. Seen with a test on the code of 53a67dfddf36.

## Change
- `internal/config/project_links.go`: a link that leaves the project (to a file or a folder, the state folder itself,
  the config file, also when the target does not exist yet) stops the load until the user trusts it with `pando trust`.
  The target is shown and is part of the hash. `.git` counts as outside. A folder that cannot be read is an error. This
  runs before the first write. The links in the home folder belong to the user.
- `internal/safefile`: state files are written through a temporary file with a random name, and files that grow or lock
  are opened without following a link. This covers links made while Pando runs.
- `internal/config/project_trust.go`: an untrusted project may only set the sections in `openProjectSettings`; unknown
  sections are restricted. It may always tighten (`AutoApproveTools = false`, MCP server permissions, sandbox).
- Trust is a hash of the restricted settings and of the project files they name, in
  `<user config dir>/trusted-projects.json`. A change made outside Pando ends it; saving from Pando keeps it and never
  trusts what was waiting. Code that a trusted script loads in turn is not covered.
- `Agents` needs trust as a whole: it can turn on web access on the provider side and remove the step limit.
- Custom engine templates, `.pando/templates` and `.pando/prompts/variants` need the same trust.
- `internal/mesnada/store/sign.go`: tasks are signed with `<user config dir>/tasks.key`. One without a valid signature is
  only a line in the list: no log file, program, arguments, output or result, and resume and retry refuse it. Tasks made
  before the upgrade are in that state; the file keeps them, output included.
- Projects registered before the upgrade are trusted once, as they are at that moment (config file only, not engines, prompts or links); the first start says which.
- `pando trust [--yes|--revoke|--list]`, a question when the terminal UI opens, a notice on stderr elsewhere, and
  `PANDO_TRUST_PROJECT=1` for automation. Every setting left out is shown, escaped, with literal secrets hidden.
- Managed (locked) values win over a trusted project; there is a test.

## Checked
The attack was repeated with the fix in every mode: nothing ran and no key left. After trusting, the config works as
before, and a task that came with the folder still does not start.

## Open
Notice and button in the web and desktop UI.

## Read, not blocked
The project database holds no granted permission and starts nothing, but it can bring false conversations and memory.
`.pando/filters.toml` can hide command output. A file named inside a longer command (`bash -c ./x.sh`) is not in the hash.
With Pando already running, a new link in the place of a folder, or of a file that SQLite opens, is followed. On Windows
a link made between the check and the opening of a log or lock file is followed. Folders the user's own config names
elsewhere in the project (`KBPath`, a store outside the state folder) are not checked.
Skills with an executable are code that nothing calls.
