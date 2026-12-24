package tools

import (
	"strings"
	"unicode/utf8"
)

// maxErrorBodyBytes caps the HTTP error body a tool hands back to the model.
// Error pages (HTML 5xx pages, long JSON dumps) carry little signal and can
// cost thousands of tokens.
const maxErrorBodyBytes = 2 * 1024

// truncateErrorBody returns body as trimmed text of at most maxErrorBodyBytes,
// cut on a rune boundary and marked when it was shortened.
func truncateErrorBody(body []byte) string {
	s := strings.TrimSpace(string(body))
	if len(s) <= maxErrorBodyBytes {
		return s
	}
	cut := maxErrorBodyBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "… [truncated]"
}
