package kb

import (
	"context"
	"testing"
)

// TestUpsertMemoryByKeyIsSearchable is a regression test for the keyed memory
// upsert, which used to write only the kb_documents row: no chunks, no FTS rows
// and no embeddings, so remembered facts never surfaced in search.
func TestUpsertMemoryByKeyIsSearchable(t *testing.T) {
	db := openTestKBDB(t)
	db.SetMaxOpenConns(1)
	store := NewKBStore(db, fakeEmbedder{}, 0, 0)
	ctx := context.Background()

	opts := MemoryUpsertOptions{
		FilePath:       "memory/project/cmd.md",
		Content:        "test command is zebra-alpha",
		Key:            "project.test_command",
		DefaultTTLDays: 180,
	}
	if _, err := store.UpsertMemory(ctx, opts); err != nil {
		t.Fatalf("UpsertMemory(first) error = %v", err)
	}
	if got := searchPaths(t, store, "zebra"); !got["memory/project/cmd.md"] {
		t.Fatalf("search after insert = %v, want the memory", got)
	}

	opts.Content = "test command is yak-beta"
	if _, err := store.UpsertMemory(ctx, opts); err != nil {
		t.Fatalf("UpsertMemory(second) error = %v", err)
	}
	if n := ftsMatches(t, db, "zebra"); n != 0 {
		t.Errorf("FTS matches for replaced content = %d, want 0", n)
	}
	if n := ftsMatches(t, db, "yak"); n != 1 {
		t.Errorf("FTS matches for new content = %d, want 1", n)
	}
	var withVectors int
	if err := db.QueryRow(`SELECT count(*) FROM kb_chunks WHERE embedding IS NOT NULL`).Scan(&withVectors); err != nil {
		t.Fatal(err)
	}
	if withVectors != 1 {
		t.Errorf("chunks with embeddings = %d, want 1", withVectors)
	}
}

// TestReindexUnchunkedMemories covers the startup backfill for memories saved
// before the keyed upsert indexed them.
func TestReindexUnchunkedMemories(t *testing.T) {
	db := openTestKBDB(t)
	db.SetMaxOpenConns(1)
	store := NewKBStore(db, fakeEmbedder{}, 0, 0)
	ctx := context.Background()

	if _, err := db.Exec(`INSERT INTO kb_documents (file_path, content, memory_key, outdated) VALUES
		('memory/a.md', 'legacy fact walrus-gamma', 'a.key', 0),
		('memory/b.md', '', 'b.key', 0),
		('notes/plain.md', 'plain doc not a memory', '', 0)`); err != nil {
		t.Fatalf("seed: %v", err)
	}

	n, err := store.ReindexUnchunkedMemories(ctx)
	if err != nil || n != 1 {
		t.Fatalf("ReindexUnchunkedMemories() = %d, %v; want 1, nil", n, err)
	}
	if got := searchPaths(t, store, "walrus"); !got["memory/a.md"] {
		t.Fatalf("search after reindex = %v, want memory/a.md", got)
	}

	n, err = store.ReindexUnchunkedMemories(ctx)
	if err != nil || n != 0 {
		t.Fatalf("second ReindexUnchunkedMemories() = %d, %v; want 0, nil (idempotent)", n, err)
	}
}

func searchPaths(t *testing.T, store *KBStore, query string) map[string]bool {
	t.Helper()
	results, err := store.SearchDocumentsWithOptions(context.Background(), query, 10, SearchOptions{})
	if err != nil {
		t.Fatalf("search %q: %v", query, err)
	}
	return resultPaths(results)
}
