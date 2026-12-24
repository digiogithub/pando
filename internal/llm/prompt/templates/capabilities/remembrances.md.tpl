{{- if .HasRemembrances }}
# Knowledge Management
The knowledge base holds project decisions and past session context, so check it before major decisions and save decisions with their rationale afterwards.
- **memory_search**: one search over KB documents, stored facts, past sessions and indexed code; **kb_get_document** reads a whole document.
- **memory_write**: save a short fact under a key, or a KB document under a file_path.
{{- end }}
