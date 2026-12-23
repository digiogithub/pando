{{- if .HasWebSearch }}
# Web Search
Use `web_search` for information outside the repository: API docs, error messages, security advisories, version compatibility. Prefer local code search for anything in the codebase, and official sources over blog posts. Use specific queries with version numbers when relevant; narrow with `domains` or `recency` instead of asking for more results.
{{- if .HasPerplexity }}
- `mode: "answer"` returns a synthesized answer with citations, for complex technical questions.
{{- end }}
{{- end }}
