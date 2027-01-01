package llmproxy

import (
	"context"
	"errors"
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
