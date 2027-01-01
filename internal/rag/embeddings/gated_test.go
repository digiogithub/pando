package embeddings

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/digiogithub/pando/internal/hostgate"
)

// TestAClosedGateStopsTheEmbedder: nothing reaches the backend, and the refusal
// reads as an unavailable backend so an indexer pauses instead of moving on.
func TestAClosedGateStopsTheEmbedder(t *testing.T) {
	var calls atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer backend.Close()
	e, err := NewEmbedder("openai-compatible", "m", "k", backend.URL)
	if err != nil {
		t.Fatal(err)
	}

	closed := errors.New("closed")
	hostgate.Set(func(context.Context) error { return closed })
	t.Cleanup(func() { hostgate.Set(nil) })
	_, docErr := e.EmbedDocuments(context.Background(), []string{"a"})
	_, queryErr := e.EmbedQuery(context.Background(), "a")
	for name, err := range map[string]error{"documents": docErr, "query": queryErr} {
		if !errors.Is(err, closed) || !IsBackendUnavailable(err) {
			t.Errorf("%s: err = %v, want the gate refusal marked as unavailable", name, err)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("the backend was called %d times behind a closed gate", n)
	}

	hostgate.Set(nil)
	_, _ = e.EmbedQuery(context.Background(), "a")
	if calls.Load() == 0 {
		t.Fatal("an open gate must let the call through")
	}
}
