package provider

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRetryAfterFromHeader(t *testing.T) {
	h := http.Header{}
	h.Set("retry-after-ms", "1500")
	h.Set("Retry-After", "9")
	if d, ok := retryAfterFromHeader(h); !ok || d != 1500*time.Millisecond {
		t.Fatalf("retry-after-ms must win: %v %v", d, ok)
	}
	h = http.Header{}
	h.Set("Retry-After", "7")
	if d, ok := retryAfterFromHeader(h); !ok || d != 7*time.Second {
		t.Fatalf("seconds: %v %v", d, ok)
	}
	h.Set("Retry-After", time.Now().Add(30*time.Second).UTC().Format(http.TimeFormat))
	if d, ok := retryAfterFromHeader(h); !ok || d < 25*time.Second || d > 31*time.Second {
		t.Fatalf("http date: %v %v", d, ok)
	}
	if _, ok := retryAfterFromHeader(http.Header{}); ok {
		t.Fatal("no header must report false")
	}
}

func TestDecideRetryStatusAndHeaders(t *testing.T) {
	base := errors.New("boom")
	cases := []struct {
		name   string
		status int
		header http.Header
		want   bool
	}{
		{"429", 429, nil, true},
		{"500", 500, nil, true},
		{"502", 502, nil, true},
		{"503", 503, nil, true},
		{"504", 504, nil, true},
		{"529", 529, nil, true},
		{"501 not retried", 501, nil, false},
		{"400", 400, nil, false},
		{"x-should-retry false wins over 503", 503, http.Header{"X-Should-Retry": {"false"}}, false},
		{"x-should-retry true wins over 400", 400, http.Header{"X-Should-Retry": {"true"}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			retry, _, err := decideRetry(retryRequest{attempts: 1, limit: 3, err: base, status: tc.status, header: tc.header}, nil)
			if retry != tc.want {
				t.Fatalf("retry = %v, want %v (err %v)", retry, tc.want, err)
			}
			if !retry && err == nil {
				t.Fatal("a refused retry must surface an error")
			}
		})
	}
}

func TestDecideRetryHonoursRetryAfterAndCapsIt(t *testing.T) {
	h := http.Header{}
	h.Set("Retry-After", "2")
	retry, wait, err := decideRetry(retryRequest{attempts: 1, limit: 3, err: errors.New("429"), status: 429, header: h}, nil)
	if !retry || err != nil || wait != 2*time.Second {
		t.Fatalf("retry=%v wait=%v err=%v", retry, wait, err)
	}
	h.Set("Retry-After", "3600")
	retry, _, err = decideRetry(retryRequest{attempts: 1, limit: 3, err: errors.New("429 rate limit"), status: 429, header: h}, nil)
	var tooLong *RetryAfterTooLongError
	if retry || !errors.As(err, &tooLong) || tooLong.Wait != time.Hour {
		t.Fatalf("a wait above the cap must fail clearly: retry=%v err=%v", retry, err)
	}
	if ClassifyError(err) != ErrorClassRateLimit {
		t.Fatalf("the too-long error must keep its class, got %s", ClassifyError(err))
	}
}

func TestDecideRetryBudget(t *testing.T) {
	retry, _, err := decideRetry(retryRequest{attempts: 4, limit: 3, err: errors.New("x"), status: 503}, retryExhaustedError(3))
	if retry || err == nil || !strings.Contains(err.Error(), "maximum retry attempts reached") {
		t.Fatalf("retry=%v err=%v", retry, err)
	}
}

func TestDecideRetryNetworkAndStreamErrors(t *testing.T) {
	dial := fmt.Errorf("Post \"https://x\": %w", &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED})
	reset := fmt.Errorf("read: %w", syscall.ECONNRESET)
	sse := errors.New(`received error while streaming: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)
	invalid := errors.New(`received error while streaming: {"type":"error","error":{"type":"invalid_request_error"}}`)
	cases := []struct {
		name       string
		err        error
		streamSafe bool
		want       bool
	}{
		{"dial error always", dial, false, true},
		{"reset after output", reset, false, false},
		{"reset before output", reset, true, true},
		{"sse overloaded after output", sse, false, false},
		{"sse overloaded before output", sse, true, true},
		{"sse invalid request", invalid, true, false},
		{"canceled", context.Canceled, true, false},
		{"deadline", context.DeadlineExceeded, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			retry, _, _ := decideRetry(retryRequest{attempts: 1, limit: 3, err: tc.err, streamSafe: tc.streamSafe}, nil)
			if retry != tc.want {
				t.Fatalf("retry = %v, want %v", retry, tc.want)
			}
		})
	}
}

func TestRetryBackoffGrowsAndIsCapped(t *testing.T) {
	if d := retryBackoff(1); d < 500*time.Millisecond || d > 625*time.Millisecond {
		t.Fatalf("attempt 1 = %v", d)
	}
	if d := retryBackoff(20); d < 32*time.Second || d > 40*time.Second {
		t.Fatalf("attempt 20 = %v", d)
	}
}
