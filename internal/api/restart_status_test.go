package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/digiogithub/pando/internal/config"
)

func TestRestartStatusReportsAPendingRestart(t *testing.T) {
	config.ResetForTests()
	t.Cleanup(config.ResetForTests)
	s := &Server{}

	read := func() restartStatus {
		rec := httptest.NewRecorder()
		s.handleRestartStatus(rec, httptest.NewRequest(http.MethodGet, "/api/v1/config/restart", nil))
		var out restartStatus
		if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return out
	}
	if got := read(); got.Required {
		t.Fatalf("restart required with nothing changed: %+v", got)
	}
	config.MarkStartupComplete()
	config.NoteStartupChangesForTests([]string{"Extensions.Memory.Enabled"})
	if got := read(); !got.Required || got.Since == nil {
		t.Fatalf("status = %+v, want a pending restart", got)
	}
}
