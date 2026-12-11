package agent

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/digiogithub/pando/internal/message"
)

// Doom-loop detection. A model that repeats the same call (or keeps hitting the
// same error) gets one <system-update> asking it to change approach; if it
// repeats once more, the run is stopped with a clear message.

// doomLoopThreshold is the number of consecutive identical calls (or identical
// failures) that counts as a loop.
const doomLoopThreshold = 3

type loopVerdict int

const (
	loopOK   loopVerdict = iota // no loop detected
	loopWarn                    // loop detected: tell the model once
	loopStop                    // the model kept looping after the warning
)

// pollingLoopThreshold applies to polling and wait tools: they legitimately
// repeat the same call while a background task makes progress.
const pollingLoopThreshold = 10

// loopGuard tracks the tool calls of a single run.
type loopGuard struct {
	lastKey   string // call signature + result hash of the previous occurrence
	keyCount  int
	threshold int // threshold that applies to lastKey
	lastErr   string
	errCount  int
	warned    bool
}

// isPollingTool reports whether name is a wait/poll style tool exempt from the
// default doom-loop threshold.
func isPollingTool(name string) bool {
	n := strings.ToLower(name)
	switch {
	case strings.Contains(n, "wait"), strings.Contains(n, "status"):
		return true
	case strings.HasSuffix(n, "mesnada_get_task"), strings.HasSuffix(n, "mesnada_get_task_output"),
		strings.HasSuffix(n, "mesnada_list_tasks"), strings.Contains(n, "mesnada_await"):
		return true
	}
	return false
}

func resultSignature(r message.ToolResult) string {
	h := sha256.Sum256([]byte(r.Content))
	return fmt.Sprintf("%t:%x", r.IsError, h[:8])
}

// normalizeToolInput canonicalizes JSON arguments (sorted keys, no whitespace)
// so that cosmetically different but identical calls compare equal.
func normalizeToolInput(input string) string {
	input = strings.TrimSpace(input)
	if input == "" {
		return ""
	}
	var v any
	if err := json.Unmarshal([]byte(input), &v); err != nil {
		return input
	}
	out, err := json.Marshal(v) // map keys are sorted by encoding/json
	if err != nil {
		return input
	}
	return string(out)
}

func toolCallSignature(tc message.ToolCall) string {
	return tc.Name + "\x00" + normalizeToolInput(tc.Input)
}

func errorSignature(name, content string) string {
	content = strings.Join(strings.Fields(content), " ")
	if len(content) > 300 {
		content = content[:300]
	}
	return name + "\x00" + content
}

// observe feeds one step (its tool calls and results) to the guard. A repeat
// counts only when the call (name + normalized args) and its result (content and
// error flag) are identical to the previous occurrence, so polling a changing
// state or re-reading a file after editing it is not a loop. Identical parallel
// calls within one step count once. detail describes the repeated call and is
// only meaningful for loopWarn/loopStop.
func (g *loopGuard) observe(calls []message.ToolCall, results []message.ToolResult) (loopVerdict, string) {
	byID := make(map[string]message.ToolResult, len(results))
	for _, r := range results {
		byID[r.ToolCallID] = r
	}
	if g.threshold == 0 {
		g.threshold = doomLoopThreshold
	}
	var detail string
	seen := map[string]bool{}
	for _, tc := range calls {
		r, ok := byID[tc.ID]
		if !ok {
			g.lastKey, g.keyCount = "", 0 // no result to compare: not a provable repeat
			continue
		}
		key := toolCallSignature(tc) + "\x00" + resultSignature(r)
		if seen[key] {
			continue // identical parallel call in the same step
		}
		seen[key] = true
		threshold := doomLoopThreshold
		if isPollingTool(tc.Name) {
			threshold = pollingLoopThreshold
		}
		if key == g.lastKey {
			g.keyCount++
		} else {
			g.lastKey, g.keyCount, g.threshold = key, 1, threshold
		}
		detail = describeRepeatedCall(tc)
		if r.IsError {
			es := errorSignature(tc.Name, r.Content)
			if es == g.lastErr {
				g.errCount++
			} else {
				g.lastErr, g.errCount = es, 1
			}
			if g.errCount >= threshold {
				detail = fmt.Sprintf("%s, which keeps failing with: %s", detail, truncateForNotice(r.Content, 200))
			}
		} else {
			g.lastErr, g.errCount = "", 0
		}
	}
	looping := g.keyCount >= g.threshold || g.errCount >= doomLoopThreshold
	if !looping {
		if g.keyCount <= 1 && g.errCount == 0 {
			g.warned = false // the model changed approach
		}
		return loopOK, ""
	}
	if !g.warned {
		g.warned = true
		return loopWarn, detail
	}
	if g.keyCount > g.threshold || g.errCount > doomLoopThreshold {
		return loopStop, detail
	}
	return loopOK, ""
}

func describeRepeatedCall(tc message.ToolCall) string {
	return fmt.Sprintf("%s(%s)", tc.Name, truncateForNotice(normalizeToolInput(tc.Input), 200))
}

func truncateForNotice(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

func doomLoopNotice(detail string) string {
	return fmt.Sprintf("The same call has now been made %d times in a row: %s. Repeating it will not give a different result. "+
		"Change approach: try a different tool or different arguments, or stop and explain what is blocking you.", doomLoopThreshold, detail)
}

func doomLoopStopMessage(detail string) string {
	return fmt.Sprintf("Run stopped: the model kept repeating the same call after being told to change approach (%s). "+
		"Rephrase the request or give more direction to continue.", detail)
}
