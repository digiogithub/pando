package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/digiogithub/pando/internal/caveman"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/learning"
	"github.com/digiogithub/pando/internal/llm/prompt"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/ponytail"
	"github.com/digiogithub/pando/internal/superpowers"
)

// The <system-update> channel
//
// The harness sometimes has something to tell the model that is neither the
// user speaking nor part of the stable system prompt: the todo list changed, a
// mode was switched, project instructions changed on disk, the run is looping. Changing the system prompt for that would invalidate
// the provider's prompt cache for the whole history, so these facts travel as
// deltas in the conversation instead.
//
// Mechanism (the contract providers and the system prompt rely on):
//   - A batch of notices becomes ONE user-role message whose text starts with
//     the literal prefix "<system-update>" and ends with "</system-update>".
//     Providers can recognise it with IsSystemUpdateText / IsSystemUpdateMessage
//     (or the same prefix check) and, where the API supports it, map it to a
//     native mid-conversation system message.
//   - The message is stored in the session DB like any other message, so replay
//     is deterministic and the history is strictly append-only: a notice, once
//     sent, is never edited, moved or deleted. Notices are emitted once (deltas).
//   - Placement: at turn start the message is created right before the new user
//     message; at a step boundary it is appended after the tool results; after a
//     compaction it is created right after the summary message, in the same
//     operation that creates the summary boundary.
//
// The system prompt tells the model that these blocks come from the harness,
// not from the user.

const (
	systemUpdateOpen  = "<system-update>"
	systemUpdateClose = "</system-update>"

	// maxContextFileNoticeChars bounds the content of a changed instruction file
	// echoed in a notice.
	maxContextFileNoticeChars = 6000
)

// SystemUpdateOpenTag is the stable prefix that marks a harness notice message.
const SystemUpdateOpenTag = systemUpdateOpen

// FormatSystemUpdate wraps notices in the <system-update> envelope.
func FormatSystemUpdate(notices []string) string {
	var b strings.Builder
	b.WriteString(systemUpdateOpen)
	for _, n := range notices {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		b.WriteString("\n")
		b.WriteString(n)
	}
	b.WriteString("\n")
	b.WriteString(systemUpdateClose)
	return b.String()
}

// IsSystemUpdateText reports whether text is a harness notice.
func IsSystemUpdateText(text string) bool {
	return message.IsSystemUpdateText(text)
}

// IsSystemUpdateMessage reports whether msg is a user-role harness notice.
func IsSystemUpdateMessage(msg message.Message) bool {
	return msg.IsSystemUpdate()
}

// modeSnapshot is the set of per-session policy modes that can change mid-session.
type modeSnapshot struct {
	Superpowers bool
	Learning    bool
	Caveman     caveman.Mode
	Ponytail    ponytail.Mode
	Persona     string
}

func (m modeSnapshot) entries() map[string]string {
	e := map[string]string{}
	if m.Superpowers {
		e["superpowers"] = "on"
	}
	if m.Learning {
		e["learning"] = "on"
	}
	if m.Caveman.IsActive() {
		e["caveman"] = m.Caveman.String()
	}
	if m.Ponytail.IsActive() {
		e["ponytail"] = m.Ponytail.String()
	}
	if p := strings.TrimSpace(m.Persona); p != "" {
		e["persona"] = p
	}
	return e
}

func modeInstructions(name, variant string) string {
	switch name {
	case "superpowers":
		return superpowers.Instructions()
	case "learning":
		return learning.Instructions()
	case "caveman":
		return caveman.Instructions(caveman.Mode(variant))
	case "ponytail":
		return ponytail.Instructions(ponytail.Mode(variant))
	case "persona":
		// The system prompt keeps the persona the session started with, so a
		// switch has to carry the new persona's instructions itself.
		return personaContentOf(personaManager(), variant)
	}
	return ""
}

func modeLabel(name, variant string) string {
	switch name {
	case "caveman", "ponytail":
		return fmt.Sprintf("%s (%s)", name, variant)
	case "persona":
		return "persona " + variant
	}
	return name
}

// updateInputs is everything collect needs; it is plain data so the notice
// logic is testable without an agent.
type updateInputs struct {
	Now         time.Time
	Todos       []tools.TodoItem
	Modes       modeSnapshot
	ContextFile []prompt.ContextFile
	CheckFiles  bool // context files are only reloaded at turn start
	// FilesUnavailable is set when loading the context files failed: the file
	// diff is skipped for that turn so transient errors yield no notices.
	FilesUnavailable bool
	RunStart         time.Time // zero when not inside a run
	ElapsedStep      time.Duration
	// Restored is the baseline persisted by an earlier process, used instead of
	// seeding from the current state when the session has no baseline in
	// memory: changes since that baseline are then still announced, and
	// notices already delivered are not.
	Restored *persistedBaseline
}

type sessionUpdateState struct {
	seeded     bool
	todoSig    string
	modes      map[string]string
	files      map[string]string // path -> content hash
	elapsedHit int
	goal       string
	// stored is the persisted form of modes/files last written to the store.
	stored string
}

// systemUpdates keeps the per-session baselines notices are computed against.
type systemUpdates struct {
	mu       sync.Mutex
	sessions map[string]*sessionUpdateState
}

var sysUpdates = &systemUpdates{sessions: map[string]*sessionUpdateState{}}

func (s *systemUpdates) state(id string) *sessionUpdateState {
	st := s.sessions[id]
	if st == nil {
		st = &sessionUpdateState{}
		s.sessions[id] = st
	}
	return st
}

// forget drops a session's baselines.
func (s *systemUpdates) forget(id string) {
	s.mu.Lock()
	delete(s.sessions, id)
	s.mu.Unlock()
}

// SetSessionGoal records the goal-mode objective of a session so a reminder can
// be placed right after a compaction summary. An empty objective clears it.
func SetSessionGoal(sessionID, objective string) {
	objective = strings.TrimSpace(objective)
	if objective == "" {
		// Clearing drops the whole entry so finished goals do not accumulate state.
		sysUpdates.forget(sessionID)
		return
	}
	sysUpdates.mu.Lock()
	defer sysUpdates.mu.Unlock()
	sysUpdates.state(sessionID).goal = objective
}

// noteTodoWrite marks the current todo list as already known to the model: the
// model wrote it itself, so repeating it back would be noise.
func (s *systemUpdates) noteTodoWrite(sessionID string, todos []tools.TodoItem) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state(sessionID).todoSig = todoListSignature(todos)
}

func todoListSignature(todos []tools.TodoItem) string {
	var b strings.Builder
	for _, t := range todos {
		b.WriteString(t.Status)
		b.WriteString("|")
		b.WriteString(t.Content)
		b.WriteString("\n")
	}
	return b.String()
}

func formatTodoList(todos []tools.TodoItem) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Current todo list (%d items):", len(todos))
	for _, t := range todos {
		mark := "[ ]"
		switch t.Status {
		case "completed":
			mark = "[x]"
		case "in_progress":
			mark = "[~]"
		}
		fmt.Fprintf(&b, "\n- %s %s", mark, t.Content)
	}
	return b.String()
}

func hashContent(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:8])
}

// collect returns the notices due now and advances the baselines. The first
// call for a session only seeds the baselines: the system prompt already
// reflects the state the session starts in.
func (s *systemUpdates) collect(sessionID string, in updateInputs) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.state(sessionID)

	if in.FilesUnavailable {
		in.CheckFiles = false
	}
	curModes := in.Modes.entries()
	curFiles := map[string]string{}
	fileContent := map[string]string{}
	for _, f := range in.ContextFile {
		curFiles[f.Path] = hashContent(f.Content)
		fileContent[f.Path] = f.Content
	}
	if !st.seeded && in.Restored != nil {
		st.seeded = true
		st.todoSig = todoListSignature(in.Todos)
		st.modes = in.Restored.Modes
		if st.modes == nil {
			st.modes = map[string]string{}
		}
		st.files = in.Restored.Files
	}
	if !st.seeded {
		st.seeded = true
		st.todoSig = todoListSignature(in.Todos)
		st.modes = curModes
		if in.CheckFiles {
			st.files = curFiles
		}
		return nil
	}

	var notices []string

	// (a) todo list changed by someone other than the model.
	if sig := todoListSignature(in.Todos); sig != st.todoSig {
		st.todoSig = sig
		if len(in.Todos) > 0 {
			notices = append(notices, "The todo list was changed outside your own TodoWrite calls.\n"+formatTodoList(in.Todos))
		} else {
			notices = append(notices, "The todo list was cleared.")
		}
	}

	// (c) mode / persona switches.
	notices = append(notices, modeChangeNotices(st.modes, curModes)...)
	st.modes = curModes

	// (d) project instruction files changed on disk since the last check.
	if in.CheckFiles {
		notices = append(notices, fileChangeNotices(st.files, curFiles, fileContent)...)
		st.files = curFiles
	}

	// Context usage is deliberately not reported: compaction is automatic, and
	// a countdown invites the model to wrap up early.

	// (f) wall-time of long runs.
	if in.ElapsedStep > 0 && !in.RunStart.IsZero() {
		if bucket := int(in.Now.Sub(in.RunStart) / in.ElapsedStep); bucket > st.elapsedHit {
			st.elapsedHit = bucket
			notices = append(notices, fmt.Sprintf("This run has been going for %d minutes of wall time.",
				int(in.Now.Sub(in.RunStart).Minutes())))
		}
	}
	return notices
}

// contextFilesUnreadable reports whether a context file the session knew about
// is missing from files for a reason other than being deleted (permission or
// I/O errors, a file replaced mid-write). The loader swallows read errors, so
// without this check a transient failure would surface as a "removed" notice.
//
// restored, when not nil, is the baseline about to be restored from the store.
func (s *systemUpdates) contextFilesUnreadable(sessionID string, files []prompt.ContextFile, restored *persistedBaseline) bool {
	s.mu.Lock()
	var known []string
	if st := s.sessions[sessionID]; st != nil {
		for p := range st.files {
			known = append(known, p)
		}
	}
	s.mu.Unlock()
	if restored != nil {
		for p := range restored.Files {
			known = append(known, p)
		}
	}
	if len(known) == 0 {
		return false
	}
	present := make(map[string]struct{}, len(files))
	for _, f := range files {
		present[f.Path] = struct{}{}
	}
	workDir := ""
	if cfg := config.Get(); cfg != nil {
		workDir = cfg.WorkingDir
	}
	for _, p := range known {
		if _, ok := present[p]; ok {
			continue
		}
		full := p
		if !filepath.IsAbs(full) {
			full = filepath.Join(workDir, filepath.FromSlash(p))
		}
		if _, err := os.ReadFile(full); err != nil && !errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	return false
}

// isSeeded reports whether the session has a baseline in memory.
func (s *systemUpdates) isSeeded(sessionID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.sessions[sessionID]
	return st != nil && st.seeded
}

// pendingBaseline returns the persisted form of the session's mode/file
// baseline when it differs from the one last stored.
func (s *systemUpdates) pendingBaseline(sessionID string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.sessions[sessionID]
	if st == nil || !st.seeded {
		return "", false
	}
	data, err := json.Marshal(persistedBaseline{Modes: st.modes, Files: st.files})
	if err != nil || string(data) == st.stored {
		return "", false
	}
	return string(data), true
}

// markBaselineStored records data as the stored baseline of the session.
func (s *systemUpdates) markBaselineStored(sessionID, data string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.sessions[sessionID]; st != nil {
		st.stored = data
	}
}

// resetRun clears per-run baselines (elapsed buckets).
func (s *systemUpdates) resetRun(sessionID string) {
	s.mu.Lock()
	s.state(sessionID).elapsedHit = 0
	s.mu.Unlock()
}

func modeChangeNotices(prev, cur map[string]string) []string {
	names := map[string]struct{}{}
	for k := range prev {
		names[k] = struct{}{}
	}
	for k := range cur {
		names[k] = struct{}{}
	}
	sorted := make([]string, 0, len(names))
	for k := range names {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)

	var notices []string
	for _, name := range sorted {
		before, had := prev[name]
		after, has := cur[name]
		if had && has && before == after {
			continue
		}
		if had {
			notices = append(notices, fmt.Sprintf(
				"You are no longer in %s. Stop following its instructions; keep following anything the user asked for.",
				modeLabel(name, before)))
		}
		if has {
			n := fmt.Sprintf("Now active: %s.", modeLabel(name, after))
			if text := strings.TrimSpace(modeInstructions(name, after)); text != "" {
				n += "\n" + text
			}
			notices = append(notices, n)
		}
	}
	return notices
}

func fileChangeNotices(prev, cur map[string]string, content map[string]string) []string {
	if prev == nil {
		return nil
	}
	paths := make([]string, 0, len(cur))
	for p := range cur {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var notices []string
	for _, p := range paths {
		old, existed := prev[p]
		if existed && old == cur[p] {
			continue
		}
		verb := "changed on disk"
		if !existed {
			verb = "added"
		}
		text := content[p]
		if len(text) > maxContextFileNoticeChars {
			text = text[:maxContextFileNoticeChars] + "\n[truncated]"
		}
		notices = append(notices, fmt.Sprintf("Project instruction file %s was %s since the session started. Current content:\n%s", p, verb, text))
	}
	var removed []string
	for p := range prev {
		if _, ok := cur[p]; !ok {
			removed = append(removed, p)
		}
	}
	sort.Strings(removed)
	for _, p := range removed {
		notices = append(notices, fmt.Sprintf("Project instruction file %s no longer exists.", p))
	}
	return notices
}

// afterCompaction returns the notices that belong right after a compaction
// summary: the goal reminder (goal mode) and the todo list, which live outside
// the conversation and would otherwise be lost in the summary.
func (s *systemUpdates) afterCompaction(sessionID string, todos []tools.TodoItem, extra ...string) []string {
	// The summary drops earlier nested-instruction notes: show them again on
	// the next touch.
	nestedCtx.forget(sessionID)
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.state(sessionID)
	var notices []string
	if st.goal != "" {
		notices = append(notices, "Current goal (goal mode): "+st.goal)
	}
	if len(todos) > 0 {
		notices = append(notices, formatTodoList(todos))
	}
	st.todoSig = todoListSignature(todos)
	for _, e := range extra {
		if strings.TrimSpace(e) != "" {
			notices = append(notices, e)
		}
	}
	return notices
}

// ---- agent glue ----

func (a *agent) currentModes(ctx context.Context, sessionID string) modeSnapshot {
	return modeSnapshot{
		Superpowers: superpowers.Enabled(sessionID),
		Learning:    learning.Enabled(sessionID),
		Caveman:     CavemanMode(sessionID),
		Ponytail:    PonytailMode(sessionID),
		Persona:     effectiveActivePersona(context.WithValue(ctx, prompt.SessionIDKey, sessionID)),
	}
}

// persistSystemUpdate stores one <system-update> user message for the notices.
// It bypasses createUserMessage on purpose: user-prompt hooks must not rewrite
// harness notices.
func (a *agent) persistSystemUpdate(ctx context.Context, sessionID string, notices []string) (message.Message, bool) {
	if len(notices) == 0 {
		return message.Message{}, false
	}
	msg, err := a.messages.Create(ctx, sessionID, message.CreateMessageParams{
		Role:  message.User,
		Parts: []message.ContentPart{message.TextContent{Text: FormatSystemUpdate(notices)}},
	})
	if err != nil {
		logging.Warn("failed to persist system-update", "sessionID", sessionID, "error", err)
		return message.Message{}, false
	}
	return msg, true
}

// runUpdateContext carries per-run data into notice collection.
type runUpdateContext struct {
	start time.Time
}

// collectSystemUpdates gathers the notices due at this point of the run, plus
// any run-scoped extras (loop warning, last step, completion check). checkFiles
// is true at turn start.
func (a *agent) collectSystemUpdates(ctx context.Context, sessionID string, run runUpdateContext, checkFiles bool, extra ...string) []string {
	in := updateInputs{
		Now:        time.Now(),
		Todos:      tools.GetSessionTodos(sessionID),
		Modes:      a.currentModes(ctx, sessionID),
		CheckFiles: checkFiles,
		RunStart:   run.start,
	}
	if !sysUpdates.isSeeded(sessionID) {
		in.Restored = loadUpdateBaseline(ctx, sessionID)
	}
	if checkFiles {
		in.ContextFile = prompt.LoadContextFilesFromConfig()
		in.FilesUnavailable = sysUpdates.contextFilesUnreadable(sessionID, in.ContextFile, in.Restored)
	}
	if agentCfg, ok := agentConfig(a.agentName); ok && agentCfg.ElapsedNoticeMinutes > 0 {
		in.ElapsedStep = time.Duration(agentCfg.ElapsedNoticeMinutes) * time.Minute
	}
	notices := sysUpdates.collect(sessionID, in)
	// Persist the advanced baseline before the notices are stored: a restart
	// in between loses at most this batch instead of repeating it.
	if data, changed := sysUpdates.pendingBaseline(sessionID); changed && saveUpdateBaseline(ctx, sessionID, data) {
		sysUpdates.markBaselineStored(sessionID, data)
	}
	for _, e := range extra {
		if strings.TrimSpace(e) != "" {
			notices = append(notices, e)
		}
	}
	return notices
}

// appendSystemUpdates persists due notices as one message and appends it to
// history. It returns history unchanged when nothing is due.
func (a *agent) appendSystemUpdates(ctx context.Context, sessionID string, history []message.Message, run runUpdateContext, checkFiles bool, extra ...string) []message.Message {
	notices := a.collectSystemUpdates(ctx, sessionID, run, checkFiles, extra...)
	if msg, ok := a.persistSystemUpdate(ctx, sessionID, notices); ok {
		return append(history, msg)
	}
	return history
}

// persistPostCompactionUpdate creates the goal/todo/subagents reminder right after a
// compaction summary, in the same operation that sets the summary boundary.
func (a *agent) persistPostCompactionUpdate(ctx context.Context, sessionID string) {
	notices := sysUpdates.afterCompaction(sessionID, tools.GetSessionTodos(sessionID), a.subagentsSection(sessionID))
	a.persistSystemUpdate(ctx, sessionID, notices)
}
