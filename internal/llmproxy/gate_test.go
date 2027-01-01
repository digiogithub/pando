package llmproxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/hostgate"
)

const gateTestBody = `{"model":"anthropic.claude-sonnet-4-6","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`

// TestAClosedGateRefusesEveryModelRoute covers the two routes that call upstream
// without Pando's provider layer (passthrough and embeddings) and the others.
func TestAClosedGateRefusesEveryModelRoute(t *testing.T) {
	up := newFakeAnthropic(t)
	loadAnthropicAccountConfig(t, up.srv.URL)
	s := NewServer(ProxyConfig{})
	hostgate.Set(func(context.Context) error { return errors.New("sign in first") })
	t.Cleanup(func() { hostgate.Set(nil) })

	for _, path := range []string{"/v1/messages", "/v1/messages/count_tokens", "/v1/chat/completions", "/v1/responses", "/v1/embeddings"} {
		rec := messagesRequest(t, s, path, gateTestBody, nil)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "sign in first") {
			t.Errorf("%s: %d %s, want 403 with the gate's message", path, rec.Code, rec.Body)
		}
	}
	up.mu.Lock()
	if len(up.bodies) != 0 {
		t.Errorf("upstream was called behind a closed gate: %v", up.bodies)
	}
	up.mu.Unlock()

	for _, path := range []string{"/health", "/v1/models"} {
		rec := httptest.NewRecorder()
		s.httpServer.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s: %d, want it open", path, rec.Code)
		}
	}

	hostgate.Set(nil)
	if rec := messagesRequest(t, s, "/v1/messages", gateTestBody, nil); rec.Code != http.StatusOK {
		t.Errorf("with no gate: %d %s", rec.Code, rec.Body)
	}
}

// TestAGateThatClosesCutsTheRequestInFlight: a stream already running ends.
func TestAGateThatClosesCutsTheRequestInFlight(t *testing.T) {
	var closed atomic.Bool
	hostgate.Set(func(context.Context) error {
		if closed.Load() {
			return errors.New("closed")
		}
		return nil
	})
	t.Cleanup(func() { hostgate.Set(nil) })
	started, ended := make(chan struct{}), make(chan struct{})
	h := gateMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(ended)
	}))
	go h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/messages", nil))
	<-started
	closed.Store(true)
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the request outlived the gate")
	}
}

// TestACutRequestDoesNotLookLikeASuccess: the client is still there, so it gets
// the refusal before the headers, an error event inside a stream and a broken
// connection inside a plain body.
func TestACutRequestDoesNotLookLikeASuccess(t *testing.T) {
	cases := []struct {
		name, path string
		before     func(w http.ResponseWriter)
		after      func(w http.ResponseWriter)
		status     int
		body       string
		broken     bool
	}{
		{name: "before the headers", path: "/v1/messages", status: 403, body: "permission_error"},
		{name: "handler answers 502", path: "/v1/embeddings", status: 403, body: "closed",
			after: func(w http.ResponseWriter) { http.Error(w, "upstream gone", http.StatusBadGateway) }},
		{name: "anthropic stream", path: "/v1/messages", status: 200, body: "event: error\ndata: {",
			before: func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("event: ping\ndata: {}\n\n"))
				w.(http.Flusher).Flush()
			},
			after: func(w http.ResponseWriter) { _, _ = w.Write([]byte("event: message_stop\ndata: {}\n\n")) }},
		{name: "plain body", path: "/v1/chat/completions", status: 200, broken: true,
			before: func(w http.ResponseWriter) { _, _ = w.Write([]byte("{")); w.(http.Flusher).Flush() }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var closed atomic.Bool
			hostgate.Set(func(context.Context) error {
				if closed.Load() {
					return errors.New("closed")
				}
				return nil
			})
			defer hostgate.Set(nil)
			srv := httptest.NewServer(gateMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.before != nil {
					tc.before(w)
				}
				closed.Store(true)
				<-r.Context().Done()
				if tc.after != nil {
					tc.after(w)
				}
			})))
			defer srv.Close()
			resp, err := http.Post(srv.URL+tc.path, "application/json", strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			raw, readErr := io.ReadAll(resp.Body)
			if resp.StatusCode != tc.status || !strings.Contains(string(raw), tc.body) || (readErr != nil) != tc.broken {
				t.Fatalf("%d %q (read error %v)", resp.StatusCode, raw, readErr)
			}
			if strings.Contains(string(raw), "message_stop") || strings.Contains(string(raw), "upstream gone") {
				t.Fatalf("the handler's own ending reached the client: %q", raw)
			}
		})
	}
}
