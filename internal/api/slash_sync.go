package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/digiogithub/pando/internal/llm/agent"
)

// handleSlashCommandSync runs a slash command for a client that wants one JSON
// answer. It collects what the stream handler emits, so both endpoints execute
// the same commands. As on the stream, a run the command starts belongs to the
// server and outlives a client that disconnects.
func (s *Server) handleSlashCommandSync(w http.ResponseWriter, ctx context.Context, sessionID, cmdName, cmdArgs string) {
	c := &sseCollector{header: http.Header{}}
	s.handleSlashCommandStream(c, c, ctx, sessionID, cmdName, cmdArgs)
	if c.err != "" {
		// A command refused before any run is the request's fault, such as an
		// unknown level; an error inside a run is answered like any agent error.
		status := http.StatusUnprocessableEntity
		switch {
		case c.ran:
			status = http.StatusInternalServerError
		case c.err == agent.ErrSessionBusy.Error():
			status = http.StatusConflict
		}
		writeError(w, status, c.err)
		return
	}
	writeJSON(w, http.StatusOK, ChatResponse{SessionID: sessionID, Response: c.text.String(), Goal: c.goal})
}

// sseCollector is the ResponseWriter writeSSEEvent writes to when nobody is
// streaming. Each Write carries one complete event.
type sseCollector struct {
	header http.Header
	text   strings.Builder
	goal   *goalSSEPayload
	err    string
	ran    bool
}

func (c *sseCollector) Header() http.Header { return c.header }
func (c *sseCollector) WriteHeader(int)     {}
func (c *sseCollector) Flush()              {}

func (c *sseCollector) Write(p []byte) (int, error) {
	head, data, _ := strings.Cut(string(p), "\n")
	data = strings.TrimSpace(strings.TrimPrefix(data, "data: "))
	var ev struct {
		Text  string          `json:"text"`
		Error string          `json:"error"`
		Goal  *goalSSEPayload `json:"goal"`
	}
	switch name := strings.TrimPrefix(head, "event: "); name {
	case "run":
		c.ran = true
	case "content_delta", "error", "goal_status":
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return 0, err
		}
		c.text.WriteString(ev.Text)
		if ev.Error != "" {
			c.err = ev.Error
		}
		if ev.Goal != nil {
			c.goal = ev.Goal
		}
	}
	return len(p), nil
}
