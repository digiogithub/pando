# Config and credential files are not indexed

Date: 2027-01-02.

The code index read `.pando.toml` like any other TOML file. Keys stored in it in plain text went to the embedding
provider, and code searches could return them.

- `internal/fswatch/secrets.go`, `IsSecretFile`: the config file of Pando or of the registered product, in any format
  and folder; `.env` files; and `secret(s)` or `credential(s)` data files.
- `internal/rag/code/indexer.go`: those files are left out of the project walk, of the file watcher and of direct
  indexing. `RemoveSecretFiles` deletes what earlier versions indexed; `rag.NewRemembrancesService` calls it.
- `internal/rag/kb/sync.go`: knowledge-base folders skip them too, and the next sync deletes their documents.

Limits: a key written in any other file is indexed as before, such as a copy of the config file with another name. Tool
results are still part of the session index, so a config file that the agent reads can reach the embedding provider
that way. With the knowledge-base sync off, documents already stored stay. Translation files named `secrets.json` or
`credentials.json` are skipped too. Text already sent to a remote provider cannot be called
back: renew the keys that were in plain text.

Tests: `internal/fswatch/secrets_test.go`, `internal/rag/code/secret_files_test.go`,
`internal/rag/kb/secret_files_test.go`.
