package tools

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Edit strategies locate old_string in a file. Every strategy reports matches
// as byte spans of the ORIGINAL content: normalisation is only used to decide
// whether a region matches, never to compute where to write. A strategy that
// cannot map a normalised match back to an exact original span drops that
// match (fail closed) instead of guessing.

// editSpan is a half-open byte range [start, end) of the original content.
type editSpan struct {
	start, end int
	// replacement, when non-nil, overrides new_string for this span. Strategies
	// use it to adapt new_string to the matched region (indentation, CRLF).
	replacement *string
}

// EditStrategy finds every non-overlapping occurrence of oldStr in content.
type EditStrategy interface {
	Name() string
	Find(content, oldStr, newStr string) []editSpan
}

// defaultStrategies returns the strategies from strictest to most lenient.
func defaultStrategies() []EditStrategy {
	return []EditStrategy{
		&exactStrategy{},
		&quoteNormalizedStrategy{},
		&lineTrimmedStrategy{},
		&indentFlexStrategy{},
		&whitespaceNormStrategy{},
	}
}

// editMatch is the outcome of matchAndReplace.
type editMatch struct {
	content  string // new content when exactly one match was found
	strategy string // strategy that produced the match(es)
	count    int    // number of matches found by that strategy (0 = not found)
	lines    []int  // 1-based start line of every match
}

// matchAndReplace runs the strategy cascade. The first strategy that finds at
// least one match decides the outcome: one match is applied, several are
// reported as ambiguous (a more lenient strategy can only match more).
func matchAndReplace(content, oldString, newString string) editMatch {
	for _, s := range defaultStrategies() {
		spans := s.Find(content, oldString, newString)
		if len(spans) == 0 {
			continue
		}
		m := editMatch{strategy: s.Name(), count: len(spans)}
		for _, sp := range spans {
			m.lines = append(m.lines, strings.Count(content[:sp.start], "\n")+1)
		}
		if len(spans) == 1 {
			sp := spans[0]
			repl := newString
			if sp.replacement != nil {
				repl = *sp.replacement
			}
			m.content = content[:sp.start] + repl + content[sp.end:]
		}
		return m
	}
	return editMatch{}
}

// ambiguousMatchMessage formats the error returned when old_string matches
// several locations.
func ambiguousMatchMessage(m editMatch) string {
	const maxLines = 10
	lines := m.lines
	suffix := ""
	if len(lines) > maxLines {
		lines = lines[:maxLines]
		suffix = ", ..."
	}
	parts := make([]string, len(lines))
	for i, l := range lines {
		parts[i] = fmt.Sprint(l)
	}
	return fmt.Sprintf("old_string is ambiguous: it matches %d locations in the file (lines %s%s). Include more surrounding context in old_string so it matches exactly one location, or set replace_all=true to replace every occurrence.",
		m.count, strings.Join(parts, ", "), suffix)
}

// --- Strategy 1: exact match ---

type exactStrategy struct{}

func (s *exactStrategy) Name() string { return "exact" }

func (s *exactStrategy) Find(content, oldStr, _ string) []editSpan {
	if oldStr == "" {
		return nil
	}
	var spans []editSpan
	for off := 0; off <= len(content); {
		i := strings.Index(content[off:], oldStr)
		if i < 0 {
			break
		}
		start := off + i
		spans = append(spans, editSpan{start: start, end: start + len(oldStr)})
		off = start + len(oldStr)
	}
	return spans
}

// --- Strategy 2: quote-normalised match ---
// Handles models emitting typographic quotes/dashes instead of ASCII (or the
// reverse). Matching runs on a normalised copy that carries, for every byte,
// the original offset of the rune that produced it.

type quoteNormalizedStrategy struct{}

func (s *quoteNormalizedStrategy) Name() string { return "quote-normalized" }

var quoteMap = map[rune]string{
	'‘': "'",   // left single quotation mark
	'’': "'",   // right single quotation mark
	'“': "\"",  // left double quotation mark
	'”': "\"",  // right double quotation mark
	'—': "-",   // em dash
	'–': "-",   // en dash
	'…': "...", // horizontal ellipsis
	' ': " ",   // non-breaking space
	'‑': "-",   // non-breaking hyphen
}

func normalizeQuotes(s string) string {
	n, _, _ := normalizeQuotesMapped(s)
	return n
}

// normalizeQuotesMapped returns the normalised string, a slice mapping every
// normalised byte index (plus one past the end) to the original byte offset of
// the rune that produced it, and a slice flagging which normalised indexes are
// the first byte of such a rune's output (valid match boundaries).
func normalizeQuotesMapped(s string) (string, []int, []bool) {
	var b strings.Builder
	b.Grow(len(s))
	toOrig := make([]int, 0, len(s)+1)
	boundary := make([]bool, 0, len(s)+1)
	for i, r := range s {
		out, ok := quoteMap[r]
		if !ok {
			_, size := utf8.DecodeRuneInString(s[i:])
			out = s[i : i+size]
		}
		for j := 0; j < len(out); j++ {
			toOrig = append(toOrig, i)
			boundary = append(boundary, j == 0)
		}
		b.WriteString(out)
	}
	toOrig = append(toOrig, len(s))
	boundary = append(boundary, true)
	return b.String(), toOrig, boundary
}

func (s *quoteNormalizedStrategy) Find(content, oldStr, _ string) []editSpan {
	normOld := normalizeQuotes(oldStr)
	if normOld == "" {
		return nil
	}
	norm, toOrig, boundary := normalizeQuotesMapped(content)
	var spans []editSpan
	for off := 0; off <= len(norm); {
		i := strings.Index(norm[off:], normOld)
		if i < 0 {
			break
		}
		ns, ne := off+i, off+i+len(normOld)
		if boundary[ns] && boundary[ne] {
			spans = append(spans, editSpan{start: toOrig[ns], end: toOrig[ne]})
			off = ne
		} else {
			// The match starts or ends inside the expansion of one original
			// rune (e.g. half of "…"): it has no exact original span.
			off = ns + 1
		}
	}
	return spans
}

// --- Line-based strategies ---
// The remaining strategies compare whole lines. old_string must cover complete
// lines; the matched span runs from the start of the first matched line to the
// end of the last one (excluding its line terminator unless old_string ends
// with a newline). Everything outside the span is left byte-for-byte intact.

type contentLine struct {
	start int // offset of the first byte of the line
	end   int // offset of the end of the text, before "\r\n" or "\n"
	next  int // offset of the first byte after the line terminator
	text  string
	crlf  bool
}

func splitContentLines(content string) []contentLine {
	var lines []contentLine
	start := 0
	for start <= len(content) {
		nl := strings.IndexByte(content[start:], '\n')
		if nl < 0 {
			if start < len(content) {
				lines = append(lines, contentLine{start: start, end: len(content), next: len(content), text: content[start:]})
			}
			break
		}
		end := start + nl
		crlf := end > start && content[end-1] == '\r'
		textEnd := end
		if crlf {
			textEnd--
		}
		lines = append(lines, contentLine{start: start, end: textEnd, next: end + 1, text: content[start:textEnd], crlf: crlf})
		start = end + 1
	}
	return lines
}

// splitOldLines splits old_string into lines (without "\r"), reporting whether
// it ended with a line terminator.
func splitOldLines(s string) ([]string, bool) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	trailingNL := strings.HasSuffix(s, "\n")
	if trailingNL {
		s = s[:len(s)-1]
	}
	return strings.Split(s, "\n"), trailingNL
}

func allBlank(lines []string) bool {
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			return false
		}
	}
	return true
}

// lineWindowMatcher decides whether old lines match a window of content lines
// and may return an adapted new_string for that window.
type lineWindowMatcher func(window []contentLine, old []string, newStr string) (ok bool, replacement string)

func findLineWindows(content, oldStr, newStr string, match lineWindowMatcher) []editSpan {
	old, trailingNL := splitOldLines(oldStr)
	if allBlank(old) {
		return nil
	}
	lines := splitContentLines(content)
	var spans []editSpan
	for i := 0; i+len(old) <= len(lines); {
		window := lines[i : i+len(old)]
		last := window[len(window)-1]
		if trailingNL && last.next == last.end {
			// old_string ends with a newline but the file's last line has none.
			i++
			continue
		}
		ok, repl := match(window, old, newStr)
		if !ok {
			i++
			continue
		}
		end := last.end
		if trailingNL {
			end = last.next
		}
		repl = adaptLineEndings(window, repl)
		spans = append(spans, editSpan{start: window[0].start, end: end, replacement: &repl})
		i += len(old)
	}
	return spans
}

// adaptLineEndings converts "\n" in the replacement to "\r\n" when every line
// of the matched window uses CRLF and the replacement carries no "\r" itself.
func adaptLineEndings(window []contentLine, repl string) string {
	if strings.Contains(repl, "\r") {
		return repl
	}
	for _, l := range window {
		// The last line of a window may legitimately lack a terminator only if
		// it is the file's last line; treat that as "not CRLF".
		if !l.crlf {
			return repl
		}
	}
	return strings.ReplaceAll(repl, "\n", "\r\n")
}

// --- Strategy 3: line-trimmed match (ignores trailing whitespace) ---

type lineTrimmedStrategy struct{}

func (s *lineTrimmedStrategy) Name() string { return "line-trimmed" }

func trimRightWS(s string) string { return strings.TrimRight(s, " \t\r") }

func (s *lineTrimmedStrategy) Find(content, oldStr, newStr string) []editSpan {
	return findLineWindows(content, oldStr, newStr, func(window []contentLine, old []string, newStr string) (bool, string) {
		for i, l := range window {
			if trimRightWS(l.text) != trimRightWS(old[i]) {
				return false, ""
			}
		}
		return true, newStr
	})
}

// --- Strategy 4: indentation-flexible match ---
// Compares lines after removing the common leading indentation of old_string
// and of the content window. new_string is re-indented: lines starting with
// old_string's common indent get the window's common indent instead.

type indentFlexStrategy struct{}

func (s *indentFlexStrategy) Name() string { return "indent-flex" }

// commonIndent returns the common leading whitespace prefix of all non-blank lines.
func commonIndent(lines []string) string {
	prefix := ""
	first := true
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		if first {
			prefix, first = indent, false
			continue
		}
		i := 0
		for i < len(prefix) && i < len(indent) && prefix[i] == indent[i] {
			i++
		}
		prefix = prefix[:i]
	}
	return prefix
}

func dedentLine(line, indent string) string {
	if strings.TrimSpace(line) == "" {
		return ""
	}
	return trimRightWS(strings.TrimPrefix(line, indent))
}

func (s *indentFlexStrategy) Find(content, oldStr, newStr string) []editSpan {
	return findLineWindows(content, oldStr, newStr, func(window []contentLine, old []string, newStr string) (bool, string) {
		texts := make([]string, len(window))
		for i, l := range window {
			texts[i] = l.text
		}
		oldIndent := commonIndent(old)
		winIndent := commonIndent(texts)
		if oldIndent == winIndent {
			return false, "" // nothing indentation-specific; leave to other strategies
		}
		for i := range window {
			if dedentLine(texts[i], winIndent) != dedentLine(old[i], oldIndent) {
				return false, ""
			}
		}
		return true, reindent(newStr, oldIndent, winIndent)
	})
}

func reindent(s, from, to string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if strings.HasPrefix(l, from) {
			lines[i] = to + l[len(from):]
		}
	}
	return strings.Join(lines, "\n")
}

// --- Strategy 5: whitespace-normalised match ---
// Compares lines with every whitespace run collapsed to one space and leading
// and trailing whitespace removed. Line structure must still match.

type whitespaceNormStrategy struct{}

func (s *whitespaceNormStrategy) Name() string { return "whitespace-normalized" }

func collapseWhitespace(s string) string {
	return strings.Join(strings.FieldsFunc(s, unicode.IsSpace), " ")
}

func (s *whitespaceNormStrategy) Find(content, oldStr, newStr string) []editSpan {
	return findLineWindows(content, oldStr, newStr, func(window []contentLine, old []string, newStr string) (bool, string) {
		for i, l := range window {
			if collapseWhitespace(l.text) != collapseWhitespace(old[i]) {
				return false, ""
			}
		}
		return true, newStr
	})
}
