package app

import (
	"context"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/mesnada/conclusion"
	"github.com/digiogithub/pando/internal/rag/kb"
)

func TestMakeMemoryLookup_NilStore(t *testing.T) {
	if makeMemoryLookup(context.Background(), nil) != nil {
		t.Fatal("nil store must yield a nil lookup")
	}
}

func TestMakeMemoryLookup_ResolvesKeysAndPaths(t *testing.T) {
	db := openStalenessTestDB(t)
	ctx := context.Background()
	if _, err := db.Exec(`CREATE UNIQUE INDEX idx_kb_documents_memory_key ON kb_documents(memory_key) WHERE memory_key != ''`); err != nil {
		t.Fatalf("memory_key index: %v", err)
	}
	store := kb.NewKBStore(db, stalenessDimEmbedder{dim: 3}, 0, 0)
	if err := store.AddDocument(ctx, "pando/plans/demo.md", "# Demo plan\n\nbody", nil); err != nil {
		t.Fatalf("AddDocument: %v", err)
	}
	if _, err := store.UpsertMemory(ctx, kb.MemoryUpsertOptions{Key: "project.test_command", Content: "go test ./..."}); err != nil {
		t.Fatalf("UpsertMemory: %v", err)
	}

	lookup := makeMemoryLookup(ctx, store)
	if lookup == nil {
		t.Fatal("lookup must be non-nil with a store")
	}
	content, found, err := lookup("pando/plans/demo.md")
	if err != nil || !found || !strings.Contains(content, "Demo plan") {
		t.Fatalf("path lookup = (%q, %v, %v)", content, found, err)
	}
	content, found, err = lookup("project.test_command")
	if err != nil || !found || content != "go test ./..." {
		t.Fatalf("key lookup = (%q, %v, %v)", content, found, err)
	}
	if _, found, err = lookup("nope/missing.md"); err != nil || found {
		t.Fatalf("missing lookup = (%v, %v), want not found", found, err)
	}

	// End to end through the conclusion resolver.
	res := conclusion.NewMemoryRefResolver(lookup)
	if got := res("pando/plans/demo.md"); got != "pando/plans/demo.md (Demo plan)" {
		t.Fatalf("resolver path = %q", got)
	}
	if got := res("nope/missing.md"); got != "nope/missing.md (missing)" {
		t.Fatalf("resolver missing = %q", got)
	}

	// A broken store fails soft: the resolver renders "unresolved".
	_ = db.Close()
	if got := res("project.test_command"); got != "project.test_command (unresolved)" {
		t.Fatalf("resolver on closed db = %q", got)
	}
}
