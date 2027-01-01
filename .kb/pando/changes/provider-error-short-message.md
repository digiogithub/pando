# Provider errors show the provider's message, not the whole response (ALCH-T-0246)

Date: 2027-01-01. Branch `alchemai-team/provider-error-message`, pending owner review.

When a provider answered 4xx/5xx, the chat showed the SDK's text: method, request URL and the whole JSON body.

- `internal/llm/provider/error_message.go`: `PresentError` keeps the provider's message (`error.message`, `error` as
  text, or `message` at the root, up to 500 characters) and the HTTP status. It wraps the original error, so
  classification and the auto-mode failover see the same as before. Covers the OpenAI and Anthropic SDKs, and every
  provider built on them; other errors do not change.
- `internal/llm/agent/agent.go`: the run's error and the status bar use the short text; the log keeps the whole one.

Not covered: title generation, compaction and the `fetch` summary, which report their errors on their own.

Test: `internal/llm/provider/error_message_test.go`, with both SDK clients against a local server.

`/compact` and automatic compaction failures show the same short message (`emitCompactionError`, `SummarizeStream`).

## Follow-up, 2027-01-02

An independent review found that `PresentError` dropped what Pando adds around the provider's answer: how to log in
again, why it does not retry, the models it tried. Now only the SDK's own text is replaced, also in joined errors.
