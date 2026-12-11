package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/config"
)

func withContextStrategySettings(t *testing.T, strategy string) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, ".pando.toml")
	if err := os.WriteFile(file, []byte("Debug = true\n"), 0o644); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	prev := config.Get()
	config.SetForTests(&config.Config{WorkingDir: dir, Debug: true, ContextStrategy: strategy})
	t.Cleanup(func() { config.SetForTests(prev) })
	return &Server{}, file
}

func TestContextStrategyGetDefaultsToCompact(t *testing.T) {
	server, _ := withContextStrategySettings(t, "")
	rec := httptest.NewRecorder()
	server.handleSettings(rec, httptest.NewRequest(http.MethodGet, "/api/v1/settings", nil))
	if got := decodeSettings(t, rec).ContextStrategy; got != "compact" {
		t.Errorf("context_strategy = %q, want compact", got)
	}
}

func TestContextStrategyPutRoundTrip(t *testing.T) {
	server, file := withContextStrategySettings(t, "")
	rec := putSettings(t, server, `{"context_strategy":"recall"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := decodeSettings(t, rec).ContextStrategy; got != "recall" {
		t.Errorf("response context_strategy = %q, want recall", got)
	}
	if got := config.Get().ContextStrategy; got != "recall" {
		t.Errorf("in-memory strategy = %q, want recall", got)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "recall") {
		t.Errorf("strategy not persisted:\n%s", data)
	}
}

func TestContextStrategyPutRejectsUnknown(t *testing.T) {
	server, _ := withContextStrategySettings(t, "hybrid")
	rec := putSettings(t, server, `{"context_strategy":"bogus"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if got := config.Get().ContextStrategy; got != "hybrid" {
		t.Errorf("strategy changed to %q on rejected PUT", got)
	}
}
