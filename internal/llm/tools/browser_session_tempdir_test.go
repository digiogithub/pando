package tools

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func newTestBrowserSession(tempDir string) *browserSession {
	ctx, cancel := context.WithCancel(context.Background())
	return &browserSession{
		allocCtx:    ctx,
		allocCancel: cancel,
		ctx:         ctx,
		ctxCancel:   cancel,
		lastUsed:    time.Now(),
		tempDir:     tempDir,
	}
}

func registerTestBrowserSession(t *testing.T, id string, sess *browserSession) {
	t.Helper()
	globalBrowserRegistry.mu.Lock()
	globalBrowserRegistry.sessions[id] = sess
	globalBrowserRegistry.mu.Unlock()
	t.Cleanup(func() {
		globalBrowserRegistry.mu.Lock()
		delete(globalBrowserRegistry.sessions, id)
		globalBrowserRegistry.mu.Unlock()
	})
}

func makeProfileDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "profile")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Cookies"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A session started on a caller-supplied (possibly real) profile has an empty
// tempDir, so closing it must never delete that profile.
func TestCloseBrowserSessionKeepsUserProfile(t *testing.T) {
	profile := makeProfileDir(t)
	registerTestBrowserSession(t, "keep-one", newTestBrowserSession(""))
	CloseBrowserSession("keep-one")
	if _, err := os.Stat(filepath.Join(profile, "Cookies")); err != nil {
		t.Fatalf("user profile must survive CloseBrowserSession: %v", err)
	}

	registerTestBrowserSession(t, "keep-all", newTestBrowserSession(""))
	CloseAllBrowserSessions()
	if _, err := os.Stat(filepath.Join(profile, "Cookies")); err != nil {
		t.Fatalf("user profile must survive CloseAllBrowserSessions: %v", err)
	}
}

// A session that owns a temp profile (startBrowserWithTempProfile) must have
// it removed on close.
func TestCloseBrowserSessionRemovesOwnedTempProfile(t *testing.T) {
	owned, err := os.MkdirTemp("", "pando-browser-profile-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(owned) })
	registerTestBrowserSession(t, "own-one", newTestBrowserSession(owned))
	CloseBrowserSession("own-one")
	if _, err := os.Stat(owned); !os.IsNotExist(err) {
		t.Fatalf("owned temp profile should be removed, stat err = %v", err)
	}

	owned2, err := os.MkdirTemp("", "pando-browser-profile-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(owned2) })
	registerTestBrowserSession(t, "own-all", newTestBrowserSession(owned2))
	CloseAllBrowserSessions()
	if _, err := os.Stat(owned2); !os.IsNotExist(err) {
		t.Fatalf("owned temp profile should be removed by CloseAll, stat err = %v", err)
	}
}
