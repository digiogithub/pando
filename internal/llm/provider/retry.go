package provider

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Shared retry policy for the HTTP providers (OpenAI-compatible, Anthropic,
// Copilot).
//
// The SDK clients are built with option.WithMaxRetries(0) (see
// sdkRetryOptions) so Pando's own loop is the only retry layer: before, every
// one of Pando's attempts silently contained the SDK's two extra retries, so
// the real number of requests (and the time a failing provider held a turn)
// was three times the configured budget.
//
// Streams have one extra rule: a request is never retried once any delta has
// reached the caller, because the replacement request would stream the same
// text again and the UI would show it twice. Only the stream-aware entry
// points (decideStreamRetry) know whether something was emitted, so the plain
// decision (decideRetry) only retries errors that cannot happen mid-stream:
// HTTP status errors (they arrive before the body) and connection set-up
// failures.

// maxRetryWait caps how long Pando sleeps before a retry. A server asking for
// a longer wait (Retry-After) gets a clear error instead of a silent stall.
const maxRetryWait = 60 * time.Second

// RetryAfterTooLongError is returned when the provider asks for a retry delay
// longer than maxRetryWait. It wraps the provider error, so ClassifyError
// still reports it as a rate limit / server error and Auto mode can fail over.
type RetryAfterTooLongError struct {
	Wait time.Duration
	Err  error
}

func (e *RetryAfterTooLongError) Error() string {
	return fmt.Sprintf("provider asked to retry after %s (longer than the %s Pando waits); not retrying: %v",
		e.Wait.Round(time.Second), maxRetryWait, e.Err)
}

func (e *RetryAfterTooLongError) Unwrap() error { return e.Err }

// retryableStatus reports whether an HTTP status is worth retrying: request
// timeout, lock conflict, rate limit, the transient 5xx family and
// Anthropic's 529 overloaded.
func retryableStatus(status int) bool {
	switch status {
	case 408, 409, 429, 500, 502, 503, 504, 529:
		return true
	}
	return false
}

// headerShouldRetry reads the x-should-retry header. set is false when the
// header is absent or not a boolean.
func headerShouldRetry(h http.Header) (retry, set bool) {
	if h == nil {
		return false, false
	}
	switch strings.ToLower(strings.TrimSpace(h.Get("x-should-retry"))) {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

// retryAfterFromHeader returns the delay the server asked for through
// retry-after-ms (milliseconds) or Retry-After (seconds or an HTTP date).
func retryAfterFromHeader(h http.Header) (time.Duration, bool) {
	if h == nil {
		return 0, false
	}
	if v := strings.TrimSpace(h.Get("retry-after-ms")); v != "" {
		if ms, err := strconv.ParseFloat(v, 64); err == nil && ms >= 0 {
			return time.Duration(ms * float64(time.Millisecond)), true
		}
	}
	if v := strings.TrimSpace(h.Get("Retry-After")); v != "" {
		if secs, err := strconv.ParseFloat(v, 64); err == nil && secs >= 0 {
			return time.Duration(secs * float64(time.Second)), true
		}
		if t, err := http.ParseTime(v); err == nil {
			d := time.Until(t)
			if d < 0 {
				d = 0
			}
			return d, true
		}
	}
	return 0, false
}

// retryBackoff is exponential backoff with up to +25% jitter: 500ms, 1s, 2s,
// ... capped at maxDelayMs (32s).
func retryBackoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	base := math.Min(float64(baseDelayMs)*math.Pow(2, float64(attempt-1)), float64(maxDelayMs))
	jitter := base * 0.25 * rand.Float64()
	return time.Duration(base+jitter) * time.Millisecond
}

// retryWait picks the delay before the next attempt: the server's
// Retry-After when present (an error when it exceeds maxRetryWait), the
// exponential backoff otherwise.
func retryWait(attempt int, h http.Header, cause error) (time.Duration, error) {
	if d, ok := retryAfterFromHeader(h); ok {
		if d > maxRetryWait {
			return 0, &RetryAfterTooLongError{Wait: d, Err: cause}
		}
		return d, nil
	}
	return retryBackoff(attempt), nil
}

// isConnectError reports whether err happened while setting up the
// connection (DNS, dial, connection refused). Such an error cannot happen
// after a response started, so it is safe to retry even for streams.
func isConnectError(err error) bool {
	if errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return true
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return true
	}
	return false
}

// isTransientNetworkError reports whether err is a network failure worth a
// retry (reset, EOF, timeout of the transport). Certificate errors and the
// caller's own context deadline are not transient.
func isTransientNetworkError(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "x509:") || strings.Contains(lower, "certificate") {
		return false
	}
	return ClassifyError(err) == ErrorClassNetwork
}

// streamErrorEventMarker is the prefix both the openai-go and the
// anthropic-sdk-go SSE decoders give an `error` event received mid-stream.
// Those arrive as plain fmt errors, not typed API errors.
const streamErrorEventMarker = "received error while streaming"

// isTransientStreamErrorEvent reports whether err is an SSE `error` event the
// provider sent for a transient condition (Anthropic overloaded_error /
// api_error, an OpenAI-compatible server_error or rate limit).
func isTransientStreamErrorEvent(err error) bool {
	lower := strings.ToLower(err.Error())
	if !strings.Contains(lower, streamErrorEventMarker) {
		return false
	}
	return containsAny(lower, []string{
		"overloaded_error", "overloaded", "api_error", "server_error", "internal_error",
		"internal server error", "rate_limit_error", "rate_limit_exceeded", "service unavailable",
		"\"code\":500", "\"code\":502", "\"code\":503", "\"code\":504", "\"code\":529",
	})
}

// retryRequest describes one failed attempt for decideRetry.
type retryRequest struct {
	attempts int
	limit    int
	err      error
	// status and header come from the typed SDK error; status is 0 when the
	// error carries no HTTP response.
	status int
	header http.Header
	// streamSafe is true when nothing was emitted to the caller yet, so
	// mid-stream failures (connection reset, SSE error events) may be retried
	// too. Non-streaming calls always set it.
	streamSafe bool
}

// decideRetry is the shared retry policy. It returns whether to retry, the
// delay, and the error to surface when not retrying. exhausted builds the
// error reported once the budget is spent (nil keeps the original error).
func decideRetry(r retryRequest, exhausted func(error) error) (bool, time.Duration, error) {
	err := r.err
	if err == nil {
		return false, 0, nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false, 0, err
	}

	retryable := false
	if r.status > 0 {
		if v, set := headerShouldRetry(r.header); set {
			retryable = v
		} else {
			retryable = retryableStatus(r.status)
		}
	} else {
		switch {
		case isConnectError(err):
			retryable = true
		case r.streamSafe && (isTransientStreamErrorEvent(err) || isTransientNetworkError(err)):
			retryable = true
		}
	}
	if !retryable {
		return false, 0, err
	}

	if r.attempts > r.limit {
		if exhausted != nil {
			return false, 0, exhausted(err)
		}
		return false, 0, err
	}
	wait, werr := retryWait(r.attempts, r.header, err)
	if werr != nil {
		return false, 0, werr
	}
	return true, wait, nil
}

// retryExhaustedError is the default error once the retry budget is spent.
// It wraps the last provider error so ClassifyError keeps its class.
func retryExhaustedError(limit int) func(error) error {
	return func(err error) error {
		return fmt.Errorf("maximum retry attempts reached for rate limit: %d retries: %w", limit, err)
	}
}
