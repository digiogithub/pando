package history

import "strings"

// A recall checkpoint (see internal/llm/agent) ends with a one-line marker
// naming the first message of the verbatim tail that stays in context after the
// checkpoint. The agent and the searcher share this parser so both agree on
// which messages are still in the active context.
//
// Only a marker that is the very last line of the (trimmed) text counts, and
// callers must additionally require an assistant message, so user text or tool
// output that merely quotes the marker is never interpreted.
const (
	TailMarkerOpen  = "<!-- pando:checkpoint-tail="
	TailMarkerClose = " -->"
)

// TailMarker renders the marker line for the tail starting at message id.
func TailMarker(id string) string { return TailMarkerOpen + id + TailMarkerClose }

// SplitTailMarker returns the tail message id and the text without the marker
// when text ends with a well-formed marker line. Otherwise it returns
// ("", text) unchanged.
func SplitTailMarker(text string) (tailID, stripped string) {
	t := strings.TrimRight(text, " \t\r\n")
	if !strings.HasSuffix(t, "-->") {
		return "", text
	}
	start := strings.LastIndex(t, "\n") + 1
	line := t[start:]
	if !strings.HasPrefix(line, TailMarkerOpen) || !strings.HasSuffix(line, TailMarkerClose) {
		return "", text
	}
	id := strings.TrimSpace(line[len(TailMarkerOpen) : len(line)-len(TailMarkerClose)])
	if id == "" || strings.ContainsAny(id, " \t<>") {
		return "", text
	}
	return id, strings.TrimRight(t[:start], " \t\r\n")
}

// HasTailMarker reports whether text ends with a well-formed tail marker.
func HasTailMarker(text string) bool {
	id, _ := SplitTailMarker(text)
	return id != ""
}
