package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/nativeui/client"
)

// MD-3: the picker is pending until the first policy and modes answers are in,
// so no model name flashes; a failing endpoint still ends the wait so a plain
// Pando shows its model as before.
func TestPickerPendingUntilAnswered(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail bool
	}{{"answers", false}, {"failures", true}} {
		t.Run(tc.name, func(t *testing.T) {
			release := make(chan struct{})
			mux := http.NewServeMux()
			serve := func(body string) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					<-release
					if tc.fail {
						http.Error(w, "boom", http.StatusInternalServerError)
						return
					}
					fmt.Fprint(w, body)
				}
			}
			mux.HandleFunc("GET /api/v1/modes", serve(`{}`))
			mux.HandleFunc("GET /api/v1/config/ui-policy", serve(`{}`))
			srv := httptest.NewServer(mux)
			defer srv.Close()
			c, err := client.New(client.Options{BaseURL: srv.URL})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			a := NewContext(ctx, c)
			q := &QueueDispatcher{}
			a.SetDispatcher(q)

			pk := a.Picker("s1")
			if !pk.Pending || pk.ShowModelNames() {
				t.Fatalf("before the answers: %+v", pk)
			}
			close(release)
			deadline := time.Now().Add(5 * time.Second)
			for a.Picker("s1").Pending {
				if time.Now().After(deadline) {
					t.Fatal("still pending after the answers")
				}
				q.Drain()
				time.Sleep(5 * time.Millisecond)
			}
			pk = a.Picker("s1")
			if pk.Kind != PickerModel || !pk.ShowModelNames() {
				t.Fatalf("plain Pando must show its model: %+v", pk)
			}
		})
	}
}

// A context with no client (tests, start-up) never waits.
func TestPickerNoClientNotPending(t *testing.T) {
	a := NewContext(context.Background(), nil)
	if pk := a.Picker(""); pk.Pending {
		t.Fatalf("pending without a client: %+v", pk)
	}
}
