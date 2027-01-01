# A memory scope means the same with and without its slash (ALCH-T-0220)

Date: 2027-01-01. Branch `alchemai-team/memory-scope`, pending owner review.

`remember` built `memory/<scope><key>.md` from the scope as given, so `user` instead of `user/` stored
`memory/userkey.md` with scope `user`, answered "Memory stored", and an extension that replicates `user/` never
saw it. `recall` compared the same raw text.

- `internal/rag/kb/memory.go`: `NormalizeMemoryScope`, applied in `UpsertMemory` (every caller, including
  `kb_add_document`).
- `internal/llm/tools/remembrances_memory.go`: `remember` normalises before it builds the path; `recall` looks
  for both spellings, so memories stored earlier are still found.

Not migrated: a keyed memory already stored without the slash keeps its old path when it is updated.

Test: `internal/llm/tools/remembrances_memory_scope_test.go`.
