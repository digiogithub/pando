# Session history search

The `session_history` tool lets the agent find and re-read earlier messages of the
current session, including parts that were compacted out of its context. It has three
modes: outline (no query), search (`query`) and read (`message_id`, `offset`).

## Scope: subagent transcripts

Subagents (the `agent` task tool, context enrichment) run in child sessions
(`sessions.parent_session_id`). The `scope` parameter decides which transcripts a call
covers:

- `session` (default): the current session only, as before.
- `subagents`: the child sessions of the current session, recursively, up to 3 levels
  deep and at most the 40 newest. Title-generation sessions are skipped.
- `all`: the current session plus those child sessions.

The tree always starts at the runtime's session; unrelated sessions stay out of reach
(cross-session search is the remembrances `search_events` tool). Every scoped hit names
its session (`session=<id> "<title>" (subagent, depth N)`). Search ranks each session on
its own (bm25 and fused scores are only comparable inside a session) and interleaves the
rankings: every session's best hit first, ties by score. Widening to tool calls and
results is decided over all sessions together. The outline has one section per session;
`offset`/`limit` apply to each section (default 10 turns per section when several
sessions are covered). `child_session_id` narrows the scope to one session of the tree,
e.g. to page its outline. `message_id` reads are located in the owning session of the
scope.

## Ranking

Search has a `ranking` parameter:

- `lexical`: SQLite FTS5 (bm25) over the rendered messages. Always available.
- `hybrid`: lexical plus a semantic leg over message-aligned embeddings of the session,
  fused by score (bm25 / best bm25 + 0.7 x min-max cosine), with whole-query lexical
  matches kept ahead and near ties ordered newest first.
- `auto` (default): hybrid when the session's vectors are ready, else lexical with a note.

The semantic leg needs remembrances to be enabled (it uses the remembrances embedding
backend). Embedding is lazy: a session is embedded on its first semantic search, in a
background pass the search waits for at most 3 s; afterwards its new messages are embedded
in the background once the session has been quiet for 20 s. If the backend is down the
search answers lexically and retries after a 2 minute cooldown. Vectors live in the
`message_embeddings` table of `pando.db` and are deleted with their message or session.

## Choosing the embedding model (`sessionSearch`)

By default session search reuses the remembrances document embedder
(`remembrances.document_embedding_provider` / `document_embedding_model`, `ollama` /
`nomic-embed-text` on a stock install), so nothing extra is downloaded.

`nomic-embed-text` is English-only: a Spanish query does not find an English message
unless they share words. To search across languages, give session search its own
multilingual model. Remembrances (KB, events, code) keep their model.

```json
{
  "sessionSearch": {
    "embeddingModel": "bge-m3"
  }
}
```

```toml
[SessionSearch]
EmbeddingModel = "bge-m3"
```

With ollama, pull the model first: `ollama pull bge-m3`.

| Key | Default | Meaning |
|-----|---------|---------|
| `semantic` | `true` | `false` makes session search lexical only. |
| `embeddingProvider` | remembrances document provider | `ollama`, `openai`, `openai-compatible`, `google`, `voyage`. |
| `embeddingModel` | remembrances document model | Embedding model for session search only. |
| `embeddingBaseURL` | remembrances document URL when the provider is the same | Provider URL (required for `openai-compatible`; overrides the ollama URL). |
| `embeddingAPIKey` | remembrances document key when the provider is the same | Key for `openai-compatible`. |

The model can also be read and set through `GET/PUT /api/v1/settings`
(`session_search_embedding_model`, `""` = reuse the remembrances model). Changes apply
on restart.

### Switching models

Every vector is stored with its model id (`provider/model`) and dimension. Searches only
read vectors of the current model (SQL filter on session, model and dimension), so
vectors of two models are never mixed. After a switch nothing is re-embedded up front:
each session is re-embedded on its next semantic search, and until its pass finishes the
search answers lexically with a note. An interrupted pass keeps what it wrote and resumes.
Two Pando processes on the same database with different session search models re-embed
each other's sessions back and forth; keep the setting global.

### Tradeoffs (measured 2026-12-23, local ollama on GPU)

Offline scorecard `internal/evals/retrieval` (33 queries, R@1 / MRR, default fusion):

| Class | lexical | nomic-embed-text | bge-m3 |
|-------|---------|------------------|--------|
| exact / keyword / tool | 1 / 1 | 1 / 1 | 1 / 1 |
| paraphrase | .33 / .458 | .67 / .667 | .50 / .533 |
| Spanish query, English fact | 0 / 0 | 0 / .033 | .20 / .333 |
| English query, Spanish fact | .75 / .812 | .75 / .812 | .75 / .875 |
| latest value | 0 / .417 | 1 / 1 | 1 / 1 |
| overall | .64 / .692 | .76 / .770 | .76 / .799 |

- Size: `nomic-embed-text` 274 MB, 768 dimensions; `bge-m3` 1.2 GB, 1024 dimensions
  (about 33% more storage per chunk).
- Speed: the eval run (embedding the corpus) took about 2x longer with `bge-m3` than with
  `nomic-embed-text` on the same GPU; on CPU the gap is larger.
- `bge-m3` is the better choice when sessions mix languages; it is slightly worse on
  English paraphrases. `nomic-embed-text` stays the default.
- Fusion constants are tuned for `nomic-embed-text`. With `bge-m3` a vector weight of 1.0
  scored better (overall .79 / .828, paraphrase .67 / .694, es->en unchanged) but
  regresses `nomic-embed-text` on English-query/Spanish-fact, so the default stays 0.7.
- `embeddinggemma` (2) failed to load in the local ollama build (it asks for a ~280 GB
  compute buffer) and was not measured.

Run the scorecard with a real model:

```bash
PANDO_RETRIEVAL_EMBEDDER=ollama:bge-m3 go test ./internal/evals/retrieval -run TestHybrid -v
```
