package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestSlashCommandStreamEndsWithDone: the WebUI attaches again, and replays the
// previous answer, when a stream ends without "done".
func TestSlashCommandStreamEndsWithDone(t *testing.T) {
	wireSessionRecorder(t)
	s := &Server{}
	for name, args := range map[string]string{
		"mark-session":   "",      // an extension's command
		"caveman":        "bogus", // refused, reaches the common end
		"caveman-finish": "ultra", // refused with an early return
	} {
		w := httptest.NewRecorder()
		s.handleSlashCommandStream(w, w, context.Background(), "s", name, args)
		body := w.Body.String()
		if strings.Count(body, "event: done\n") != 1 || !strings.HasSuffix(body, "event: done\ndata: {}\n\n") {
			t.Errorf("/%s %s does not end with one done:\n%s", name, args, body)
		}
		if args != "" && !strings.Contains(body, "event: error\n") {
			t.Errorf("/%s %s lost its error:\n%s", name, args, body)
		}
	}
}
