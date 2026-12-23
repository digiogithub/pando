# Pando review 03 - harness prompts, model catalog, agent loop policies

Date: 2026-12-23. Scope: `internal/llm/prompt`, `internal/llm/models`, `internal/llm/provider`, `internal/llm/agent`. Read-only review; nothing in the repo was changed, no test was run, nothing was checked against a live API.

## Summary

The prompt text itself is in good shape. The P0-P6 modernization of 2026-12-11 already removed booster words, reasoning scaffolds and forced delegation from the templates, and added family templates, the `<system-update>` channel, the loop guard and the Anthropic capability table. I found little to fix in the wording.

The remaining problems are mostly in three places:

1. **The system prompt is still rebuilt and mutated per turn.** Persona, auto-activated skills, session modes and instruction-file edits all change the top-level system prompt, which invalidates the cached message history. The `<system-update>` channel was added for exactly these cases, but the old path was left in place, so the same change now goes out twice.
2. **The model catalog gives wrong limits for current models.** Claude 5 models come only from the dynamic fetch, which ignores the window and output cap the API returns. Static entries for Claude 4.6 and Gemini carry stale limits that the dynamic fetch cannot correct.
3. **Utility agents and non-vendor providers get the wrong prompt.** Title and summarizer agents receive the full coder system prompt. Models reached through OpenRouter, xAI, Groq or an OpenAI-compatible endpoint get no provider section at all.

Each finding below says whether it is verified by reading the code or is an inference.

## How the system prompt is built (verified)

`buildSystemMessage` (`internal/llm/agent/agent.go:3670`) calls `prompt.BuildPrompt`, and `PromptBuilder.Build` (`internal/llm/prompt/builder.go`) joins the sections in this order:

1. frozen memory block, prepended (`agent.go:3749`)
2. `base/identity`, `base/tool_guidance`, `agents/<name>`, `base/workflow`, `base/conventions`
3. `base/environment` (working dir, branch, platform, date) - `builder.go:139`
4. `capabilities/remembrances`, `capabilities/orchestration`
5. provider or family template
6. `capabilities/web_search`, `code_indexing`, `lsp`
7. `context/git`, `context/project` (AGENTS.md and the rest), `context/skills`, learned skills, MCP instructions
8. persona content, non-interactive block (`agent.go:3736-3743`)

The Anthropic provider sends this as one system text block with one cache breakpoint (`provider/anthropic.go:430-437`), plus one breakpoint on the last tool and two on the last two user messages.

## Findings

### P0-1 The system prompt changes mid-session and the same change is also sent as a notice (verified)

`prepareProvider` (`agent.go:3354-3393`) rebuilds the system prompt on every turn when a skill manager, persona or session mode is present. These inputs change between turns:

| Input | Where it enters the system prompt | Also sent as `<system-update>`? |
|---|---|---|
| Auto-activated skill (`contextManager.ShouldActivate(userPrompt)`) | `agent.go:3375`, full instructions under "Active Skill Instructions" | No |
| Persona, resolved per turn | `agent.go:3490`, appended at `agent.go:3736` | Yes, `system_updates.go:286` |
| Superpowers, learning, caveman, ponytail | `sessionPolicyInstructions`, `agent.go:3413` | Yes, with the full instruction text (`system_updates.go:381-384`) |
| AGENTS.md / CLAUDE.md content | `prompt.LoadContextFilesFromConfig()` on every build, `agent.go:3717` | Yes, up to 6,000 characters (`system_updates.go:393`) |
| Git branch, date | `agent.go:3709-3710` | No |

Effect on Anthropic: a system prompt change invalidates the messages cache (source: `shared/prompt-caching.md`, "Invalidation hierarchy", in the `claude-api` skill). On a long session, one skill match or persona switch re-bills the whole history at the uncached input rate. On OpenAI the `instructions` field is the start of the prefix, so the effect is the same.

The auto-activated skill case is the worst one. Activation depends on the text of each user message, so the system prompt can change on any turn, and can change back on the next.

For modes, persona and instruction files the model also receives the content twice: once in the system prompt and once as a persisted notice. Whether the notice also fires on the first turn of a session that starts with a mode on depends on how `st.modes` is first set; I did not trace that.

Proposed change:

- Freeze the system prompt per session: build it on the first turn, keep it, and rebuild only after compaction or a model switch.
- Deliver persona, mode and auto-skill changes only through `<system-update>`. On models where `AnthropicCapabilities.SupportsMidConversationSystem` is true, map the notice to a native `{"role":"system"}` message. The changes doc lists this as not done because of the SDK version.
- Keep instruction-file content in the frozen system prompt and send later edits only as notices, which is what the notice code already does.
- Add a test that builds the prompt for two consecutive turns with different user text and asserts the bytes are equal.

### P0-2 Claude 5 models get a 128K window and a 4,096-token output cap unless models.dev fills them (verified in code; models.dev coverage not checked)

`fetchAnthropicModels` (`models/fetcher.go:99-134`) reads only `id` and `display_name`. The Models API has returned `max_input_tokens`, `max_tokens` and `capabilities` since March 2026 ([Models API reference](https://platform.claude.com/docs/api/models/list)).

The static Anthropic list (`models/anthropic.go`) stops at `claude-opus-4-6`. Every Claude 5 model is therefore a dynamic model, and its limits come from `EnrichModelFromModelsDev`. When models.dev has no entry, `fetchedModelContextWindow` returns 128,000 and `fetchedModelMaxOutputTokens` returns 4,096 (`models/registry.go:453-473`). `CanReason` also stays false, and `createAgentProvider` only sends thinking mode and effort when `model.CanReason` is true (`agent.go:3518-3522`).

Actual values, from the `claude-api` skill model table (cached 2026-11-03): Opus 5.5, Sonnet 5.5, Haiku 5.5 and Fable 5.2 all have a 1M context window and a 128K output cap.

Two smaller defects in the same function:

- The request has no `limit` parameter and does not follow `has_more`. I believe the default page size is 20, which I did not confirm; if so, older models fall off the list.
- A model released today works correctly only after models.dev adds it, and the models.dev cache TTL is 24 hours (`models/modelsdev/fetch.go:30`).

Proposed change: parse `max_input_tokens`, `max_tokens` and `capabilities.thinking` / effort into `FetchedModel`, paginate, and for a `claude-*` id that `AnthropicCapabilitiesFor` knows, set `CanReason` from the capability table when both sources are silent. Replace the 4,096 fallback with a value the continuation logic can live with (16,000 is the skill's non-streaming default).

### P1-1 Static catalog entries are stale and block correction (verified)

`RefreshProviderModels` skips any model that has a static entry (`registry.go:147-157`), so a wrong static value is permanent.

| Entry | Static value | Current value | Source |
|---|---|---|---|
| `claude-opus-4-6`, `claude-sonnet-4-6` (`anthropic.go:175-200`) | 200K context, 32K output | 1M context, 128K output | `claude-api` skill model table and "128K output tokens" pitfall |
| `claude-haiku-4-5` (`anthropic.go:154`) | no `CanReason` | supports `budget_tokens` thinking | `claude-api` skill thinking table |
| All Gemini 2.5 and 3 entries (`gemini.go`) | `DefaultMaxTokens: 8_192` | not confirmed here; 8,192 is the old 1.5-era cap | inference |
| Vertex AI (`vertexai.go`) | only `gemini-2.5-*-preview-03-25/04-17` | preview ids from early 2025 | inference |
| Azure (`azure.go`) | gpt-4.1, gpt-4o, o1, o3, o4-mini | no GPT-5 or GPT-6 entry | verified |

The Gemini cap matters more than it looks. `ResolveAgentMaxTokens` clamps the coder budget to `DefaultMaxTokens` (`config/config.go:2344`), so a Gemini coder runs with `maxOutputTokens: 8192`, and `buildThinkingConfig` gives Gemini 3 Flash a thinking budget of 8,192 (`provider/gemini.go:226-231`). A [Google AI forum answer](https://discuss.ai.google.dev/t/gemini-3-1-pro-preview-does-maxoutputtokens-include-thinking-tokens/198591) says thought tokens count against `maxOutputTokens`; that is a forum post, not official documentation, so confirm it with one call and `usageMetadata`. If it holds, thinking can consume the whole output budget.

Proposed change: drop the static Anthropic and Gemini tables down to ids only (or delete them and rely on fetch plus models.dev), or let the live fetch overwrite the numeric limits of static entries.

### P1-2 Title and summarizer agents receive the coder prompt (verified by reading `Build`; not confirmed with a runtime dump)

`Build` excludes only the context enricher from `base/workflow` and `base/conventions` (`builder.go:122-137`). Every other agent, including `title`, `summarizer`, `persona-selector` and `cli-assist`, gets:

- `base/identity` ("You are Pando, an interactive CLI agent...")
- `base/workflow`, `base/conventions`, `base/environment`
- remembrances and orchestration sections whenever an MCP server is named like them (`capabilities.go:36-44` checks server names, not the agent's tools), even though these agents have no tools
- the provider family template (for GPT-6, "Persist until the task the user asked for is done")
- all project context files

For this repository the context files alone are about 1,600 tokens on every title request.

The summarizer is also given two formats. `agents/summarizer.md.tpl` asks for four loose bullets, and the user message carries `SummarizerPrompt` with a different numbered four-section structure (`prompt/summarizer.go`, used at `agent.go:3145-3157`).

Proposed change: give utility agents a minimal build path: agent template only, no workflow, conventions, capabilities, provider template or context files. Delete `agents/summarizer.md.tpl` body down to one line, since the real instruction is in the user message.

### P1-3 No provider section for OpenRouter, xAI, Groq, Ollama-hosted or OpenAI-compatible models (verified)

`templateVendor` (`model_family.go:100-128`) returns a vendor only for anthropic, bedrock, openai, azure, gemini, vertexai and copilot. For any other provider `selectProvider` returns `providers/<name>`, which exists only for `ollama`.

So `openrouter` + `anthropic/claude-opus-5-5` gets no Claude template, `openrouter` + `openai/gpt-6.3` gets no GPT template, and DeepSeek, Qwen, GLM, Kimi, Grok and Mistral models get the base sections only. These open-weight and third-party models are the ones that most need explicit persistence and tool-format guidance.

Proposed change:

- In `templateVendor`, for `openrouter`, `openai-compatible`, `groq`, `xai`, `llamacpp` and `local`, classify by model id substring (`claude` -> anthropic, `gpt-`/o-series -> openai, `gemini` -> gemini).
- Add one `providers/generic.md.tpl` for everything else. Suggested text:

  > Keep working until the request is fully handled; do not stop to describe a plan you could carry out. Use the tools to read files and check facts instead of guessing. Call a tool only through the tool-call interface, never by writing the call as text. Make independent calls in the same step. When you finish, state what changed and what you did not verify.

- The current `providers/ollama.md.tpl` restates the identity ("You are Pando, a CLI coding assistant") and repeats rules already in `base/workflow` and `base/conventions`; replace it with the generic template.

### P1-4 OpenAI and Gemini reasoning controls lag the current models (code verified; model facts from web search, medium confidence)

- `openaiReasoningEfforts` (`models/reasoning.go:136-156`) has rules for `gpt-5*` only. A `gpt-6*` id falls through to low/medium/high. Search results for the OpenAI model guides report that GPT-6.1 Sol and Terra accept low, medium, high, xhigh and max, and Terra also none ([OpenAI prompt guidance](https://developers.openai.com/api/docs/guides/prompt-guidance)); the levels for GPT-6.3 Astra, released 2026-12-11 ([Fortune](https://fortune.com/2026/12/11/openai-launches-new-frontier-model-gpt-6-3-ceo-sam-altman-says-it-is-not/)), were not in the results.
- `clampReasoningEffort` (`provider/openai.go:674-684`) rewrites `max` to `medium` with a warning, so even a models.dev-supplied level list cannot pass it through.
- `buildThinkingConfig` (`provider/gemini.go:216-240`) ignores the configured effort: Gemini 3 Pro is fixed at `ThinkingLevelHigh`, Gemini 3 Flash gets `ThinkingBudget: 8192`. Google's guide says Gemini 3 uses `thinking_level` and that a budget on Gemini 3 "may result in unexpected performance" ([Gemini 3 developer guide](https://ai.google.dev/gemini-api/docs/gemini-3), [Vercel summary](https://vercel.com/docs/ai-gateway/capabilities/reasoning/google)).
- `createAgentProvider` builds effort options only for OpenAI, Copilot, Local and Anthropic (`agent.go:3518-3522`). OpenRouter, xAI, Groq, Gemini and OpenAI-compatible reasoning models never receive the user's effort setting, although `ReasoningEffortsFor` advertises levels for OpenRouter and Groq.

Proposed change: add a `gpt-6` effort rule, accept `max` in the clamp, map Pando effort to Gemini `thinking_level` for all Gemini 3 models, and route effort to the other OpenAI-style providers.

### P1-5 Default effort is `medium` for every model (verified in code; recommendation from Anthropic guidance)

`DefaultReasoningEffort` (`models/reasoning.go:60-71`) prefers `medium`. Anthropic's guidance differs by model (source: `claude-api` skill, effort sections of `shared/model-migration.md`):

| Model | API default | Recommended start for agentic coding |
|---|---|---|
| Opus 5.5 | medium | medium |
| Sonnet 5.5 | high | medium |
| Haiku 5.5 | medium | medium |
| Fable 5.2 | high | high; gains above it are uneven |
| Opus 4.7 / 4.8, Sonnet 5, Fable 5 | high | xhigh |

So `medium` is right for the three 5.5 models and one level low for Fable 5.2 and two low for the 4.7/4.8 generation. The same guidance says the model stops early more often at low and medium, which is the case the "finish the whole task" text in P2-1 addresses.

Proposed change: a per-family default table next to `AnthropicCapabilitiesFor`. Changing a default needs an eval run; the changes doc already lists the effort sweep as left to the owner.

Effort also interacts with caching: a top-level `effort` change invalidates the messages cache. A per-session effort override changed mid-session has that cost. The per-message form avoids it on Claude 5 models (beta `mid-conversation-output-config-2026-07-01`).

### P2-1 Prompt wording: what is left

The templates are clean. Remaining items, all verified by reading:

| Location | Issue | Proposed change |
|---|---|---|
| `agent.go:180-189` `nonInteractiveInstructions` | "Rules you MUST follow", "NEVER pause", "NO user present", "do NOT proceed" - the only booster-word block left on the main path | "Nobody is present to answer questions in this run. Make reasonable assumptions and state them in the output. If the task needs a destructive action the prompt did not ask for (deleting data, wiping storage, dropping a database), do not do it; explain why and stop. Finish with a short summary of what was done." |
| `providers/anthropic/claude-5.md.tpl` | "Effort is set by an API parameter, not by instructions here" tells the model about harness internals it cannot act on | Delete the sentence |
| `providers/anthropic/claude-5.md.tpl` | No guidance for early stopping at low and medium effort | Add Anthropic's `# Finishing work` text from the Fable 5.2 migration guide, only when the effort is low or medium, and only after an eval shows early stops |
| `agents/planner.md.tpl` | "You can READ files and SEARCH... but you CANNOT modify" | Lower-case; the constraint is already repeated under "Constraints" |
| `context/skills.md.tpl` + `prompt.go:100,135` | Renders "# Available Skills" then "## Available Skills", and two different instructions ("read the skill's full instructions" and "load ... with the `skill` tool") | Keep the `skill` tool sentence, remove the template's sentence and the duplicate heading |
| `capabilities/orchestration.md.tpl:10-13` | Example models `copilot.gpt-5.4`, `anthropic.claude-sonnet-4-5`, `google.gemini-2.5-pro`, `gemini-2.0-flash`, `mistral-large`; the model tends to copy examples into `spawn_agent` | Remove the examples column, or fill it from the configured models at build time |
| `capabilities/remembrances.md.tpl` and `code_indexing.md.tpl` | Both list the same code tools; both name `code_find_references` | Keep the code tools only in `code_indexing` |
| `capabilities.go:46` | `fetch` counts as web search, so the "Web Search" section renders with no search tool listed | Remove `fetch` from the keyword list |
| `capabilities.go:57` | `kb_` substring match turns on remembrances for any tool containing `kb_` | Match by prefix |
| `base/tool_guidance.md.tpl` | "Do not chain commands with `echo` separators" is a workaround for one old failure | Test removing it |
| `prompt/coder.go`, `task.go`, `title.go` | Legacy prompts, reached only when config is nil or the template build fails. `task.go` still has "IMPORTANT", "MUST", "One word answers are best" | Make the fallback render the embedded templates and delete the constants |
| `builder.go:212` "Learned Optimization Rules" | Learned skills are appended as bare bullets with no reason or scope | Out of this area; flagging for the self-improvement review |

Guidance that is present and I would keep: parallel tool calls in every family template, optional delegation with its cost stated, one completion check at the end, the `<system-update>` and `<background-result>` explanation in `base/identity`.

Guidance that is missing:

- **Context awareness.** Nothing tells the model that compaction is automatic and that `session_history` and `cache_read` recover detail afterwards, beyond two tool notes. One sentence in `base/workflow` would do: "Long sessions are compacted automatically; you do not need to wrap up early, and exact details from before a compaction can be recovered with `session_history`."
- **Reader of the final answer.** Anthropic's Fable 5.2 guidance suggests a "low-context reader" paragraph for final reports. The GPT-6 template has an equivalent; the Claude 5 template has one clause.
- **Code ownership.** Anthropic reports that without an ownership statement the model adds to existing structure instead of improving it, and that the ownership sentence increases unrequested changes. Pando's `base/workflow` says "keep changes targeted", which is the conservative choice. No change proposed; noting it as a deliberate setting.

### P2-2 Family detection for new ids (verified by reading the rules)

Correct: `claude-opus-5-5`, `claude-sonnet-5-5`, `claude-haiku-5-5`, `claude-fable-5-2`, `claude-mythos-5-2`, Bedrock `us.anthropic.claude-*`, Vertex `claude-opus-4-5@...`, Copilot `claude-opus-5.5`, `gpt-6.3-astra`, `gpt-5.4`, `o3`, `gemini-3.1-pro-preview`.

Gaps:

- `claude-haiku-4-5` and `claude-3-7` share the "Claude 4" template, which is fine, but any future `claude-<name>-6` falls to the Claude 3 template because the last Anthropic rule is the catch-all. Make the newest family the catch-all for unknown `claude-*` ids.
- `codex-*` ids with no `gpt-` prefix on the OpenAI provider get the generic OpenAI template.
- Gemini 4 or later would fall to the Gemini 2 template for the same catch-all reason.
- `highTierVisionRE` (`models/models.go:58`) matches Opus 4.8, Sonnet 5, Fable 5 and Mythos 5 but not Opus 5 or Opus 5.5.
- `providers/gemini.md.tpl` and `gemini/gemini-3.md.tpl` are the same text.

`AnthropicCapabilitiesFor` matches the `claude-api` skill thinking table for every current model I compared (Fable 5/5.1/5.2, Opus 5/5.5, Sonnet 5/5.5, Haiku 5.5, Opus 4.6-4.8). One gap: Sonnet 5.5 accepts `thinking: {type: "between_tools"}` as its only way to turn thinking off, and the plan has no path for it, so a user who sets thinking to disabled on Sonnet 5.5 gets adaptive thinking anyway.

### P2-3 Cache layout details (verified)

- The memory block is prepended to the system prompt (`agent.go:3749-3752`). It is frozen per session, so it does not break the cache within a session, but it is the first bytes of the system block and differs between sessions. Moving it to the end of the system prompt costs nothing.
- `base/environment` sits in the middle of the static text. Branch and date change rarely, so the cost is small; moving the section to the end makes the static prefix byte-identical across projects and days.
- The system prompt is one block. Splitting it into a static block and a per-project block with a breakpoint between them would need a fifth breakpoint; the current four are tools, system and two tail messages. Not worth it on its own.
- Model auto mode switches models between turns. Caches are model-scoped, so each switch re-reads the history uncached. This is a property of the feature; the router should count it.
- Tool results of more than 20 non-parallel content positions in one turn can fall outside the breakpoint lookback window. The two tail breakpoints make this unlikely; I did not measure it.
- Anthropic's minimum cacheable prefix is 512 tokens on Claude 5 models and 4,096 on Opus 4.5/4.6 and Haiku 4.5. With tool discovery on, a small tool set plus the base prompt may sit under 4,096 on those older models and not cache at all. Not measured.

### P2-4 Agent loop policies (verified)

The loop guard, step cap, completion check and last-step notice are sound and I would keep them. Small points:

- `isPollingTool` (`loop_guard.go`) treats any tool whose name contains "status" or "wait" as polling, which includes `git_status`-style MCP tools; the threshold for those becomes 10.
- `doomLoopNotice` always says the call was made 3 times, even when the polling threshold of 10 applied.
- `lastStepNotice` and `completionCheckNotice` are plain and specific. No change.
- Server-side refusal fallbacks are not used (`provider/anthropic.go:385`). Anthropic recommends `fallbacks: "default"` for Fable 5.2, Opus 5.5 and Sonnet 5.5. This is the owner's choice and is documented as such in the code.
- `context-1m-2025-08-07`, `prompt-caching-scope-2026-01-05` and `redact-thinking-2026-02-12` are sent on every request (`provider/anthropic.go:169-181`). I could not confirm the last two against documentation. The 1M window needs no beta on Claude 4.6 and later.

## Token cost per turn (estimate, not measured)

Method: file sizes at about 4 characters per token. No tokenizer was run, and Claude models from Opus 4.7 on use a tokenizer that produces up to 1.35 times as many tokens.

| Part | Size | About |
|---|---|---|
| Base prompt, coder, no capabilities (golden files) | 3.4-5.2 KB | 850-1,300 tokens |
| With remembrances, orchestration, web search, code indexing, LSP | about 8.3 KB | 2,100 tokens |
| Project context files (this repository's CLAUDE.md) | about 6.5 KB | 1,600 tokens |
| One session mode (superpowers, caveman or ponytail) | 7-8 KB source each, about 2 KB rendered | 500-2,000 tokens |
| Skills metadata, memory block, MCP instructions | varies | not measured |
| Tool descriptions (42 description constants in `internal/llm/tools`) | 42 KB plus schemas | 10,000+ tokens if every tool is advertised |

The system prompt is small. The tool list is where the tokens are, and it is in another reviewer's area. What matters for cost in this area is not prompt length but whether the prefix stays cached (P0-1).

## Ranked list

| Rank | Finding | Location |
|---|---|---|
| P0 | System prompt mutated per turn; duplicate notices | `agent.go:3354-3393`, `3413`, `3717`, `3736`; `system_updates.go:286`, `356` |
| P0 | Claude 5 limits and reasoning flag depend on models.dev | `models/fetcher.go:99-134`, `registry.go:453-473` |
| P1 | Stale static limits that cannot be corrected | `models/anthropic.go:154-200`, `gemini.go`, `vertexai.go`, `azure.go`, `registry.go:147-157` |
| P1 | Utility agents get the coder prompt | `prompt/builder.go:122-137`, `capabilities.go:36-44` |
| P1 | No provider section for aggregators and open-weight models | `prompt/model_family.go:100-128`, `builder.go` `selectProvider` |
| P1 | GPT-6 and Gemini 3 reasoning controls | `models/reasoning.go:136-156`, `provider/openai.go:674`, `provider/gemini.go:216-240`, `agent.go:3518` |
| P1 | One default effort for all models | `models/reasoning.go:60-71` |
| P2 | Wording leftovers | table in P2-1 |
| P2 | Family catch-alls, vision regex, Sonnet 5.5 `between_tools` | `model_family.go:72-91`, `models/models.go:58`, `provider/anthropic_request.go:81` |
| P2 | Memory block and environment position | `agent.go:3749`, `builder.go:139` |

## What I did not check

- No request was captured, so the cache findings come from reading the code path, not from `cache_read_input_tokens`.
- models.dev was not queried, so I do not know which Claude 5 ids it covers today.
- Model facts for xAI, DeepSeek, Qwen, GLM, Kimi and Mistral come from aggregator pages that disagree with each other (Grok 4.7, DeepSeek-V4-Pro, Qwen3.7/3.8-Max, GLM-5.3, Kimi K3.1 Pro, Mistral Large 4). I used them only to confirm that none of these has a template in Pando, not for any limit or parameter.
- Tool descriptions, the skills system and compaction were outside this area.

## Sources

- Anthropic: `claude-api` skill bundled with Claude Code (model table cached 2026-11-03; `shared/model-migration.md`, `shared/prompt-caching.md`), and the [Models API reference](https://platform.claude.com/docs/api/models/list).
- OpenAI: [prompt guidance](https://developers.openai.com/api/docs/guides/prompt-guidance), [GPT-5.3-Codex guide](https://developers.openai.com/api/docs/guides/latest-model/gpt-5.3-codex), [Fortune on GPT-6.3 Astra](https://fortune.com/2026/12/11/openai-launches-new-frontier-model-gpt-6-3-ceo-sam-altman-says-it-is-not/).
- Google: [Gemini 3 developer guide](https://ai.google.dev/gemini-api/docs/gemini-3), [Vertex thinking docs](https://docs.cloud.google.com/vertex-ai/generative-ai/docs/thinking), [forum post on maxOutputTokens](https://discuss.ai.google.dev/t/gemini-3-1-pro-preview-does-maxoutputtokens-include-thinking-tokens/198591).
- Pando: `.kb/pando/changes/harness-modernization-p0-p6.md`, `.kb/pando/analysis/harness-prompts-opencode-vscode-2026-12.md`.
