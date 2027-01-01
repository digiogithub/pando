package api

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/digiogithub/pando/internal/extensions"
	"github.com/digiogithub/pando/pkg/extension"
)

type panelExt struct{}

func (panelExt) ExtensionInfo() extension.Info {
	return extension.Info{ID: "ui.sample", Version: "1.0.0", New: func() extension.Extension { return panelExt{} }}
}
func (panelExt) AssetPath() string                 { return "sample" }
func (panelExt) Panels() []extension.PanelManifest { return nil }
func (panelExt) Assets() fs.FS {
	return fstest.MapFS{"panels/status.js": {Data: []byte("export default 1")}}
}

// TestHeadlessServerServesTheExtensionAssetsItAnnounces: a server without a
// WebUI lists the panels, so their modules must load from it, and every other
// path still belongs to the API.
func TestHeadlessServerServesTheExtensionAssetsItAnnounces(t *testing.T) {
	reg := extension.NewRegistry()
	reg.Register(panelExt{})
	mgr := extension.NewManager(extension.Options{Registry: reg})
	if err := mgr.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mgr.Cleanup() })

	s := &Server{staticFS: extensions.Assets(mgr)}
	api := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	do := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.extensionAssetHandler(api).ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		return rec
	}

	rec := do(http.MethodGet, "/ext/sample/panels/status.js")
	if rec.Code != http.StatusOK || rec.Body.String() != "export default 1" {
		t.Fatalf("panel module: %d %q", rec.Code, rec.Body.String())
	}
	for _, path := range []string{"/", "/ext/sample/panels/missing.js", "/ext/../api/v1/sessions", "/api/v1/sessions"} {
		if got := do(http.MethodGet, path).Code; got != http.StatusTeapot {
			t.Errorf("%s: %d, want the API to answer", path, got)
		}
	}
	if got := do(http.MethodPost, "/ext/sample/panels/status.js").Code; got != http.StatusTeapot {
		t.Errorf("POST: %d, want the API to answer", got)
	}
}

func TestNoExtensionAssetsIsNil(t *testing.T) {
	if extensions.Assets(nil) != nil || extensions.Assets(extension.NewManager(extension.Options{Registry: extension.NewRegistry()})) != nil {
		t.Fatal("a build with no extension assets must keep the plain headless handler")
	}
}
