package code

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/rag/embeddings"
)

type switchEmbedder struct {
	testEmbedder
	down bool
}

func (e *switchEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	if e.down {
		return nil, embeddings.ErrBackendUnavailable
	}
	return e.testEmbedder.EmbedDocuments(ctx, texts)
}

// TestAFileIndexedWithoutItsVectorsIsNotSkipped: the backend (or the start-up
// gate in front of it) was unavailable, so the next pass embeds the file although
// its content did not change.
func TestAFileIndexedWithoutItsVectorsIsNotSkipped(t *testing.T) {
	db := setupIndexerTestDB(t)
	defer db.Close()
	db.SetMaxOpenConns(1)
	root := t.TempDir()
	path := filepath.Join(root, "main.go")
	if err := os.WriteFile(path, []byte("package main\n\nfunc Hello() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	insertTestCodeProject(t, db, "proj", root, time.Now())
	emb := &switchEmbedder{down: true}
	idx := NewCodeIndexer(db, emb, 1)

	vectors := func() (n int) {
		t.Helper()
		if err := db.QueryRow(`SELECT count(embedding) FROM code_symbols`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if err := idx.indexFile(context.Background(), "proj", root, path); err == nil {
		t.Fatal("indexing with no backend must report it")
	}
	if n := vectors(); n != 0 {
		t.Fatalf("%d vectors with no backend", n)
	}
	unfinished := func(root string) bool {
		t.Helper()
		got, err := idx.HasUnfinishedFiles(context.Background(), "proj", root)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if !unfinished(root) {
		t.Error("the next start would not index the file again")
	}
	if unfinished(t.TempDir()) {
		t.Error("a file that is gone asks for another pass")
	}
	emb.down = false
	if err := idx.indexFile(context.Background(), "proj", root, path); err != nil {
		t.Fatal(err)
	}
	if vectors() == 0 {
		t.Fatal("the file was skipped and keeps no vectors")
	}
	if unfinished(root) {
		t.Error("a finished file asks for another pass")
	}
}
