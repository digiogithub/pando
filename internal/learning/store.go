package learning

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/digiogithub/pando/internal/config"
)

// stateFileName is the file, under the data directory, that persists which
// sessions have Learning mode enabled.
const stateFileName = "learning_sessions.json"

// maxPersistedSessions bounds the file: the oldest enablements are dropped.
const maxPersistedSessions = 256

// loaded marks the sessions whose persisted state was already consulted (or
// set) in this process, so Enabled reads the file at most once per session.
var loaded sync.Map // map[string]struct{}

// fileMu serialises read-modify-write of the state file within the process.
var fileMu sync.Mutex

// statePathOverride, when set, replaces the configured path (tests).
var statePathOverride string

// statePath returns the state file path, or "" when no data directory is
// configured (persistence is then off and the mode is process-bounded).
func statePath() string {
	if statePathOverride != "" {
		return statePathOverride
	}
	cfg := config.Get()
	if cfg == nil || cfg.Data.Directory == "" {
		return ""
	}
	dir := cfg.Data.Directory
	if !filepath.IsAbs(dir) && cfg.WorkingDir != "" {
		dir = filepath.Join(cfg.WorkingDir, dir)
	}
	return filepath.Join(dir, stateFileName)
}

// readState returns session id -> unix time the mode was enabled.
func readState(path string) map[string]int64 {
	out := map[string]int64{}
	raw, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	return out
}

func persistedEnabled(sessionID string) bool {
	path := statePath()
	if path == "" {
		return false
	}
	fileMu.Lock()
	defer fileMu.Unlock()
	_, ok := readState(path)[sessionID]
	return ok
}

// persist records (or clears) a session's mode in the state file. Failures are
// logged and otherwise ignored: the in-memory state stays authoritative.
func persist(sessionID string, enabled bool) {
	path := statePath()
	if path == "" {
		return
	}
	fileMu.Lock()
	defer fileMu.Unlock()
	state := readState(path)
	_, had := state[sessionID]
	if enabled == had {
		return
	}
	if enabled {
		state[sessionID] = time.Now().Unix()
		if len(state) > maxPersistedSessions {
			ids := make([]string, 0, len(state))
			for id := range state {
				ids = append(ids, id)
			}
			sort.Slice(ids, func(i, j int) bool { return state[ids[i]] < state[ids[j]] })
			for _, id := range ids[:len(state)-maxPersistedSessions] {
				delete(state, id)
			}
		}
	} else {
		delete(state, sessionID)
	}
	if err := writeState(path, state); err != nil {
		slog.Warn("learning: persist session mode failed", "path", path, "err", err)
	}
}

func writeState(path string, state map[string]int64) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".learning-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}
