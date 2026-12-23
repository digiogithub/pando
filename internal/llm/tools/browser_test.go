package tools

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/config"
)

// isolateBrowserProfileHome keeps the isolated browser profile of live tests
// out of the real home. A plain t.TempDir would fail its cleanup: Chrome
// keeps writing the profile for a moment after the session closes.
func isolateBrowserProfileHome(t *testing.T) {
	t.Helper()
	dir, err := os.MkdirTemp("", "pando-browser-test-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Cleanup(func() {
		for i := 0; i < 20; i++ {
			if os.RemoveAll(dir) == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
}

func TestBrowserRegistryInit(t *testing.T) {
	cfg := &config.InternalToolsConfig{
		BrowserEnabled:     true,
		BrowserHeadless:    true,
		BrowserTimeout:     10,
		BrowserMaxSessions: 2,
	}
	InitBrowserRegistry(cfg)

	globalBrowserRegistry.mu.Lock()
	got := globalBrowserRegistry.cfg
	globalBrowserRegistry.mu.Unlock()

	if got == nil {
		t.Fatal("expected cfg to be set after InitBrowserRegistry")
	}
	if got.BrowserMaxSessions != 2 {
		t.Errorf("expected BrowserMaxSessions=2, got %d", got.BrowserMaxSessions)
	}
}

func TestBrowserSessionCleanup(t *testing.T) {
	isolateBrowserProfileHome(t)
	cfg := &config.InternalToolsConfig{
		BrowserEnabled:     true,
		BrowserHeadless:    true,
		BrowserTimeout:     10,
		BrowserMaxSessions: 3,
	}
	InitBrowserRegistry(cfg)

	sessionID := "test-cleanup-session"
	_, err := GetOrCreateBrowserSession(sessionID)
	if err != nil {
		t.Skipf("Chrome not available: %v", err)
	}

	CloseBrowserSession(sessionID)

	globalBrowserRegistry.mu.Lock()
	_, exists := globalBrowserRegistry.sessions[sessionID]
	globalBrowserRegistry.mu.Unlock()

	if exists {
		t.Error("session should be removed after CloseBrowserSession")
	}
}

func TestBrowserMaxSessions(t *testing.T) {
	isolateBrowserProfileHome(t)
	cfg := &config.InternalToolsConfig{
		BrowserEnabled:     true,
		BrowserHeadless:    true,
		BrowserTimeout:     10,
		BrowserMaxSessions: 1,
	}
	InitBrowserRegistry(cfg)
	// Reset sessions to ensure clean state
	CloseAllBrowserSessions()

	_, err := GetOrCreateBrowserSession("session-a")
	if err != nil {
		t.Skipf("Chrome not available: %v", err)
	}
	defer CloseBrowserSession("session-a")

	_, err = GetOrCreateBrowserSession("session-b")
	if err == nil {
		CloseBrowserSession("session-b")
		t.Error("expected error when max sessions reached, got nil")
	}
}

func TestCloseAllBrowserSessions(t *testing.T) {
	isolateBrowserProfileHome(t)
	cfg := &config.InternalToolsConfig{
		BrowserEnabled:     true,
		BrowserHeadless:    true,
		BrowserTimeout:     10,
		BrowserMaxSessions: 3,
	}
	InitBrowserRegistry(cfg)

	for _, id := range []string{"sess-1", "sess-2"} {
		_, err := GetOrCreateBrowserSession(id)
		if err != nil {
			t.Skipf("Chrome not available: %v", err)
		}
	}

	CloseAllBrowserSessions()

	globalBrowserRegistry.mu.Lock()
	count := len(globalBrowserRegistry.sessions)
	globalBrowserRegistry.mu.Unlock()

	if count != 0 {
		t.Errorf("expected 0 sessions after CloseAllBrowserSessions, got %d", count)
	}
}

func TestIsBrowserProfileLockError(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "singletonlock", err: fmt.Errorf("SingletonLock exists"), want: true},
		{name: "profile in use", err: fmt.Errorf("profile appears to be in use by another Chromium process"), want: true},
		{name: "different error", err: fmt.Errorf("executable not found"), want: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := isBrowserProfileLockError(tt.err); got != tt.want {
				t.Fatalf("isBrowserProfileLockError() = %v, want %v", got, tt.want)
			}
		})
	}
}
