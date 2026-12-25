package acp

import "strings"

// noticeParagraphBreak is the separator placed between a system notice and the
// agent text around it when both share one agent message.
const noticeParagraphBreak = 2

// agentTextTracker remembers what was last streamed as agent_message_chunk text
// for one messageId, so system notices can be turned into their own paragraph
// inside the shared agent message instead of gluing onto the text (or the
// notice) sent just before or after them.
//
// It only ever adds leading newlines to the text being sent; it never changes
// messageIds, so the Xcode/Zed grouping by messageId is unaffected.
type agentTextTracker struct {
	messageID string
	// emitted reports whether any agent text was already sent for messageID.
	emitted bool
	// trailingNewlines counts the newlines at the end of the text sent so far.
	trailingNewlines int
	// afterNotice reports whether the last chunk sent for messageID was a notice.
	afterNotice bool
}

func (t *agentTextTracker) switchTo(messageID string) {
	if t.messageID != messageID {
		*t = agentTextTracker{messageID: messageID}
	}
}

// pad prefixes text with as many newlines as needed for a paragraph break
// after what was already sent. Nothing is added at the start of a message.
func (t *agentTextTracker) pad(text string) string {
	if !t.emitted || text == "" {
		return text
	}
	need := noticeParagraphBreak - t.trailingNewlines - leadingNewlines(text)
	if need <= 0 {
		return text
	}
	return strings.Repeat("\n", need) + text
}

// notice returns the text to send for a system notice under messageID.
func (t *agentTextTracker) notice(messageID, text string) string {
	t.switchTo(messageID)
	return t.pad(text)
}

// text returns the text to send for an ordinary agent text chunk under
// messageID: unchanged, unless it directly follows a notice.
func (t *agentTextTracker) text(messageID, text string) string {
	t.switchTo(messageID)
	if !t.afterNotice {
		return text
	}
	return t.pad(text)
}

// record notes that sent was delivered under messageID.
func (t *agentTextTracker) record(messageID, sent string, isNotice bool) {
	if sent == "" {
		return
	}
	t.switchTo(messageID)
	trailing := trailingNewlines(sent)
	if strings.TrimLeft(sent, "\n\r\t ") == "" {
		// Whitespace-only chunk: its newlines extend the previous run.
		t.trailingNewlines += trailing
	} else {
		t.trailingNewlines = trailing
	}
	t.emitted = true
	t.afterNotice = isNotice
}

func leadingNewlines(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\n':
			n++
		case '\r', ' ', '\t':
		default:
			return n
		}
	}
	return n
}

func trailingNewlines(s string) int {
	n := 0
	for i := len(s) - 1; i >= 0; i-- {
		switch s[i] {
		case '\n':
			n++
		case '\r', ' ', '\t':
		default:
			return n
		}
	}
	return n
}
