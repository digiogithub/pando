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
