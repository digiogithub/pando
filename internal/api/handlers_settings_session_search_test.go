package api

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/config"
)

func TestSessionSearchEmbeddingModelSettingsRoundTrip(t *testing.T) {
	server, file := withContextStrategySettings(t, "")
	rec := putSettings(t, server, `{"session_search_embedding_model":" bge-m3 "}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := decodeSettings(t, rec).SessionSearchEmbeddingModel; got != "bge-m3" {
		t.Errorf("response model = %q, want bge-m3", got)
	}
	if got := config.Get().SessionSearch.EmbeddingModel; got != "bge-m3" {
		t.Errorf("in-memory model = %q", got)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "bge-m3") {
		t.Errorf("model not persisted:\n%s", data)
	}
	// "" restores the shared remembrances model.
	rec = putSettings(t, server, `{"session_search_embedding_model":""}`)
	if rec.Code != http.StatusOK || decodeSettings(t, rec).SessionSearchEmbeddingModel != "" {
		t.Fatalf("reset: %d %s", rec.Code, rec.Body.String())
	}
}
