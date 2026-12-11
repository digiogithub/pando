package tools

import (
	"context"
	"strings"
	"testing"
)

func TestTruncateOutputMarkerExplainsRecovery(t *testing.T) {
	long := strings.Repeat("0123456789abcdef\n", 4000) // 68000 bytes
	out := truncateOutput(long)
	if !strings.Contains(out, "lines truncated from the middle") || !strings.Contains(out, "head_limit") || !strings.Contains(out, "grep") {
		t.Fatalf("marker lacks recovery hint: %q", out[MaxOutputLength/2-20:MaxOutputLength/2+200])
	}
	if len(out) > MaxOutputLength+400 {
		t.Fatalf("cap not kept: %d", len(out))
	}
	if short := "ok"; truncateOutput(short) != short {
		t.Fatal("short output must be untouched")
	}
}

func TestTruncateOutputStoresFullOutputInSessionCache(t *testing.T) {
	cache := NewSessionCache("s-trunc")
	ctx := context.WithValue(context.Background(), SessionCacheContextKey, cache)
	long := strings.Repeat("line of output\n", 5000)
	out := truncateOutputRecoverable(ctx, "call-1", long)
	i := strings.Index(out, `cache_id="`)
	if i < 0 {
		t.Fatalf("marker lacks cache_id: %s", out)
	}
	id := out[i+len(`cache_id="`):]
	id = id[:strings.Index(id, `"`)]
	entry, ok := cache.Get(id)
	if !ok || entry.Content != long {
		t.Fatalf("full output not stored under %s", id)
	}
	if len(out) > MaxOutputLength+600 {
		t.Fatalf("returned output exceeds cap: %d", len(out))
	}
}
