package tools

import (
	"strings"
	"testing"
)

func TestTruncateErrorBody(t *testing.T) {
	if got := truncateErrorBody([]byte("  short  ")); got != "short" {
		t.Fatalf("short body = %q", got)
	}
	long := strings.Repeat("é", maxErrorBodyBytes) // 2 bytes per rune
	got := truncateErrorBody([]byte(long))
	if !strings.HasSuffix(got, "… [truncated]") {
		t.Fatalf("missing marker: %q", got[len(got)-20:])
	}
	body := strings.TrimSuffix(got, "… [truncated]")
	if len(body) > maxErrorBodyBytes || !strings.HasPrefix(long, body) {
		t.Fatalf("bad cut: len=%d", len(body))
	}
}
