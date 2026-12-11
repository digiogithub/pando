{{- if .HasRemembrances }}
# Knowledge Management
The knowledge base holds project decisions and past session context, so check it before major decisions and save decisions with their rationale afterwards.
- **kb_search_documents** / **kb_add_document** / **kb_get_document** / **kb_delete_document**: semantic document storage.
- **search_events** / **save_event**: past session context (decisions, milestones, progress).
- **code_hybrid_search** / **code_find_symbol** / **code_find_references** / **code_search_pattern** / **code_get_symbols_overview**: code intelligence across indexed projects. On an indexed project they return semantic context that grep cannot, so try them first and fall back to Grep or Read for exact line content.
{{- end }}
