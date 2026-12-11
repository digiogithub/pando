{{/* Tool-conditional guidance: each line is emitted only when the tool is available. */}}
{{- if or .HasBash .HasEdit .HasPatch .HasToolSearch .HasCacheRead .HasSessionHistory }}
# Tool notes
{{- if .HasBash }}
- Use the dedicated tools for reading and searching files rather than shell `cat`, `grep` or `find`. Do not chain commands with `echo` separators; run separate calls instead.
{{- end }}
{{- if .HasEdit }}
- `edit` replaces an exact, unique match of the old text; include enough surrounding context to make it unique, and read the file first so the text matches.
{{- end }}
{{- if .HasPatch }}
- The patch tool (`patch`, also advertised as `apply_patch` to some models) accepts the apply_patch V4A format; use it for multi-hunk or multi-file changes.
{{- end }}
{{- if .HasToolSearch }}
- Some tools are deferred. Search them with `tool_search` before concluding a capability is missing.
{{- end }}
{{- if .HasCacheRead }}
- Large tool outputs are cached. Read them back with `cache_read` using bounded ranges instead of repeating the call.
{{- end }}
{{- if .HasSessionHistory }}
- Earlier parts of this session can be searched with `session_history`; use it for exact details instead of guessing.
{{- end }}
{{- end }}
