package agent

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/session/history"
)

// Context strategies (agents.<name>.contextStrategy). A compaction boundary is
// always an appended message referenced by session.SummaryMessageID, so the
// stored history stays append-only whatever the strategy.
//
//   - compact: the LLM summary (default).
//   - recall:  no summarizer call; a deterministic checkpoint plus a verbatim
//     tail of the most recent messages. Falls back to compact when no safe tail
//     can be chosen.
//   - hybrid:  a lean LLM summary plus the checkpoint sections.

const (
	sessionHistoryToolName = "session_history"

	// recoveryFooter points the model at the session_history tool. Its text is
	// part of the shared contract with the session-history workstream.
	recoveryFooter = "Earlier messages of this session were compacted out of your context but are stored. " +
		"To recover exact details (paths, errors, decisions, user wording), call session_history with a query, " +
		"then read around a hit with session_history(message_id=..., direction=\"around\"). Do not guess at lost specifics."

	checkpointIntro = "Context checkpoint."

	maxAnchorItems        = 60
	maxAnchorErrorChars   = 160
	maxUserRequestChars   = 600
	maxUserRequestsChars  = 4000
	maxLastAssistantChars = 1500
	maxScanChars          = 8000 // per tool result / tool input scanned for anchors
	maxEditedFilesListed  = 40

	// The verbatim tail targets recallTailFraction of the context window and is
	// refused (falling back to compact) above recallTailHardFraction.
	recallTailFraction     = 0.15
	recallTailHardFraction = 0.5
)

// contextStrategy returns the effective strategy of this agent.
func (a *agent) contextStrategy() string {
	cfg := config.Get()
	if cfg == nil {
		return config.ContextStrategyCompact
	}
	agentCfg, _ := agentConfig(a.agentName)
	return config.ResolveContextStrategy(cfg.ContextStrategy, agentCfg)
}

// hasSessionHistoryTool reports whether the agent can call session_history.
func (a *agent) hasSessionHistoryTool() bool {
	for _, t := range a.tools {
		if t != nil && t.Info().Name == sessionHistoryToolName {
			return true
		}
	}
	return false
}

// ---- boundary resolution ----

// checkpointTail returns the tail id of an assistant checkpoint message and
// its text without the marker. Only an assistant message whose trimmed text
// ends with the marker line qualifies; anything else (user text or tool output
// quoting the marker, a marker mid-text) is left alone.
func checkpointTail(m message.Message) (tailID, stripped string) {
	if m.Role != message.Assistant {
		return "", ""
	}
	return history.SplitTailMarker(m.Content().Text)
}

func hasTailMarker(m message.Message) bool {
	id, _ := checkpointTail(m)
	return id != ""
}

func withText(m message.Message, text string) message.Message {
	parts := make([]message.ContentPart, len(m.Parts))
	copy(parts, m.Parts)
	for i, p := range parts {
		if _, ok := p.(message.TextContent); ok {
			parts[i] = message.TextContent{Text: text}
			break
		}
	}
	m.Parts = parts
	return m
}

// activeMessages returns the messages the model sees after the session's
// compaction boundary, without sanitizing: the boundary message (marker
// stripped), the verbatim tail it points at (recall strategy) and everything
// created after it. The input slice is never modified. ok is false when there
// is no boundary or it is not in msgs.
func activeMessages(msgs []message.Message, summaryID string) (active []message.Message, ok bool) {
	if summaryID == "" {
		return msgs, false
	}
	idx := -1
	for i, m := range msgs {
		if m.ID == summaryID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return msgs, false
	}
	head := msgs[idx]
	tailID, stripped := checkpointTail(head)
	if tailID != "" {
		head = withText(head, stripped)
	}
	var lead []message.Message // messages before the boundary that stay in context
	if tailID != "" {
		lead = tailBefore(msgs, idx, tailID)
	}
	out := make([]message.Message, 0, len(lead)+len(msgs)-idx)
	out = append(out, head)
	out = append(out, lead...)
	out = append(out, msgs[idx+1:]...)
	return out, true
}

// tailBefore returns the verbatim tail a checkpoint at msgs[idx] points at. If
// the tail message is missing (deleted) or not before the boundary, it logs the
// problem and keeps everything since the previous checkpoint (or the whole
// history before the boundary), so the latest user message is never lost.
func tailBefore(msgs []message.Message, idx int, tailID string) []message.Message {
	from := -1
	for i := 0; i < idx; i++ {
		if msgs[i].ID == tailID {
			from = i
			break
		}
	}
	prefix := []message.Message(nil)
	if from < 0 {
		logging.Warn("recall checkpoint tail message not found before the boundary; keeping the previous messages", "tail_id", tailID, "boundary_id", msgs[idx].ID)
		from = 0
		for i := idx - 1; i >= 0; i-- {
			if hasTailMarker(msgs[i]) {
				_, stripped := checkpointTail(msgs[i])
				prefix = append(prefix, withText(msgs[i], stripped))
				from = i + 1
				break
			}
		}
	}
	out := prefix
	for _, m := range msgs[from:idx] {
		if hasTailMarker(m) { // an older checkpoint inside the range
			continue
		}
		out = append(out, m)
	}
	return out
}

// ---- extraction ----

var (
	reURL        = regexp.MustCompile(`https?://[^\s"'<>)\]]+`)
	rePath       = regexp.MustCompile(`(?:^|[^\w./@~+-])((?:\.{0,2}/|~/)?(?:[\w@+-][\w.@+-]*/)+[\w@+-][\w.@+-]*\.[A-Za-z][A-Za-z0-9]{0,7})\b`)
	reSHA        = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
	reRef        = regexp.MustCompile(`(?:^|[^\w&/#])(#\d{1,6})\b`)
	reErrLine    = regexp.MustCompile(`(?i)\b(?:error|panic|fatal):|\b[A-Za-z]*Exception\b`)
	reTestName   = regexp.MustCompile(`\b(Test[A-Z][A-Za-z0-9_]*|test_[a-z0-9_]+)\b`)
	reCfgKey     = regexp.MustCompile("`([A-Za-z_][\\w.-]{2,79})`")
	reCamel      = regexp.MustCompile(`[a-z][A-Z]`)
	reListPrefix = regexp.MustCompile(`^[-*>\s]+`)
	rePatchHdr   = regexp.MustCompile(`(?m)^\*\*\* (?:Update|Add|Delete) File:\s*(\S.*)$|^\+\+\+ b/(\S+)`)
)

type anchor struct{ cat, val string }

var anchorCategories = []string{"Files", "URLs", "Commits", "Refs", "Errors", "Tests", "Config keys"}

func hasHexMix(s string) bool {
	digit, letter := false, false
	for _, r := range s {
		if r >= '0' && r <= '9' {
			digit = true
		} else {
			letter = true
		}
	}
	return digit && letter
}

func capString(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	// Cut on a rune boundary.
	cut := n
	for cut > 0 && !isRuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// scanText returns the text of a message worth scanning for anchors: text,
// tool call inputs and (capped) tool results. Harness notices are skipped.
func scanText(m message.Message) string {
	if m.IsSystemUpdate() {
		return ""
	}
	var b strings.Builder
	b.WriteString(m.Content().Text)
	for _, tc := range m.ToolCalls() {
		b.WriteString("\n")
		b.WriteString(capString(tc.Input, maxScanChars))
	}
	for _, tr := range m.ToolResults() {
		b.WriteString("\n")
		b.WriteString(capString(tr.Content, maxScanChars))
	}
	return b.String()
}

func extractAnchors(text string) []anchor {
	var out []anchor
	add := func(cat, v string) { out = append(out, anchor{cat, v}) }
	for _, u := range reURL.FindAllString(text, -1) {
		add("URLs", strings.TrimRight(u, ".,;:"))
	}
	noURL := reURL.ReplaceAllString(text, " ")
	for _, m := range rePath.FindAllStringSubmatch(noURL, -1) {
		add("Files", m[1])
	}
	for _, s := range reSHA.FindAllString(noURL, -1) {
		if hasHexMix(s) {
			add("Commits", s)
		}
	}
	for _, m := range reRef.FindAllStringSubmatch(noURL, -1) {
		add("Refs", m[1])
	}
	for _, line := range strings.Split(noURL, "\n") {
		if reErrLine.MatchString(line) {
			line = reListPrefix.ReplaceAllString(line, "")
			if l := capString(line, maxAnchorErrorChars); l != "" {
				add("Errors", l)
			}
		}
	}
	for _, s := range reTestName.FindAllString(noURL, -1) {
		add("Tests", s)
	}
	for _, m := range reCfgKey.FindAllStringSubmatch(noURL, -1) {
		k := m[1]
		if strings.Contains(k, ".") || strings.Contains(k, "_") || reCamel.MatchString(k) || (strings.ToUpper(k) == k && len(k) >= 4) {
			add("Config keys", k)
		}
	}
	// Most recent mention first within a message.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

const anchorIndexHeading = "## Anchor index"

// previousAnchors parses the "Anchor index" section of an earlier checkpoint
// (most recent first). ok is false when m carries no such section.
func previousAnchors(m message.Message) ([]anchor, bool) {
	if m.Role == message.User && !m.IsSystemUpdate() && len(m.ToolResults()) == 0 {
		return nil, false // real user text that quotes the heading is not a checkpoint
	}
	if m.Role == message.Tool {
		return nil, false
	}
	text := m.Content().Text
	i := strings.Index(text, anchorIndexHeading+"\n")
	if i < 0 || (i > 0 && text[i-1] != '\n') {
		return nil, false
	}
	lines := strings.Split(text[i+len(anchorIndexHeading)+1:], "\n")
	var out []anchor
	cat := ""
	for n, l := range lines {
		if n == 0 { // intro sentence
			continue
		}
		switch {
		case strings.HasPrefix(l, "  - ") && cat == "Errors":
			out = append(out, anchor{"Errors", strings.TrimSpace(l[4:])})
		case strings.HasPrefix(l, "- "):
			c, rest, found := strings.Cut(l[2:], ":")
			if !found {
				return out, true
			}
			cat = c
			valid := false
			for _, ac := range anchorCategories {
				valid = valid || ac == c
			}
			if !valid {
				return out, true
			}
			if c == "Errors" {
				continue
			}
			for _, v := range strings.Split(rest, ", ") {
				if v = strings.TrimSpace(v); v != "" {
					out = append(out, anchor{c, v})
				}
			}
		default:
			return out, true
		}
	}
	return out, true
}

// buildAnchorIndex renders the "Anchor index" section for a region (oldest
// first), most recent identifiers first, deduplicated and capped.
func buildAnchorIndex(region []message.Message) string {
	seen := map[string]bool{}
	var picked []anchor
	for i := len(region) - 1; i >= 0 && len(picked) < maxAnchorItems; i-- {
		var found []anchor
		if prev, ok := previousAnchors(region[i]); ok {
			found = prev // an earlier checkpoint: carry its anchors over, do not rescan its text
		} else {
			found = extractAnchors(scanText(region[i]))
		}
		for _, a := range found {
			if seen[a.val] {
				continue
			}
			seen[a.val] = true
			picked = append(picked, a)
			if len(picked) >= maxAnchorItems {
				break
			}
		}
	}
	if len(picked) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Anchor index\nExact identifiers from the compacted messages, most recent first.")
	for _, cat := range anchorCategories {
		var vals []string
		for _, a := range picked {
			if a.cat == cat {
				vals = append(vals, a.val)
			}
		}
		if len(vals) == 0 {
			continue
		}
		if cat == "Errors" {
			b.WriteString("\n- Errors:")
			for _, v := range vals {
				b.WriteString("\n  - " + v)
			}
			continue
		}
		b.WriteString("\n- " + cat + ": " + strings.Join(vals, ", "))
	}
	return b.String()
}

const userRequestsHeading = "## User requests"

func quoteBlock(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight("> "+l, " ")
	}
	return strings.Join(lines, "\n")
}

// previousUserRequests parses the entries of a "User requests" section out of
// an earlier checkpoint/summary text (oldest first).
func previousUserRequests(text string) []string {
	i := strings.Index(text, userRequestsHeading)
	if i < 0 {
		return nil
	}
	body := text[i+len(userRequestsHeading):]
	if j := strings.Index(body, "\n## "); j >= 0 {
		body = body[:j]
	}
	var out []string
	for _, block := range strings.Split(strings.TrimSpace(body), "\n\n") {
		var lines []string
		for _, l := range strings.Split(block, "\n") {
			if strings.HasPrefix(l, ">") {
				lines = append(lines, strings.TrimPrefix(strings.TrimPrefix(l, ">"), " "))
			}
		}
		if len(lines) > 0 {
			out = append(out, strings.Join(lines, "\n"))
		}
	}
	return out
}

// buildUserRequests renders the user's own messages of a region verbatim,
// each capped per message and all capped in total (newest kept). Requests
// recorded by an earlier checkpoint at the head of the region are carried over.
func buildUserRequests(region []message.Message) string {
	var entries []string // oldest first
	for _, m := range region {
		switch {
		case m.Role == message.User && !m.IsSystemUpdate():
			if t := strings.TrimSpace(m.Content().Text); t != "" {
				entries = append(entries, capString(t, maxUserRequestChars))
			}
		case m.Role == message.Assistant && strings.Contains(m.Content().Text, userRequestsHeading):
			entries = append(entries, previousUserRequests(m.Content().Text)...)
		}
	}
	total := 0
	start := len(entries)
	for i := len(entries) - 1; i >= 0; i-- {
		if total+len(entries[i]) > maxUserRequestsChars && start < len(entries) {
			break
		}
		total += len(entries[i])
		start = i
	}
	if start >= len(entries) {
		return ""
	}
	var b strings.Builder
	b.WriteString(userRequestsHeading + "\nYour user's earlier messages, verbatim")
	if start > 0 {
		fmt.Fprintf(&b, " (%d older omitted)", start)
	}
	b.WriteString(":")
	for _, e := range entries[start:] {
		b.WriteString("\n\n" + quoteBlock(e))
	}
	return b.String()
}

var editToolNames = map[string]bool{"edit": true, "write": true, "patch": true, "apply_patch": true, "multiedit": true}

// collectEditedFiles lists the files edited by tool calls of a region, most
// recent first.
func collectEditedFiles(region []message.Message) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for i := len(region) - 1; i >= 0; i-- {
		calls := region[i].ToolCalls()
		for j := len(calls) - 1; j >= 0; j-- {
			tc := calls[j]
			if !editToolNames[strings.ToLower(tc.Name)] {
				continue
			}
			var in map[string]any
			if json.Unmarshal([]byte(tc.Input), &in) == nil {
				for _, k := range []string{"file_path", "filePath", "path", "file"} {
					if s, ok := in[k].(string); ok {
						add(s)
					}
				}
				for _, v := range in {
					if s, ok := v.(string); ok && strings.Contains(s, "*** ") {
						for _, m := range rePatchHdr.FindAllStringSubmatch(s, -1) {
							add(m[1] + m[2])
						}
					}
				}
			}
			for _, m := range rePatchHdr.FindAllStringSubmatch(tc.Input, -1) {
				add(m[1] + m[2])
			}
		}
	}
	return out
}

func lastAssistantText(region []message.Message) string {
	for i := len(region) - 1; i >= 0; i-- {
		m := region[i]
		if m.Role != message.Assistant || hasTailMarker(m) || strings.HasPrefix(m.Content().Text, checkpointIntro) {
			continue
		}
		if t := strings.TrimSpace(m.Content().Text); t != "" {
			return t
		}
	}
	return ""
}

// checkpointSections renders the sections shared by every strategy.
func checkpointSections(region []message.Message) string {
	var parts []string
	if s := buildUserRequests(region); s != "" {
		parts = append(parts, s)
	}
	if s := buildAnchorIndex(region); s != "" {
		parts = append(parts, s)
	}
	return strings.Join(parts, "\n\n")
}

// withRecoveryFooter appends the recovery footer when the agent can search its
// own history.
func withRecoveryFooter(text string, historyTool bool) string {
	if !historyTool {
		return text
	}
	return strings.TrimRight(text, "\n") + "\n\n" + recoveryFooter
}

// ---- recall checkpoint ----

// estimateFullMessageTokens is a rough token count that also covers tool results.
func estimateFullMessageTokens(m message.Message) int64 {
	chars := int64(len(m.Content().Text))
	for _, tc := range m.ToolCalls() {
		chars += int64(len(tc.Input))
	}
	for _, tr := range m.ToolResults() {
		chars += int64(len(tr.Content))
	}
	return chars / 4
}

func estimateFullTokens(msgs []message.Message) int64 {
	var n int64
	for _, m := range msgs {
		n += estimateFullMessageTokens(m)
	}
	return n
}

func isRealUserMessage(m message.Message) bool {
	return m.Role == message.User && !m.IsSystemUpdate() && len(m.ToolResults()) == 0
}

// selectRecallTail picks the index in active where the verbatim tail starts.
// The tail starts at a user message (so tool-call/result pairs stay whole),
// holds roughly recallTailFraction of the window and at least the last user
// turn. skip is the number of leading messages that are the previous boundary.
// ok is false when nothing worth compacting precedes the tail or the tail
// itself is too large.
func selectRecallTail(active []message.Message, skip int, window int64) (int, bool) {
	if window <= 0 || len(active) <= skip {
		return 0, false
	}
	budget := int64(float64(window) * recallTailFraction)
	cand := len(active)
	var acc int64
	for i := len(active) - 1; i >= skip; i-- {
		t := estimateFullMessageTokens(active[i])
		if acc+t > budget {
			break
		}
		acc += t
		cand = i
	}
	start := -1
	for i := cand; i < len(active); i++ {
		if isRealUserMessage(active[i]) {
			start = i
			break
		}
	}
	if start < 0 {
		for i := len(active) - 1; i >= skip; i-- {
			if isRealUserMessage(active[i]) {
				start = i
				break
			}
		}
	}
	if start < 0 || start <= skip {
		return 0, false
	}
	if estimateFullTokens(active[start:]) > int64(float64(window)*recallTailHardFraction) {
		return 0, false
	}
	return start, true
}

// recallCheckpoint is the deterministic boundary of the recall strategy.
type recallCheckpoint struct {
	text   string // checkpoint text including the tail marker
	tailID string
	tokens int64 // estimated active context after the boundary
}

// buildRecallCheckpoint builds the checkpoint for active (see activeMessages).
// skip is how many leading messages of active are the previous boundary.
func buildRecallCheckpoint(active []message.Message, skip int, window int64, historyTool bool) (recallCheckpoint, bool) {
	k, ok := selectRecallTail(active, skip, window)
	if !ok {
		return recallCheckpoint{}, false
	}
	region, tail := active[:k], active[k:]

	var b strings.Builder
	b.WriteString(checkpointIntro + " The messages before the verbatim tail below were compacted out of your context; " +
		"this checkpoint was assembled from them without a model summary. Goal, todo list and running subagents follow in the next system update.")
	if t := lastAssistantText(region); t != "" {
		b.WriteString("\n\n## Last assistant message before the tail\n" + capString(t, maxLastAssistantChars))
	}
	if files := collectEditedFiles(region); len(files) > 0 {
		b.WriteString("\n\n## Files edited in the compacted messages")
		for i, f := range files {
			if i >= maxEditedFilesListed {
				fmt.Fprintf(&b, "\n- … and %d more", len(files)-i)
				break
			}
			b.WriteString("\n- " + f)
		}
	}
	if s := checkpointSections(region); s != "" {
		b.WriteString("\n\n" + s)
	}
	text := withRecoveryFooter(b.String(), historyTool)
	text += "\n\n---\nConversation continues below; the most recent messages follow verbatim."
	text += "\n" + history.TailMarker(tail[0].ID)
	return recallCheckpoint{
		text:   text,
		tailID: tail[0].ID,
		tokens: int64(len(text))/4 + estimateFullTokens(tail),
	}, true
}
