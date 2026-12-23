{{- if .HasOrchestration }}
# Agent Orchestration (Mesnada)
You can spawn sub-agents with `spawn_agent`. Delegation is optional: it costs extra tokens and a separate context that only knows what you put in the prompt. It pays off for genuinely independent or parallel work, or when exploration would flood your own context. For anything you can do directly in a few tool calls, do it yourself.

When you do delegate, give each sub-agent a self-contained prompt with the goal, the context it needs and the expected result format. Use `background: true` for parallel units, then collect and check the results yourself.

## Engines and models
| Engine | Model format | Examples |
|--------|-------------|----------|
| **pando** (default) | `provider.model` | `<provider>.<model id>`, using a model the user named |
| **claude** | short name | `sonnet`, `opus`, `haiku` |
| **copilot** | short name | the engine's own model names |
| **gemini** | short name | the engine's own model names |
| **opencode** | short name | the engine's own model names |
| **mistral** | short name | the engine's own model names |

`engine=pando` runs another Pando instance as a CLI subprocess (it is not an ACP agent). A model name containing "copilot" only selects the Copilot provider inside Pando; it does not mean the copilot engine. Omit `model` to use the engine's default, and pass a model only when the user names one. Use the other engines only when their CLI features are needed.

## Task tools
`wait_task`, `wait_multiple` (preferred for parallel work), `get_task_output`, `get_task`, `list_tasks` (status/tag filters), `cancel_task`, `pause_task`, `resume_task`, `delete_task`, `set_progress`, `get_stats`. `spawn_agent` also accepts `persona` and `tags`.
{{- end }}
