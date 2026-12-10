package config

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/digiogithub/pando/internal/llm/models"
)

// localRuntimeServer stands in for an Ollama server on the device. It counts
// every request, so a test can tell whether the core went looking for one.
func localRuntimeServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[{"name":"llama3:latest","model":"llama3:latest"}],"data":[{"id":"llama3"}]}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// localModelsRegistered lists the registered models of a local runtime type.
func localModelsRegistered() []models.ModelID {
	var ids []models.ModelID
	for id, m := range models.SupportedModels() {
		if IsLocalRuntimeType(m.Provider) {
			ids = append(ids, id)
		}
	}
	return ids
}

// TestLocalRuntimesUnusedUnderOwnedProviderList pins the Control-managed case:
// with the provider list owned by an overlay, a running Ollama on the device
// is not detected, a model it left in the cache is forgotten, and no local
// model is listed.
func TestLocalRuntimesUnusedUnderOwnedProviderList(t *testing.T) {
	isolateGlobalConfig(t)
	resetOverlayState(t)
	srv, hits := localRuntimeServer(t)
	t.Setenv("OLLAMA_BASE_URL", srv.URL)

	// A model restored from the on-disk cache of an earlier, unmanaged session.
	models.RegisterDynamicModel(models.Model{ID: "ollama.cached", Provider: models.ProviderOllama, APIModel: "cached"})

	RegisterOverlayProvider(authoritativeOverlay("providerAccounts", "providers"))
	loaded, err := Load(writeProjectConfig(t, map[string]any{}), false)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if n := hits.Load(); n != 0 {
		t.Errorf("the device's Ollama was contacted %d times; it must not be probed", n)
	}
	if _, ok := loaded.Providers[models.ProviderOllama]; ok {
		t.Error("Ollama was registered as a provider beside the managed account")
	}
	if got := localModelsRegistered(); len(got) != 0 {
		t.Errorf("local models still registered: %v", got)
	}
}

// TestLocalRuntimesDetectedWithoutOwnedProviderList is the control for the test
// above: with no overlay owning the provider list, the same device Ollama is
// detected as before, so the gate is what closes the path.
func TestLocalRuntimesDetectedWithoutOwnedProviderList(t *testing.T) {
	isolateGlobalConfig(t)
	resetOverlayState(t)
	srv, hits := localRuntimeServer(t)
	t.Setenv("OLLAMA_BASE_URL", srv.URL)

	loaded, err := Load(writeProjectConfig(t, map[string]any{}), false)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if hits.Load() == 0 {
		t.Error("an unmanaged install no longer probes the local Ollama")
	}
	if _, ok := loaded.Providers[models.ProviderOllama]; !ok {
		t.Error("an unmanaged install lost the auto-detected Ollama provider")
	}
}

// TestLocalRuntimesGateIsOwnershipNotAnyOverlay pins that only the provider
// list gates local runtimes: an overlay that owns just the MCP servers leaves
// local detection alone.
func TestLocalRuntimesGateIsOwnershipNotAnyOverlay(t *testing.T) {
	isolateGlobalConfig(t)
	resetOverlayState(t)
	srv, hits := localRuntimeServer(t)
	t.Setenv("OLLAMA_BASE_URL", srv.URL)

	RegisterOverlayProvider(authoritativeOverlay("mcpServers"))
	if _, err := Load(writeProjectConfig(t, map[string]any{}), false); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if hits.Load() == 0 {
		t.Error("an overlay that does not own the provider list stopped local detection")
	}
}
