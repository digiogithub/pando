{{- if .HasCodeIndexing }}
# Code Intelligence
Semantic code search is available. It is cheaper in context than reading files blind, so prefer it for exploration on indexed projects.
- **code_hybrid_search**: natural-language and keyword search ("how does authentication work?").
- **code_find_symbol**: look up functions, classes, methods or interfaces by name.
- **code_get_symbols_overview**: structure of a file before opening it.
- **code_find_references**: usages of a symbol, useful before a refactor.
- **code_search_pattern**: text or regex search across indexed code.
- **code_list_projects**: indexed projects available for search.
Use Grep or Read when indexed search returns nothing or you need exact line content.
{{- end }}
