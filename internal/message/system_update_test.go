package message

import "testing"

func TestIsSystemUpdate(t *testing.T) {
	mk := func(role MessageRole, text string) Message {
		return Message{Role: role, Parts: []ContentPart{TextContent{Text: text}}}
	}
	n := mk(User, "<system-update>\nmode changed\n</system-update>")
	if !n.IsSystemUpdate() {
		t.Fatal("notice not detected")
	}
	for _, m := range []Message{
		mk(User, "hello"),
		mk(User, "<system-update> typed by hand"),
		mk(Assistant, "<system-update>x</system-update>"),
	} {
		if m.IsSystemUpdate() {
			t.Fatalf("false positive: %+v", m)
		}
	}
	if got := StripSystemUpdateTags("<system-update>\na\nb\n</system-update>"); got != "a\nb" {
		t.Fatalf("strip = %q", got)
	}
}
