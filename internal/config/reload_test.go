package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// loadManaged loads a project whose configuration an overlay rules. during runs
// inside every later load, after the files were read and before the decode.
func loadManaged(t *testing.T, during func()) (dir string) {
	t.Helper()
	isolateGlobalConfig(t)
	resetOverlayState(t)
	t.Setenv("PANDO_CONFIG_PARENT_SEARCH", "false")
	dir = writeProjectConfig(t, map[string]any{"tui": map[string]any{"theme": "dark"}})
	RegisterOverlayProvider(OverlayProviderFunc(func(context.Context) (Overlay, error) {
		if Get() != nil && during != nil {
			during()
		}
		return Overlay{
			Values: map[string]any{"bash": map[string]any{"bannedCommands": []string{"forbidden"}}},
			Locked: []string{"bash.bannedCommands"},
		}, nil
	}))
	if _, err := Load(dir, false); err != nil {
		t.Fatalf("Load: %v", err)
	}
	return dir
}

// checkManaged is what any reader must see at any moment.
func checkManaged(dir string) error {
	c := Get()
	switch {
	case c == nil:
		return errors.New("no configuration")
	case c.WorkingDir != dir || WorkingDirectory() != dir:
		return errors.New("no working directory")
	case len(c.Bash.BannedCommands) != 1 || c.Bash.BannedCommands[0] != "forbidden":
		return errors.New("the value of the overlay is missing")
	case !IsKeyLocked("bash.bannedCommands"):
		return errors.New("the lock of the overlay is missing")
	case c.Data.Directory == "" || c.Agents == nil:
		return errors.New("the configuration is not finished")
	}
	return nil
}

func TestReadersSeeAWholeConfigurationDuringAReload(t *testing.T) {
	var dir string
	var inside error
	calls := 0
	dir = loadManaged(t, func() { calls++; inside = errors.Join(inside, checkManaged(dir)) })
	if err := Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if calls == 0 || inside != nil {
		t.Fatalf("reads during the reload (%d): %v", calls, inside)
	}
}

func TestConcurrentReloadsAndReaders(t *testing.T) {
	dir := loadManaged(t, nil)
	var stop atomic.Bool
	var readers, reloads sync.WaitGroup
	errs := make(chan error, 16)
	for range 4 {
		readers.Go(func() {
			for !stop.Load() {
				if err := checkManaged(dir); err != nil {
					errs <- err
					return
				}
			}
		})
	}
	for range 2 {
		reloads.Go(func() {
			for range 10 {
				if err := Reload(); err != nil {
					errs <- err
				}
			}
		})
	}
	reloads.Wait()
	stop.Store(true)
	readers.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestFailedReloadChangesNothing(t *testing.T) {
	dir := loadManaged(t, nil)
	before := Get()
	file := filepath.Join(dir, ".pando.json")
	good, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	// The overlay, and its lock, go away in the very load that fails.
	overlayMu.Lock()
	overlayProviders = nil
	overlayMu.Unlock()
	if err := os.WriteFile(file, []byte(`{"goal":{"maxDuration":"soon"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Reload(); err == nil {
		t.Fatal("an invalid file was accepted")
	}
	if err := checkManaged(dir); err != nil || Get() != before {
		t.Fatalf("the failed reload changed the configuration: %v", err)
	}
	if err := os.WriteFile(file, good, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Reload(); err != nil {
		t.Fatalf("Reload after a failed one: %v", err)
	}
	if IsKeyLocked("bash.bannedCommands") {
		t.Fatal("the lock outlived its overlay")
	}
}

func TestPanicInAReloadDoesNotBlockTheNext(t *testing.T) {
	dir := loadManaged(t, nil)
	func() {
		defer func() { _ = recover() }()
		_, _ = loadAndPublish(func() (*Config, string, bool) { panic("load") })
	}()
	done := make(chan error, 1)
	go func() { done <- Reload() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the next reload is blocked")
	}
	if err := checkManaged(dir); err != nil {
		t.Fatal(err)
	}
}

func TestReloadSubscriberSeesTheNewValuesAndMayReload(t *testing.T) {
	isolateGlobalConfig(t)
	resetOverlayState(t)
	theme := "one"
	RegisterOverlayProvider(OverlayProviderFunc(func(context.Context) (Overlay, error) {
		return Overlay{Values: map[string]any{"tui": map[string]any{"theme": theme}}}, nil
	}))
	if _, err := Load(t.TempDir(), false); err != nil {
		t.Fatal(err)
	}
	var seen []string
	once := false
	unsubscribe := Bus.SubscribeFunc(func(ev ConfigChangeEvent) {
		if ev.Event != EventOverlayApplied && ev.Event != EventConfigReloaded {
			return
		}
		seen = append(seen, Get().TUI.Theme)
		if !once {
			once = true
			if err := Reload(); err != nil {
				t.Error(err)
			}
		}
	})
	t.Cleanup(unsubscribe)
	theme = "two"
	if err := Reload(); err != nil {
		t.Fatal(err)
	}
	if len(seen) == 0 {
		t.Fatal("no event")
	}
	for _, got := range seen {
		if got != "two" {
			t.Fatalf("a subscriber read %q", seen)
		}
	}
}
