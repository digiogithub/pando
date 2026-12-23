{{- if .HasWebSearch }}
# Web Search
Search tools are available for information outside the repository: API docs, error messages, security advisories, version compatibility. Prefer local code search for anything in the codebase, and official sources over blog posts. Use specific queries with version numbers when relevant.
{{- if .HasBraveSearch }}
- **brave_search**: privacy-focused general search.
{{- end }}
{{- if .HasPerplexity }}
- **perplexity_search**: search with synthesized answers, good for complex technical questions.
{{- end }}
{{- if .HasExaSearch }}
- **exa_search**: neural search, good for finding docs, articles and code examples.
{{- end }}
{{- end }}
