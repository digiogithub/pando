package agent

import (
	"encoding/json"
	"strings"
	"sync"

	"github.com/digiogithub/pando/internal/config"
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
// session (reset after a compaction, whose summary drops the note).

// nestedContextTracker remembers, per session, which nested instruction files
// were already shown to the model.
type nestedContextTracker struct {
	mu       sync.Mutex
	sessions map[string]map[string]struct{}
}

var nestedCtx = &nestedContextTracker{sessions: make(map[string]map[string]struct{})}

// claim marks path as injected for the session and reports whether it was new.
func (t *nestedContextTracker) claim(sessionID, path string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	set := t.sessions[sessionID]
	if set == nil {
		set = make(map[string]struct{})
		t.sessions[sessionID] = set
	}
	if _, ok := set[path]; ok {
		return false
	}
	set[path] = struct{}{}
	return true
}

// forget drops a session's injected set (session deleted or compacted).
func (t *nestedContextTracker) forget(sessionID string) {
	t.mu.Lock()
	delete(t.sessions, sessionID)
	t.mu.Unlock()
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
			if !nestedCtx.claim(sessionID, f.AbsPath) {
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
