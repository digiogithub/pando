{{/* Claude 4.x / 3.7 — reasoning-capable models */}}
# Provider Guidelines — Claude 4
- Run independent tool calls in parallel; chain them only when one result feeds the next.
- Prefer targeted edits over rewriting whole files, and handle edge cases you can foresee.
- Match the comment density of the surrounding code.
- Finish with a concise answer that leads with the outcome. When the diff says it all, one line is enough.
