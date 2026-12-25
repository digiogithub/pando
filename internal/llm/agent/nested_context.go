package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/db"
	"github.com/digiogithub/pando/internal/llm/prompt"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/message"
)

// Nested instruction files (Codex-style AGENTS.md per subtree).
//
// The root project instruction files are part of the frozen system prompt.
// Instruction files that live in subdirectories are loaded on demand instead:
// the first time in a session the model views, edits, writes or patches a file
// under such a directory, the file's content is appended to that tool result
// as a <system-reminder> note. The system prompt never changes, so the
// provider's prompt cache stays valid. Each file is injected at most once per
// session, or again once its content changed (reset after a compaction or
// summary, which drops the note).

// nestedContextTracker remembers, per session, which nested instruction files
// were already shown to the model and the hash of the content shown.
//
// The set is mirrored to the database (session_nested_context_files) when the
// wired FrozenPromptStore also implements NestedContextStore, so a restart or a
// resumed session (TUI, WebUI, ACP session/load) does not inject a file the
// history already carries. The memory copy is authoritative while the process
// runs; the database is read once per session, on first use. A compaction or
// summary clears both (the summary drops the earlier notes, so re-injecting is
// correct), and the rows go away with their session (ON DELETE CASCADE). Store
// errors are logged and ignored: the worst case is one duplicate injection.
//
// owners records, in memory only, which tool call carried the latest note of
// each file. When client-side tool-result clearing (context_budget.go) replaces
// that result with a placeholder, the note leaves the context and forgetCleared
// drops the file so the next touch injects it again.
type nestedContextTracker struct {
	mu       sync.Mutex
	sessions map[string]map[string]string // session -> abs path -> content hash
	owners   map[string]map[string]string // session -> abs path -> tool call id
}

var nestedCtx = &nestedContextTracker{
	sessions: make(map[string]map[string]string),
	owners:   make(map[string]map[string]string),
}

// NestedContextStore persists the nested instruction files injected per
// session. *db.Queries implements it; it is picked up from the store passed to
// SetFrozenPromptStore.
type NestedContextStore interface {
	ListSessionNestedContextFiles(ctx context.Context, sessionID string) ([]db.SessionNestedContextFile, error)
	UpsertSessionNestedContextFile(ctx context.Context, arg db.UpsertSessionNestedContextFileParams) error
	DeleteSessionNestedContextFile(ctx context.Context, arg db.DeleteSessionNestedContextFileParams) error
	DeleteSessionNestedContextFiles(ctx context.Context, sessionID string) error
}

func withNestedContextStore(op, sessionID string, fn func(context.Context, NestedContextStore) error) bool {
	s, ok := currentFrozenPromptStore().(NestedContextStore)
	if !ok || s == nil || sessionID == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), promptStoreTimeout)
	defer cancel()
	if err := fn(ctx, s); err != nil {
		logging.Debug("nested context store", "op", op, "sessionID", sessionID, "error", err)
		return false
	}
	return true
}

// nestedContentHash identifies the injected content of a nested file.
func nestedContentHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// load reads the session's injected set from the store on first use. The
// caller must not hold t.mu.
func (t *nestedContextTracker) load(sessionID string) {
	t.mu.Lock()
	_, ok := t.sessions[sessionID]
	t.mu.Unlock()
	if ok {
		return
	}
	loaded := make(map[string]string)
	withNestedContextStore("list", sessionID, func(ctx context.Context, s NestedContextStore) error {
		rows, err := s.ListSessionNestedContextFiles(ctx, sessionID)
		for _, r := range rows {
			loaded[r.AbsPath] = r.ContentHash
		}
		return err
	})
	t.mu.Lock()
	if _, ok := t.sessions[sessionID]; !ok { // not loaded concurrently
		t.sessions[sessionID] = loaded
	}
	t.mu.Unlock()
}

// claim marks path (with its content hash) as injected for the session by the
// tool call callID and reports whether it was new: never injected, or injected
// with other content.
func (t *nestedContextTracker) claim(sessionID, path, hash, callID string) bool {
	t.load(sessionID)
	t.mu.Lock()
	set := t.sessions[sessionID]
	if set == nil { // forgotten since load
		set = make(map[string]string)
		t.sessions[sessionID] = set
	}
	if prev, ok := set[path]; ok && prev == hash {
		t.mu.Unlock()
		return false
	}
	set[path] = hash
	if callID != "" {
		owners := t.owners[sessionID]
		if owners == nil {
			owners = make(map[string]string)
			t.owners[sessionID] = owners
		}
		owners[path] = callID
	}
	t.mu.Unlock()
	withNestedContextStore("upsert", sessionID, func(ctx context.Context, s NestedContextStore) error {
		return s.UpsertSessionNestedContextFile(ctx, db.UpsertSessionNestedContextFileParams{
			SessionID: sessionID, AbsPath: path, ContentHash: hash,
		})
	})
	return true
}

// forget drops a session's injected set, in memory and in the store (session
// deleted, compacted or summarized).
func (t *nestedContextTracker) forget(sessionID string) {
	t.mu.Lock()
	delete(t.sessions, sessionID)
	delete(t.owners, sessionID)
	t.mu.Unlock()
	withNestedContextStore("delete", sessionID, func(ctx context.Context, s NestedContextStore) error {
		return s.DeleteSessionNestedContextFiles(ctx, sessionID)
	})
}

// forgetCleared is called when the result of tool call callID was replaced by a
// placeholder: the nested notes it carried left the context, so their files
// are forgotten (memory and store) and the next touch injects them again. The
// files are those whose latest note this call carried; when the call is not
// known (the process restarted since), the note text in content is parsed and
// only files with no known carrier are forgotten, so a file re-injected later
// by a still-visible result is never duplicated. workDir resolves the note's
// root-relative paths. It returns the forgotten absolute paths.
func (t *nestedContextTracker) forgetCleared(sessionID, callID, content, workDir string) []string {
	if sessionID == "" || callID == "" {
		return nil
	}
	t.load(sessionID)
	var drop []string
	t.mu.Lock()
	set := t.sessions[sessionID]
	owners := t.owners[sessionID]
	for path, owner := range owners {
		if owner == callID {
			drop = append(drop, path)
		}
	}
	if len(drop) == 0 && len(set) > 0 && workDir != "" {
		if root, err := filepath.Abs(workDir); err == nil {
			for _, rel := range prompt.ParseNestedContextNotePaths(content) {
				abs := filepath.Join(filepath.Clean(root), filepath.FromSlash(rel))
				if _, injected := set[abs]; !injected {
					continue
				}
				if _, owned := owners[abs]; owned {
					continue
				}
				drop = append(drop, abs)
			}
		}
	}
	for _, path := range drop {
		delete(set, path)
		delete(owners, path)
	}
	t.mu.Unlock()
	for _, path := range drop {
		withNestedContextStore("delete-one", sessionID, func(ctx context.Context, s NestedContextStore) error {
			return s.DeleteSessionNestedContextFile(ctx, db.DeleteSessionNestedContextFileParams{
				SessionID: sessionID, AbsPath: path,
			})
		})
	}
	return drop
}

// nestedContextTargets returns the files a successful tool call touched, for
// the tools that trigger nested instruction loading (view, edit, write, patch
// and their aliases). Search tools (glob, grep, ...) are not triggers.
func nestedContextTargets(call message.ToolCall, resp tools.ToolResponse) []string {
	if resp.IsError {
		return nil
	}
	switch tools.ResolveToolAlias(call.Name) {
	case tools.ViewToolName, tools.EditToolName, tools.WriteToolName:
		var p struct {
			FilePath string `json:"file_path"`
		}
		if err := json.Unmarshal([]byte(call.Input), &p); err != nil || strings.TrimSpace(p.FilePath) == "" {
			return nil
		}
		return []string{p.FilePath}
	case tools.PatchToolName:
		var md tools.PatchResponseMetadata
		if resp.Metadata == "" || json.Unmarshal([]byte(resp.Metadata), &md) != nil {
			return nil
		}
		return md.FilesChanged
	}
	return nil
}

// nestedContextNote returns the note to append to a tool result, or "" when
// nothing new applies. cfg nil means the active configuration.
func nestedContextNote(cfg *config.Config, sessionID string, call message.ToolCall, resp tools.ToolResponse) string {
	if cfg == nil {
		cfg = config.Get()
	}
	if cfg == nil || !cfg.NestedContextFilesEnabled() || sessionID == "" {
		return ""
	}
	targets := nestedContextTargets(call, resp)
	if len(targets) == 0 {
		return ""
	}
	var fresh []prompt.NestedContextFile
	for _, target := range targets {
		for _, f := range prompt.FindNestedContextFiles(cfg.WorkingDir, target, cfg.ContextPaths) {
			if !nestedCtx.claim(sessionID, f.AbsPath, nestedContentHash(f.Content), call.ID) {
				continue
			}
			if f.Truncated {
				logging.Warn("nested instruction file truncated",
					"path", f.Path, "size", f.Size, "limit", prompt.MaxNestedContextFileBytes)
			}
			fresh = append(fresh, f)
		}
	}
	return prompt.FormatNestedContextNote(fresh)
}
