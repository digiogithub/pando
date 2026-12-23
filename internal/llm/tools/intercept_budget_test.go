package tools

import (
	"context"
	"strings"
	"testing"
)

func TestInterceptByteCapSingleLongLine(t *testing.T) {
	c := NewSessionCache("s-long")
	resp := InterceptToolResponse(c, "c1", "bash", NewTextResponse(strings.Repeat("x", 5*1024*1024)))
	if len(resp.Content) > CachePreviewMaxBytes+2048 {
		t.Fatalf("preview too large: %d", len(resp.Content))
	}
	for _, want := range []string{"cache_read(cache_id=", "line truncated"} {
		if !strings.Contains(resp.Content, want) {
			t.Fatalf("missing %q", want)
		}
	}
}

func TestInterceptPreviewNoDoubleNumbering(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 400; i++ {
		sb.WriteString("   12|line\n")
	}
	resp := InterceptToolResponse(NewSessionCache("s-n"), "c1", "grep", NewTextResponse(sb.String()))
	if strings.Contains(resp.Content, "|   12|") || strings.Contains(resp.Content, "     1|   12|") {
		t.Fatal("double numbering")
	}
}

func TestInterceptViewExempt(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 1000; i++ {
		sb.WriteString("short\n")
	}
	in := sb.String()
	resp := InterceptToolResponse(NewSessionCache("s-v"), "c1", ViewToolName, NewTextResponse(in))
	if resp.Content != in {
		t.Fatal("view must not be line-cached")
	}
	huge := strings.Repeat("y", ViewCacheThresholdBytes+10)
	resp = InterceptToolResponse(NewSessionCache("s-v2"), "c2", ViewToolName, NewTextResponse(huge))
	if !strings.Contains(resp.Content, "Response cached") {
		t.Fatal("huge view must hit byte safety net")
	}
}

func TestViewDedupForceFullAndReset(t *testing.T) {
	cache := NewSessionCache("s-dedup")
	ctx := context.WithValue(context.Background(), SessionCacheContextKey, cache)
	cache.RecordRead("/x/a.go", 0, 10, "hello", "full")
	res := cache.RecordRead("/x/a.go", 0, 10, "hello", "full")
	if res.Status != ReadDedupUnchanged {
		t.Fatalf("want unchanged, got %v", res.Status)
	}
	if _, handled := dedupViewRead(ctx, "/x/a.go", "hello", 0, 10, "full", true); handled {
		t.Fatal("force full must not be handled by dedup")
	}
	cache.ResetReadWindows()
	if r := cache.RecordRead("/x/a.go", 0, 10, "hello", "full"); r.Status != ReadDedupNew {
		t.Fatalf("after reset want new, got %v", r.Status)
	}
}

func TestResetReadWindowsByID(t *testing.T) {
	c := EnsureSessionCache("s-reset")
	c.RecordRead("/a", 0, 1, "x", "full")
	ResetReadWindows("s-reset")
	if r := c.RecordRead("/a", 0, 1, "x", "full"); r.Status != ReadDedupNew {
		t.Fatalf("got %v", r.Status)
	}
}

func TestFetchTextKeepsNewlinesAndDefaultCap(t *testing.T) {
	txt, err := extractTextFromHTML("<html><body><p>one</p>\n<p>two</p>\n\n\n<p>three</p></body></html>")
	if err != nil || strings.Count(txt, "\n") < 2 {
		t.Fatalf("newlines lost: %q %v", txt, err)
	}
	r := applyFetchMaxLength(NewTextResponse(strings.Repeat("a", DefaultFetchMaxLength+100)), 0)
	if !strings.Contains(r.Content, "truncated") {
		t.Fatal("default cap not applied")
	}
	r = applyFetchMaxLength(NewTextResponse(strings.Repeat("a", DefaultFetchMaxLength+100)), -1)
	if strings.Contains(r.Content, "truncated") {
		t.Fatal("-1 must disable cap")
	}
}
