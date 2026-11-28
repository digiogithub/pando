package kb

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

// TestSearchExcludesDocumentsMarkedOutdated is a regression test for the
// exclude_outdated filter: it used to read metadata["outdated"], which
// MarkDocumentOutdated never writes, so outdated documents kept surfacing.
func TestSearchExcludesDocumentsMarkedOutdated(t *testing.T) {
	db := openTestKBDB(t)
	db.SetMaxOpenConns(1)
	store := NewKBStore(db, fakeEmbedder{}, 0, 0)
	ctx := context.Background()

	if err := store.AddDocument(ctx, "plans/old.md", "stale-marker plan body", nil); err != nil {
		t.Fatalf("AddDocument(old) error = %v", err)
	}
	if err := store.AddDocument(ctx, "plans/new.md", "stale-marker fresh plan body", nil); err != nil {
		t.Fatalf("AddDocument(new) error = %v", err)
	}
	if err := store.MarkDocumentOutdated(ctx, "plans/old.md"); err != nil {
		t.Fatalf("MarkDocumentOutdated() error = %v", err)
	}

	hidden, err := store.SearchDocumentsWithOptions(ctx, "stale-marker", 10, SearchOptions{ExcludeOutdated: true})
	if err != nil {
		t.Fatalf("search(exclude) error = %v", err)
	}
	if paths := resultPaths(hidden); paths["plans/old.md"] || !paths["plans/new.md"] {
		t.Fatalf("exclude_outdated results = %v, want only plans/new.md", paths)
	}

	all, err := store.SearchDocumentsWithOptions(ctx, "stale-marker", 10, SearchOptions{})
	if err != nil {
		t.Fatalf("search(all) error = %v", err)
	}
	paths := resultPaths(all)
	if !paths["plans/old.md"] || !paths["plans/new.md"] {
		t.Fatalf("unfiltered results = %v, want both documents", paths)
	}
	for _, r := range all {
		if r.Document.FilePath == "plans/old.md" && !r.Document.Outdated {
			t.Fatal("outdated document reported Outdated=false")
		}
	}
}

// TestUpdateDocumentKeepsRowIdentity is a regression test for UpdateDocument,
// which used to delete and re-insert the row: that reset created_at, the
// outdated flag and the memory columns, and changed the document id.
func TestUpdateDocumentKeepsRowIdentity(t *testing.T) {
	db := openTestKBDB(t)
	db.SetMaxOpenConns(1)
	store := NewKBStore(db, fakeEmbedder{}, 0, 0)
	ctx := context.Background()

	if err := store.AddDocument(ctx, "notes/a.md", "first version alpha-term", map[string]any{"tags": []string{"x"}}); err != nil {
		t.Fatalf("AddDocument() error = %v", err)
	}
	past := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if _, err := db.Exec(`UPDATE kb_documents SET created_at = ?, hits = 7, importance = 0.9, outdated = 1 WHERE file_path = ?`,
		past, "notes/a.md"); err != nil {
		t.Fatalf("seed columns: %v", err)
	}
	before, err := store.GetDocument(ctx, "notes/a.md")
	if err != nil || before == nil {
		t.Fatalf("GetDocument(before) = %v, %v", before, err)
	}

	if err := store.UpdateDocument(ctx, "notes/a.md", "second version beta-term [[notes/b]]", map[string]any{"tags": []string{"y"}}); err != nil {
		t.Fatalf("UpdateDocument() error = %v", err)
	}

	after, err := store.GetDocument(ctx, "notes/a.md")
	if err != nil || after == nil {
		t.Fatalf("GetDocument(after) = %v, %v", after, err)
	}
	if after.ID != before.ID {
		t.Errorf("ID = %d, want %d (row must be updated in place)", after.ID, before.ID)
	}
	if !after.CreatedAt.Equal(past) {
		t.Errorf("CreatedAt = %v, want %v", after.CreatedAt, past)
	}
	if !after.UpdatedAt.After(past) {
		t.Errorf("UpdatedAt = %v, want later than %v", after.UpdatedAt, past)
	}
	if !after.Outdated || after.Hits != 7 || after.Importance != 0.9 {
		t.Errorf("memory columns = outdated:%v hits:%d importance:%v, want true/7/0.9", after.Outdated, after.Hits, after.Importance)
	}
	if !strings.Contains(after.Content, "beta-term") || len(after.Tags) != 1 || after.Tags[0] != "y" {
		t.Errorf("content/tags not replaced: %q %v", after.Content, after.Tags)
	}

	// Chunks and FTS were rebuilt: the old term is gone, the new one matches.
	if n := ftsMatches(t, db, "alpha"); n != 0 {
		t.Errorf("FTS matches for old term = %d, want 0", n)
	}
	if n := ftsMatches(t, db, "beta"); n != 1 {
		t.Errorf("FTS matches for new term = %d, want 1", n)
	}
	links, err := store.LinksFrom(ctx, "notes/a.md")
	if err != nil || len(links) != 1 || links[0].Slug != "notes/b" {
		t.Errorf("LinksFrom = %v, %v; want [notes/b]", links, err)
	}
}

// TestUpdateDocumentInsertsMissing keeps the old UpdateDocument contract: an
// update of a path that does not exist yet creates it.
func TestUpdateDocumentInsertsMissing(t *testing.T) {
	db := openTestKBDB(t)
	db.SetMaxOpenConns(1)
	store := NewKBStore(db, fakeEmbedder{}, 0, 0)
	ctx := context.Background()

	if err := store.UpdateDocument(ctx, "notes/new.md", "gamma-term body", nil); err != nil {
		t.Fatalf("UpdateDocument() error = %v", err)
	}
	doc, err := store.GetDocument(ctx, "notes/new.md")
	if err != nil || doc == nil {
		t.Fatalf("GetDocument() = %v, %v; want the inserted document", doc, err)
	}
	if n := ftsMatches(t, db, "gamma"); n != 1 {
		t.Errorf("FTS matches = %d, want 1", n)
	}
}

func resultPaths(results []SearchResult) map[string]bool {
	out := make(map[string]bool, len(results))
	for _, r := range results {
		out[r.Document.FilePath] = true
	}
	return out
}

func ftsMatches(t *testing.T, db *sql.DB, term string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM kb_fts WHERE kb_fts MATCH ?`, term).Scan(&n); err != nil {
		t.Fatalf("fts query %q: %v", term, err)
	}
	return n
}
