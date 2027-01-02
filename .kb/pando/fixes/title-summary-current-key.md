# Titles and summaries use the account's current key

Date: 2027-01-01. Released in v1.31.0.

The providers for titles, summaries and the summary fallback were built once, in `NewAgent`, with the key the account
had then. After replacing that key, turns worked (their provider is built per turn) but titles, `/compact` and
automatic compaction got a 401 until the next start.

- `internal/llm/agent/agent.go`: `freshProvider` builds them per request from the current configuration, and keeps the
  one from start-up only when a new one cannot be built.

Also changes: a title or summary model chosen in Settings applies at once, and the fallback is the agent's current
model instead of the one it started with.

Test: `internal/llm/agent/account_key_test.go`, which fails on v1.30.3.

## Follow-up, 2027-01-02

- `internal/llm/agent/provider_source.go`: a provider is rebuilt only when its model or account changed, not on every
  title and summary. On Copilot each build asked the server for its models first.
- The turn itself also picks up a renewed key when it reuses one provider (no skills, persona or session model).
- A disabled or removed account is no longer used for titles and summaries, whether the model names its account or only
  its type. Not covered, as before: a turn that reuses the provider built earlier (no skills, persona or session model)
  keeps it after its account is disabled. Compaction then fails, if the summary model depends on that account too.
- Only the coder gets title and summary providers. An independent review found that the first version of this change also
  gave them to the other agents (context enrichment, AG-UI): an extra request per run, and the summary model instead of
  their own.
- When a provider cannot be rebuilt, the last one that was built is kept, not the one from start-up.
- A title request in flight ends when the start-up gate closes.
- Known, older than this change: the title is saved with the session as it was read before the request, so usage saved
  meanwhile is lost; `a.provider` is read without a lock while a reload may replace it; a change of Copilot login is not
  noticed until the old token is refused.
- Known, older than this change: when Copilot cannot be reached while a provider is built, `copilot.go` marks it
  disabled in the shared configuration without a lock.
