package config

import (
	"strings"
	"sync"
	"time"
)

// EventRestartRequired is the ConfigChangeEvent.Event value published when an
// overlay changed a setting the process reads only while it starts (CORE-21).
// The new value is in the configuration but does not take effect until the
// next start, so a surface tells the user to restart. ChangedKeys names the
// keys for logs and diagnostics; a user-facing notice need not repeat them.
const EventRestartRequired = "restart_required"

// startupKeyPrefixes are the configuration paths read once, while the host
// builds itself, and never again. Matching is case-insensitive on dotted
// path prefixes, because overlays and the loader do not agree on case.
//
// The list is short on purpose: a key belongs here only when the code that
// reads it runs once per process. A key read on use needs no restart and must
// not be listed, or the notice becomes noise users learn to ignore.
var startupKeyPrefixes = []string{
	// The memory and knowledge store and its embedders are built once
	// (app.New). Both spellings, because the loader accepts the TOML names and
	// the JSON ones. Enrichment and indexing tunables are read on use and are
	// deliberately absent.
	"remembrances.enabled",
	"remembrances.memoryenabled",
	"remembrances.memory_enabled",
	"remembrances.documentembedding",
	"remembrances.document_embedding",
	"remembrances.codeembedding",
	"remembrances.code_embedding",
	"remembrances.usesamemodel",
	"remembrances.use_same_model",
	"extensions.disabled", // which extensions load
	"extensions.entries.", // extension enablement and its own configuration, read at Provision
	"extensions.memory.",  // the memory publisher installed once (startExtensionMemoryHooks)
	// The Lua filter manager and the agent-vcs snapshot service are built once
	// in app.New. The host sandbox, the container runtime, the bash ban list
	// and the tool switches are read on use and deliberately absent.
	"lua.",
	"snapshots.",
}

var restartState struct {
	mu      sync.RWMutex
	started bool
	pending []string
	since   time.Time
}

// MarkStartupComplete records that the host has built every subsystem that
// reads start-up settings. Overlays applied before this call took effect
// directly; a start-up key changed after it needs a restart.
func MarkStartupComplete() {
	restartState.mu.Lock()
	restartState.started = true
	restartState.mu.Unlock()
}

// RestartRequired reports the start-up keys changed since this process
// started, oldest first, and when the first of them changed. An empty list
// means nothing is waiting for a restart.
func RestartRequired() ([]string, time.Time) {
	restartState.mu.RLock()
	defer restartState.mu.RUnlock()
	return append([]string(nil), restartState.pending...), restartState.since
}

// IsStartupKey reports whether a dotted configuration path is read only at
// start-up.
func IsStartupKey(path string) bool {
	p := strings.ToLower(path)
	for _, prefix := range startupKeyPrefixes {
		if strings.HasPrefix(p, prefix) || p+"." == prefix {
			return true
		}
	}
	return false
}

// noteStartupChanges records the start-up keys among changed and publishes
// EventRestartRequired when there are new ones. It does nothing before
// MarkStartupComplete, because until then the host has not read them yet.
func noteStartupChanges(changed []string) {
	restartState.mu.Lock()
	if !restartState.started {
		restartState.mu.Unlock()
		return
	}
	seen := make(map[string]bool, len(restartState.pending))
	for _, k := range restartState.pending {
		seen[k] = true
	}
	var added []string
	for _, k := range changed {
		if IsStartupKey(k) && !seen[k] {
			seen[k] = true
			added = append(added, k)
		}
	}
	if len(added) == 0 {
		restartState.mu.Unlock()
		return
	}
	if len(restartState.pending) == 0 {
		restartState.since = time.Now()
	}
	restartState.pending = append(restartState.pending, added...)
	restartState.mu.Unlock()

	Bus.Publish(ConfigChangeEvent{
		Section:     OverlaySource,
		Event:       EventRestartRequired,
		ChangedKeys: added,
		Source:      OverlaySource,
		Timestamp:   time.Now(),
	})
}

// resetRestartStateForTests clears the restart bookkeeping.
func resetRestartStateForTests() {
	restartState.mu.Lock()
	restartState.started = false
	restartState.pending = nil
	restartState.since = time.Time{}
	restartState.mu.Unlock()
}

// NoteStartupChangesForTests feeds changed keys through the restart
// bookkeeping exactly as a reload does. Tests outside this package use it.
func NoteStartupChangesForTests(changed []string) { noteStartupChanges(changed) }
