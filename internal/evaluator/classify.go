package evaluator

import (
	"regexp"
	"strings"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/prompt"
	"github.com/digiogithub/pando/internal/message"
)

// compiledPattern holds a pre-compiled regex and its associated task type.
type compiledPattern struct {
	re       *regexp.Regexp
	taskType string
}

// compileTaskPatterns compiles EvaluatorConfig.TaskPatterns into ready-to-use regexes.
// Patterns that fail to compile are silently skipped.
func compileTaskPatterns(patterns []config.TaskPatternConfig) []compiledPattern {
	out := make([]compiledPattern, 0, len(patterns))
	for _, p := range patterns {
		re, err := regexp.Compile(`(?i)` + p.Pattern)
		if err != nil {
			continue
		}
		out = append(out, compiledPattern{re: re, taskType: p.TaskType})
	}
	return out
}

// ClassifyTask returns a task type label from the user's first message.
// It uses compiled patterns from config, evaluated in order; first match wins.
// Returns "general" if no pattern matches or the text is empty.
func (s *EvaluatorService) ClassifyTask(text string) string {
	if s == nil || text == "" {
		return "general"
	}
	lower := strings.ToLower(text)
	for _, cp := range s.taskPatterns {
		if cp.re.MatchString(lower) {
			return cp.taskType
		}
	}
	return "general"
}

// taskTypes returns the task labels the classifier can produce, in pattern
// order, plus "general". The judge must answer with one of them so a learned
// rule is filed under a task type that injection actually looks up.
func (s *EvaluatorService) taskTypes() []string {
	if s == nil || len(s.taskPatterns) == 0 {
		return append([]string(nil), defaultTaskTypes...)
	}
	seen := map[string]bool{}
	var out []string
	for _, cp := range s.taskPatterns {
		t := strings.ToLower(strings.TrimSpace(cp.taskType))
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	if !seen["general"] {
		out = append(out, "general")
	}
	return out
}

// normalizeTaskType maps the judge's task label onto the classifier taxonomy:
// a known label is kept, anything else is replaced by the classifier's label
// for the session's first user message (the label injection will use).
func (s *EvaluatorService) normalizeTaskType(judged string, msgs []message.Message) string {
	judged = strings.ToLower(strings.TrimSpace(judged))
	for _, t := range s.taskTypes() {
		if t == judged {
			return judged
		}
	}
	for i := range msgs {
		if isUserTurn(&msgs[i]) {
			// Same text the prompt builder classifies for injection.
			return s.ClassifyTask(prompt.ClassificationText(msgs[i].Content().String()))
		}
	}
	return "general"
}
