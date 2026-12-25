package rag

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/digiogithub/pando/internal/rag/events"
)

func staticLeg(name string, items ...keyedHybridHit) hybridLeg {
	return hybridLeg{name: name, search: func(context.Context, int) ([]keyedHybridHit, []string, error) {
		return items, nil, nil
	}}
}

func failingLeg(name, msg string) hybridLeg {
	return hybridLeg{name: name, search: func(context.Context, int) ([]keyedHybridHit, []string, error) {
		return nil, nil, errors.New(msg)
	}}
}

// runHybridLegs is the HybridSearchWithNotes pipeline without a service.
func runHybridLegs(ctx context.Context, legs []hybridLeg, limit int) (HybridSearchResponse, error) {
	hits, notes, err := fuseHybridLegs(ctx, legs, limit)
	if err != nil {
		return HybridSearchResponse{Notes: notes}, err
	}
	return toHybridResponse(hits, notes), nil
}

func hit(key, source string, score float64) keyedHybridHit {
	return keyedHybridHit{key: key, hit: HybridSearchResult{Source: source, Title: key, Score: score}}
}

func resultTitles(rs []HybridSearchResult) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.Title
	}
	return out
}

// The code leg scores in the thousands (BM25-like) and the KB leg in [0,1]:
// a raw-score sort would put every code hit first. RRF interleaves by rank.
func TestRunHybridLegsFusesByRankNotRawScore(t *testing.T) {
	kbLeg := staticLeg("kb", hit("doc:a", "kb", 0.9), hit("doc:b", "kb", 0.8))
	codeLeg := staticLeg("code p", hit("code:x", "code", 5000), hit("code:y", "code", 4000))
	sessLeg := staticLeg("sessions", hit("doc:b", "session", 0.01))

	resp, err := runHybridLegs(context.Background(), []hybridLeg{kbLeg, codeLeg, sessLeg}, 10)
	if err != nil {
		t.Fatal(err)
	}
	// doc:b is in two lists (ranks 2 and 1) and wins; then the rank-1 hits in
	// list order, then the remaining rank-2 hit.
	want := []string{"doc:b", "doc:a", "code:x", "code:y"}
	if got := resultTitles(resp.Results); !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	for i, r := range resp.Results {
		if r.Rank != i+1 {
			t.Fatalf("rank[%d] = %d", i, r.Rank)
		}
		if r.Score <= 0 || r.Score > 1 {
			t.Fatalf("score[%d] = %v, want a fused RRF score", i, r.Score)
		}
	}
	if resp.Results[0].Source != "kb" {
		t.Fatalf("shared item keeps the first leg's view, got source %q", resp.Results[0].Source)
	}
	if len(resp.Notes) != 0 {
		t.Fatalf("unexpected notes %v", resp.Notes)
	}

	limited, err := runHybridLegs(context.Background(), []hybridLeg{kbLeg, codeLeg, sessLeg}, 2)
	if err != nil || len(limited.Results) != 2 {
		t.Fatalf("limit not applied: %v %v", limited.Results, err)
	}
}

func TestRunHybridLegsFailingLegBecomesNote(t *testing.T) {
	bad := failingLeg("sessions", "events db locked")
	panicky := hybridLeg{name: "code p", search: func(context.Context, int) ([]keyedHybridHit, []string, error) {
		panic("boom")
	}}
	resp, err := runHybridLegs(context.Background(), []hybridLeg{staticLeg("kb", hit("doc:a", "kb", 1)), bad, panicky}, 5)
	if err != nil {
		t.Fatalf("one failing leg must not fail the search: %v", err)
	}
	if got := resultTitles(resp.Results); !reflect.DeepEqual(got, []string{"doc:a"}) {
		t.Fatalf("results = %v", got)
	}
	if len(resp.Notes) != 2 || !strings.Contains(resp.Notes[0], "sessions failed: events db locked") || !strings.Contains(resp.Notes[1], "code p failed: panic: boom") {
		t.Fatalf("notes = %v", resp.Notes)
	}

	_, err = runHybridLegs(context.Background(), []hybridLeg{bad}, 5)
	if err == nil || !strings.Contains(err.Error(), "events db locked") {
		t.Fatalf("all legs failing must return an error, got %v", err)
	}

	empty, err := runHybridLegs(context.Background(), nil, 5)
	if err != nil || len(empty.Results) != 0 {
		t.Fatalf("no legs: %v %v", empty, err)
	}
}

// Several code projects are fused into one code list first, so they take the
// same share of top slots as one project, and a failing project is a note.
func TestMergedCodeLegOneListAndProjectFailureIsNote(t *testing.T) {
	code := mergedCodeLeg([]hybridLeg{
		staticLeg("code project p1", hit("code:x1", "code", 9), hit("code:x2", "code", 8)),
		staticLeg("code project p2", hit("code:y1", "code", 9), hit("code:y2", "code", 8)),
		failingLeg("code project p3", "not indexed"),
	})
	kbLeg := staticLeg("kb", hit("doc:a", "kb", 0.9), hit("doc:b", "kb", 0.8))

	resp, err := runHybridLegs(context.Background(), []hybridLeg{kbLeg, code}, 4)
	if err != nil {
		t.Fatal(err)
	}
	// Code list is [x1, y1, x2, y2]: y1 is code rank 2 and ties with doc:b,
	// instead of taking a second rank-1 slot ahead of it.
	want := []string{"doc:a", "code:x1", "doc:b", "code:y1"}
	if got := resultTitles(resp.Results); !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	if len(resp.Notes) != 1 || resp.Notes[0] != "code project p3 failed: not indexed" {
		t.Fatalf("notes = %v", resp.Notes)
	}

	allBad := mergedCodeLeg([]hybridLeg{failingLeg("code project p1", "a"), failingLeg("code project p2", "b")})
	resp, err = runHybridLegs(context.Background(), []hybridLeg{kbLeg, allBad}, 4)
	if err != nil || len(resp.Results) != 2 {
		t.Fatalf("kb must survive a dead code leg: %v %v", resp.Results, err)
	}
	if len(resp.Notes) != 3 || !strings.HasPrefix(resp.Notes[2], "code failed: every hybrid search leg failed") {
		t.Fatalf("notes = %v", resp.Notes)
	}
}

func TestEventHybridHitIsBounded(t *testing.T) {
	ev := events.Event{
		ID:       42,
		Subject:  "session",
		Content:  strings.Repeat("word ", 1000),
		Metadata: map[string]interface{}{"session_id": "s1", "messages": strings.Repeat("x", 10000)},
		EventAt:  time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC),
	}
	h := eventHybridHit(ev)
	if n := utf8.RuneCountInString(h.Content); n != hybridEventExcerptRunes {
		t.Fatalf("excerpt runes = %d, want %d", n, hybridEventExcerptRunes)
	}
	if !h.Truncated || h.Metadata != nil {
		t.Fatalf("truncated=%v metadata=%v", h.Truncated, h.Metadata)
	}
	if h.EventID != 42 || h.SessionID != "s1" || h.EventAt != "2026-12-25T10:00:00Z" {
		t.Fatalf("ids = %d %q %q", h.EventID, h.SessionID, h.EventAt)
	}

	short := eventHybridHit(events.Event{Content: "  short\n text "})
	if short.Content != "short text" || short.Truncated {
		t.Fatalf("short = %q truncated=%v", short.Content, short.Truncated)
	}
}

func TestCodeSnippetFallbacksAndBound(t *testing.T) {
	cases := []struct {
		doc, sig, src, want string
	}{
		{"Does a thing.", "func A()", "func A() {}", "Does a thing."},
		{"", "func A(x int) error", "func A(x int) error {", "func A(x int) error"},
		{"", "", "\n\n  type T struct {\n\tX int\n}", "type T struct {"},
		{"", "", "", ""},
	}
	for _, c := range cases {
		if got, _ := codeSnippet(c.doc, c.sig, c.src); got != c.want {
			t.Fatalf("codeSnippet(%q,%q,%q) = %q, want %q", c.doc, c.sig, c.src, got, c.want)
		}
	}
	long, truncated := codeSnippet(strings.Repeat("ñ", 2000), "", "")
	if n := utf8.RuneCountInString(long); n != hybridCodeSnippetRunes || !truncated {
		t.Fatalf("long snippet runes = %d truncated=%v", n, truncated)
	}
}
