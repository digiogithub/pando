package config

import (
	"testing"
	"time"
)

func TestIsStartupKey(t *testing.T) {
	for path, want := range map[string]bool{
		"Remembrances.MemoryEnabled":                  true,
		"remembrances.memory_enabled":                 true,
		"Remembrances.DocumentEmbeddingBaseURL":       true,
		"Remembrances.ContextEnrichmentKBResults":     false,
		"Extensions.Memory.Scopes":                    true,
		"Extensions.Disabled":                         true,
		"Extensions.Entries.memsync.alchemai.Enabled": true,
		"TUI.Theme":         false,
		"extensions.memory": true,
		"Lua.Enabled":       true,
		"snapshots.enabled": true,
		"lua":               true,
		// Read on use: a change needs no restart.
		"Sandbox.Network":            false,
		"Container.runtime":          false,
		"Bash.BannedCommands":        false,
		"InternalTools.FetchEnabled": false,
	} {
		if got := IsStartupKey(path); got != want {
			t.Errorf("IsStartupKey(%q) = %v, want %v", path, got, want)
		}
	}
}

// TestRestartRequiredOnlyAfterStartup covers CORE-21: a start-up key an
// overlay sets while the host starts takes effect directly; the same key
// changed afterwards is announced once, and other keys never are.
func TestRestartRequiredOnlyAfterStartup(t *testing.T) {
	resetRestartStateForTests()
	t.Cleanup(resetRestartStateForTests)
	ch := make(chan ConfigChangeEvent, 8)
	Bus.Subscribe(ch)
	t.Cleanup(func() { Bus.Unsubscribe(ch) })

	noteStartupChanges([]string{"Remembrances.MemoryEnabled"})
	if keys, _ := RestartRequired(); len(keys) != 0 {
		t.Fatalf("restart required before start-up completed: %v", keys)
	}

	MarkStartupComplete()
	noteStartupChanges([]string{"TUI.Theme"})
	noteStartupChanges([]string{"Remembrances.MemoryEnabled", "TUI.Theme"})
	noteStartupChanges([]string{"Remembrances.MemoryEnabled"})

	keys, since := RestartRequired()
	if len(keys) != 1 || keys[0] != "Remembrances.MemoryEnabled" || since.IsZero() {
		t.Fatalf("RestartRequired = %v, %v; want the one start-up key", keys, since)
	}
	var events []ConfigChangeEvent
	deadline := time.After(time.Second)
	for len(events) < 1 {
		select {
		case ev := <-ch:
			if ev.Event == EventRestartRequired {
				events = append(events, ev)
			}
		case <-deadline:
			t.Fatal("no restart_required event")
		}
	}
	select {
	case ev := <-ch:
		if ev.Event == EventRestartRequired {
			t.Errorf("a second restart_required for the same key: %+v", ev)
		}
	case <-time.After(50 * time.Millisecond):
	}
}
