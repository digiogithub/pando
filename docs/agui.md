# AG-UI (CopilotKit and other Generative-UI frontends)

Pando speaks the [AG-UI protocol](https://docs.ag-ui.com), the wire contract CopilotKit and
similar React frontends use to drive an agent backend. It is served by an **isolated side-car
adapter**: its own agent instances, its own permission service and its own auth/CORS policy,
so enabling it changes nothing for the TUI, Web UI or ACP editors.

It is **off by default** — it exposes a code-executing agent to a browser origin.

```bash
# Dedicated process: AG-UI and nothing else (recommended for anything a browser reaches)
pando agui-serve --port 8090 --allow-origin http://localhost:3000

# Or alongside the Web UI, on its own port
pando serve --agui-port 8090
```

`agui-serve` prints the bearer token on startup; point CopilotKit's `HttpAgent` at
`https://localhost:8090/api/v1/agui/coder` with an `Authorization: Bearer …` header.
`GET /api/v1/agui/info` reports the exposed agents, their model and which protocol
capabilities (frontend tools, human-in-the-loop, shared state, interrupts) are available.

```toml
[AGUI]
Enabled        = true
Port           = 8090             # 0 mounts it on the main API server instead
Host           = 'localhost'      # binding this elsewhere exposes the agent to the network
Agents         = ['coder']
AllowedOrigins = ['http://localhost:3000']   # empty = no browser may connect
RequireToken   = true             # false only applies to requests from this machine
FrontendTools  = true             # proxy the client's useCopilotAction tools to the agent
HumanInTheLoop = true             # approvals and questions are asked in the browser
AutoApprove    = false            # adapter-local only; never touches the desktop surfaces
```

With `RequireToken = false`, requests from the same machine need no token and all others still do, including those from
a container or to this machine's network address. `serve` and `app` create a new token at every start, so for clients
elsewhere use `pando agui-serve` with a fixed one (`--token-file` or `PANDO_AGUI_TOKEN`), or `--no-token` if the network
is trusted. A reverse proxy or a tunnel on the same machine counts as the same machine: keep the token on with one.

## Profiles

`[AGUI.Profiles.<name>]` declares a named assistant served at `{path}/<name>`, so one
`agui-serve` process can host several distinct assistants. The profile name must not
collide with a built-in agent name, and unknown keys are rejected.

| Key | Meaning |
|---|---|
| `Base` | Required. Built-in agent the profile inherits model and token settings from. |
| `Model` | Overrides the Base agent's model (`auto` selects the model auto mode router). |
| `Persona` | Persona injected into the system prompt. Falls back to `[AGUI] Persona`. |
| `SystemPrompt` | **Replaces** the Base agent's built-in system prompt and the project context file injection (`AGENTS.md`, `CLAUDE.md`, ...). Falls back to `[AGUI] SystemPrompt`; empty keeps the built-in prompt. Max 32 KiB. |
| `Prompt` | Extra text appended after the persona. |
| `Tools` / `DenyTools` | Glob allow- and deny-lists over tool names. |
| `Mesnada` | Expose `mesnada_*` delegation tools. |

Use `SystemPrompt` when the profile is not a coding assistant: the built-in prompt tells
the model it is a software-engineering CLI. The persona, `Prompt` and skills sections are
still added after it; the template sections the builder normally renders (workflow,
conventions, environment, git and capability sections) are not.

```toml
[AGUI.Profiles.backlog-assistant]
Base         = 'coder'
SystemPrompt = 'You are the backlog assistant of this product. Answer from the data you are given.'
Persona      = 'terse'
DenyTools    = ['bash', 'write', 'edit']
```

Thread ids sent by the client are bound to Pando sessions in the adapter's own
`agui_threads` table, so a reload — or a restart — continues the same conversation.

The run publishes a shared-state document (`STATE_SNAPSHOT` + RFC-6902 `STATE_DELTA`)
carrying the model, live token budget, todos, files touched and the **mesnada sub-agents**
the thread delegated — so a page renders a fan-out as cards with `useCoAgent`, instead of
parsing chat text.

**TypeScript client.** `@pando-ai/sdk` exposes it as a separate subpath, so nothing is
pulled in unless you import it; `@ag-ui/client` and `@copilotkit/runtime` are optional
peers of that subpath only.

```typescript
// Streaming, no CopilotKit involved
import { PandoAguiClient } from '@pando-ai/sdk/agui';

const client = new PandoAguiClient({ baseUrl: 'http://localhost:8090', token });
for await (const event of client.run({ prompt: 'Summarise the repo' })) {
  if (event.type === 'TEXT_MESSAGE_CONTENT') process.stdout.write(event.delta);
}
```

```typescript
// app/api/copilotkit/route.ts — reads /info and registers every agent Pando advertises
import { registerPandoCopilotKit } from '@pando-ai/sdk/agui';

export const { POST, GET, OPTIONS } = await registerPandoCopilotKit({
  baseUrl: process.env.PANDO_URL!,
  token: process.env.PANDO_TOKEN,
});
```

A runnable Next.js app — chat, state dashboard, a frontend tool and in-page approvals —
lives in [`examples/copilotkit/`](../examples/copilotkit/).
