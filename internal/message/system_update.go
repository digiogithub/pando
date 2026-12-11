package message

import "strings"

const (
	systemUpdateOpen  = "<system-update>"
	systemUpdateClose = "</system-update>"
)

// IsSystemUpdateText reports whether text is a harness notice: wrapped in
// <system-update> tags. Notices are stored as user-role messages, so every
// history renderer or exporter uses this predicate to tell them from real user
// turns.
func IsSystemUpdateText(text string) bool {
	t := strings.TrimSpace(text)
	return strings.HasPrefix(t, systemUpdateOpen) && strings.HasSuffix(t, systemUpdateClose)
}

// IsSystemUpdate reports whether m is a user-role harness notice.
func (m *Message) IsSystemUpdate() bool {
	return m.Role == User && IsSystemUpdateText(m.Content().Text)
}

// StripSystemUpdateTags returns the notice body without the envelope.
func StripSystemUpdateTags(text string) string {
	t := strings.TrimSpace(text)
	t = strings.TrimPrefix(t, systemUpdateOpen)
	t = strings.TrimSuffix(t, systemUpdateClose)
	return strings.TrimSpace(t)
}

// harnessTagReplacer defuses harness envelope tags typed by a real user, so only
// notices created by the harness satisfy IsSystemUpdateText. The replacement
// keeps the text readable.
var harnessTagReplacer = strings.NewReplacer(
	"<system-update>", "<system-update (user text)>",
	"</system-update>", "</system-update (user text)>",
	"<background-result>", "<background-result (user text)>",
	"</background-result>", "</background-result (user text)>",
)

// NeutralizeHarnessTags rewrites <system-update> and <background-result> tags in
// user-typed text into harmless variants.
func NeutralizeHarnessTags(text string) string {
	if !strings.Contains(text, "<") {
		return text
	}
	return harnessTagReplacer.Replace(text)
}
