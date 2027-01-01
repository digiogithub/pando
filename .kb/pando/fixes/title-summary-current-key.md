# Titles and summaries use the account's current key

Date: 2027-01-01. Branch `alchemai-team/current-provider-key`, pending owner review.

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
- A disabled account is no longer used for titles and summaries.
- Known, older than this change: when Copilot cannot be reached while a provider is built, `copilot.go` marks it
  disabled in the shared configuration without a lock.
