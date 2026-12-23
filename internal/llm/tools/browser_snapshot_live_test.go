package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/config"
)

// TestBrowserSnapshotLive drives snapshot + ref click/fill against real Chrome
// with a throw-away profile. Skipped when no Chrome/Chromium is installed.
func TestBrowserSnapshotLive(t *testing.T) {
	found := false
	for _, b := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome"} {
		if _, err := exec.LookPath(b); err == nil {
			found = true
			break
		}
	}
	if !found {
		t.Skip("no chrome/chromium on PATH")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><title>t</title><h1>Hi</h1>
<label>Email <input id=i type=text></label>
<button onclick="document.getElementById('o').textContent=document.getElementById('i').value">Save</button><p id=o></p>`))
	}))
	defer srv.Close()

	profile, _ := os.MkdirTemp("", "pando-snap-live-")
	defer func() { time.Sleep(300 * time.Millisecond); _ = os.RemoveAll(profile) }()
	InitBrowserRegistry(&config.InternalToolsConfig{
		BrowserEnabled: true, BrowserType: "chrome", BrowserHeadless: true,
		BrowserMaxSessions: 1, BrowserTimeout: 30, BrowserUserDataDir: profile,
	})
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "snap-live")
	defer CloseAllBrowserSessions()

	run := func(tool BaseTool, in map[string]any) ToolResponse {
		b, _ := json.Marshal(in)
		r, err := tool.Run(ctx, ToolCall{ID: "x", Input: string(b)})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := run(NewBrowserNavigateTool(nil), map[string]any{"url": srv.URL}); r.IsError {
		t.Skipf("navigate unavailable in this environment: %s", r.Content)
	}
	snap := run(NewBrowserGetContentTool(), map[string]any{"mode": "snapshot"})
	if snap.IsError || !strings.Contains(snap.Content, `button "Save"`) {
		t.Fatalf("snapshot: %v %s", snap.IsError, snap.Content)
	}
	ref := func(role string) string {
		for _, l := range strings.Split(snap.Content, "\n") {
			if strings.Contains(l, "] "+role) {
				return strings.TrimPrefix(strings.SplitN(strings.SplitN(l, "[ref=", 2)[1], "]", 2)[0], "")
			}
		}
		t.Fatalf("no %s in %s", role, snap.Content)
		return ""
	}
	if r := run(NewBrowserFillTool(), map[string]any{"ref": ref("textbox"), "value": "hello"}); r.IsError {
		t.Fatalf("fill: %s", r.Content)
	}
	if r := run(NewBrowserClickTool(), map[string]any{"ref": ref("button")}); r.IsError {
		t.Fatalf("click: %s", r.Content)
	}
	if r := run(NewBrowserGetContentTool(), map[string]any{"selector": "#o"}); !strings.Contains(r.Content, "hello") {
		t.Fatalf("expected hello, got %s", r.Content)
	}
	// Navigation makes refs stale.
	run(NewBrowserNavigateTool(nil), map[string]any{"url": srv.URL + "/other"})
	if r := run(NewBrowserClickTool(), map[string]any{"ref": ref("button")}); !r.IsError || !strings.Contains(r.Content, "new snapshot") {
		t.Fatalf("expected stale error, got %v %s", r.IsError, r.Content)
	}
}
