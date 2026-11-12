package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/digiogithub/pando/internal/config"
)

// handleConfigEvents serves a Server-Sent Events stream for configuration
// changes. Web-UI clients connect here to receive live hot-reload notifications
// without polling. Each event is emitted as a JSON-encoded ConfigChangeEvent.
//
// GET /api/v1/config/events
func (s *Server) handleConfigEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	// Subscribe to the config event bus.
	ch := make(chan config.ConfigChangeEvent, 8)
	config.Bus.Subscribe(ch)
	defer config.Bus.Unsubscribe(ch)

	// Send an initial "connected" heartbeat so the client knows the stream is live.
	fmt.Fprintf(w, "event: connected\ndata: {\"ts\":%d}\n\n", time.Now().UnixMilli())
	// A restart that became necessary before this client connected is
	// replayed, so a page opened later still shows the notice (CORE-21).
	if keys, since := config.RestartRequired(); len(keys) > 0 {
		if data, err := json.Marshal(config.ConfigChangeEvent{
			Section: config.OverlaySource, Event: config.EventRestartRequired,
			ChangedKeys: keys, Source: config.OverlaySource, Timestamp: since,
		}); err == nil {
			fmt.Fprintf(w, "data: %s\n\n", data)
		}
	}
	flusher.Flush()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-ch:
			if !ok {
				return
			}
			data, err := json.Marshal(event)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		}
	}
}

// restartStatus is the body of GET /api/v1/config/restart.
type restartStatus struct {
	// Required reports that a setting read only at start-up changed while
	// this process runs, so it takes effect after a restart.
	Required bool `json:"required"`
	// Since is when the first such change happened.
	Since *time.Time `json:"since,omitempty"`
}

// handleRestartStatus reports whether the process must be restarted for a
// changed start-up setting to apply (CORE-21). It names no key: the notice it
// drives is the same whichever setting changed, and `pando` logs the keys.
//
// GET /api/v1/config/restart
func (s *Server) handleRestartStatus(w http.ResponseWriter, _ *http.Request) {
	keys, since := config.RestartRequired()
	out := restartStatus{Required: len(keys) > 0}
	if out.Required {
		out.Since = &since
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
