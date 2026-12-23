package tools

import (
	"strings"
	"testing"
)

func fixtureAX() []axNode {
	return []axNode{
		{ID: "1", Role: "RootWebArea", Name: "Home", ChildIDs: []string{"2", "3", "9"}},
		{ID: "2", Role: "generic", ChildIDs: []string{"4"}},
		{ID: "4", Role: "heading", Name: "Welcome", Props: map[string]string{"level": "1"}, BackendID: 10},
		{ID: "3", Role: "main", ChildIDs: []string{"5", "6", "7", "8"}, BackendID: 11},
		{ID: "5", Role: "textbox", Name: "Email", Value: "", BackendID: 12},
		{ID: "6", Role: "button", Name: "Save", BackendID: 13},
		{ID: "7", Role: "link", Name: "Docs", Props: map[string]string{"url": "https://x.io/d"}, BackendID: 14},
		{ID: "8", Role: "checkbox", Name: "Agree", Props: map[string]string{"checked": "true"}, BackendID: 15},
		{ID: "9", Role: "button", Name: "Hidden", Ignored: true, BackendID: 16},
	}
}

func TestFormatAXSnapshot(t *testing.T) {
	text, refs := formatAXSnapshot(fixtureAX())
	for _, want := range []string{
		`[ref=e1] heading "Welcome" level=1`,
		`[ref=e3] textbox "Email" value=""`,
		`[ref=e4] button "Save"`,
		`[ref=e5] link "Docs" href=https://x.io/d`,
		`[ref=e6] checkbox "Agree" checked`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "generic") || strings.Contains(text, "Hidden") {
		t.Errorf("generic/ignored not collapsed:\n%s", text)
	}
	if refs["e4"].BackendID != 13 {
		t.Errorf("e4 -> %d", refs["e4"].BackendID)
	}
}

func TestPageSnapshot(t *testing.T) {
	text := strings.Repeat("0123456789\n", 10)
	p := pageSnapshot(text, 0, 35)
	if !strings.Contains(p, "offset=33") {
		t.Errorf("page: %q", p)
	}
	last := pageSnapshot(text, 99, 35)
	if strings.Contains(last, "truncated") {
		t.Errorf("last page truncated: %q", last)
	}
}

func TestSnapshotStoreStaleness(t *testing.T) {
	s := &browserSnapshotStore{}
	_, refs := formatAXSnapshot(fixtureAX())
	s.set("L1", "x", refs)
	if e, err := s.lookup("e4", "L1"); err != nil || e.Name != "Save" {
		t.Fatalf("lookup: %v %v", e, err)
	}
	if _, err := s.lookup("[ref=e4]", "L1"); err != nil {
		t.Fatalf("bracket form: %v", err)
	}
	if _, err := s.lookup("e4", "L2"); err == nil || !strings.Contains(err.Error(), "new snapshot") {
		t.Fatalf("navigation must stale: %v", err)
	}
	if _, err := s.lookup("e99", "L1"); err == nil {
		t.Fatal("unknown ref must error")
	}
	// A new snapshot invalidates the old refs.
	s.set("L1", "y", map[string]snapshotEntry{"e1": {}})
	if _, err := s.lookup("e4", "L1"); err == nil {
		t.Fatal("old ref must be stale after new snapshot")
	}
}
