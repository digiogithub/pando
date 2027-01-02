# The delete of a memory says its key and scope

Date: 2027-01-02.

`KBStore.DeleteDocument` announced only the path. Extensions that share memories by scope dropped the delete, so the
shared copy stayed; and with the empty scope in `[Extensions.Memory] Scopes`, the path of a private memory went out.

- `internal/rag/kb/kb.go`: the key and the scope are read in the same transaction that deletes the document, and the
  event is of kind `memory` when it has a key. Deleting a path that does not exist announces nothing.

Limit: the database does not store the scope of a memory saved without a key, so its delete is announced without one,
as before: it goes out only if the empty scope is shared, and with the path only.

Effect for extensions: deletes of shared scopes now arrive. Deletes of other scopes do not.

Tests: `TestWriteObserverDeleteCarriesKeyAndScope` and `TestForgetReachesOnlyTheSharedScopes`.
