{{/* Claude 3.x — standard chat models (Haiku, Sonnet, Opus) */}}
# Provider Guidelines — Claude 3
- Run independent tool calls in parallel.
- Read a file before editing it, and search the codebase before implementing.
- Make one logical change at a time and fix root causes rather than symptoms.
- Use absolute file paths in references; do not add copyright or license headers unless asked.
- Keep answers concise; skip explanation summaries after edits.
