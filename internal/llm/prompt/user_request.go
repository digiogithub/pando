package prompt

import (
	"strings"
	"sync"
)

// Goal-mode prompt headers. The goal runner (internal/llm/agent) stores its
// prompts as ordinary user messages; these headers are what tells them apart
// from text the user typed, so the evaluator and the task classifier can treat
// them as harness-generated. They live here because both the agent and the
// evaluator import this package.
const (
	// GoalInitialPromptHeader starts the prompt that opens a /goal run. It
	// carries the user's objective (a real request) wrapped in instructions.
	GoalInitialPromptHeader = "# Goal Mode Instructions"
	// GoalContinuationPromptHeader starts every later /goal iteration prompt.
	// Those turns are synthetic: nobody typed them.
	GoalContinuationPromptHeader = "# Goal Mode — Iteration "

	goalObjectiveHeading = "## Your Objective"
)

// IsSyntheticUserText reports whether a user-role message text was generated
// by the harness rather than typed by the user: a goal continuation prompt.
// <system-update> notices are covered separately by message.IsSystemUpdateText.
// Synthetic turns must not count as user turns or as corrections.
func IsSyntheticUserText(text string) bool {
	return strings.HasPrefix(strings.TrimSpace(text), GoalContinuationPromptHeader)
}

// IsGoalInitialPrompt reports whether text is the prompt that opens a /goal
// run. It counts as a user turn (it carries the objective) but its instruction
// boilerplate must not be read as a correction.
func IsGoalInitialPrompt(text string) bool {
	return strings.HasPrefix(strings.TrimSpace(text), GoalInitialPromptHeader)
}

// ClassificationText returns the part of a user message the task classifier
// should read: the objective of a goal prompt (its boilerplate would match
// any pattern), "" for synthetic turns, and the text itself otherwise.
func ClassificationText(text string) string {
	t := strings.TrimSpace(text)
	switch {
	case IsSyntheticUserText(t):
		return ""
	case IsGoalInitialPrompt(t):
		i := strings.Index(t, goalObjectiveHeading)
		if i < 0 {
			return ""
		}
		rest := t[i+len(goalObjectiveHeading):]
		if j := strings.Index(rest, "\n## "); j >= 0 {
			rest = rest[:j]
		}
		return strings.TrimSpace(rest)
	}
	return t
}

// maxCachedTaskTypes bounds the per-session task type cache; a wholesale reset
// is harmless because the injected skill set is frozen by the evaluator.
const maxCachedTaskTypes = 512

// sessionTaskTypes freezes the task type of a session on its first prompt
// build, so a rebuild (model switch, compaction, restart of the builder with a
// later message) classifies the same way and the prompt bytes cannot move.
var sessionTaskTypes = struct {
	sync.Mutex
	m map[string]string
}{m: make(map[string]string)}

// sessionTaskType returns the frozen task type of sessionID, computing it with
// classify on the first call that has a request to classify.
func sessionTaskType(sessionID, request string, classify func(string) string) string {
	text := ClassificationText(request)
	if sessionID == "" {
		return classify(text)
	}
	sessionTaskTypes.Lock()
	defer sessionTaskTypes.Unlock()
	if t, ok := sessionTaskTypes.m[sessionID]; ok {
		return t
	}
	t := classify(text)
	if text == "" {
		// Nothing to classify yet (e.g. a harness notice opened the session):
		// do not freeze the fallback label.
		return t
	}
	if len(sessionTaskTypes.m) >= maxCachedTaskTypes {
		sessionTaskTypes.m = make(map[string]string)
	}
	sessionTaskTypes.m[sessionID] = t
	return t
}

// ForgetSessionTaskType drops the frozen task type of a session (tests, or a
// caller that deliberately rebuilds a session from scratch).
func ForgetSessionTaskType(sessionID string) {
	sessionTaskTypes.Lock()
	delete(sessionTaskTypes.m, sessionID)
	sessionTaskTypes.Unlock()
}
