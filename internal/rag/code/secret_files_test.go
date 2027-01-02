package code

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type recordingEmbedder struct {
	testEmbedder
	mu   sync.Mutex
	sent strings.Builder
}

func (e *recordingEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	e.mu.Lock()
	e.sent.WriteString(strings.Join(texts, "\n"))
	e.mu.Unlock()
	return e.testEmbedder.EmbedDocuments(ctx, texts)
}

// TestSecretFilesAreNotIndexed: the project's config file holds keys; neither
// the index nor the embedding provider gets it, and what an earlier version
// indexed is removed.
func TestSecretFilesAreNotIndexed(t *testing.T) {
	db := setupIndexerTestDB(t)
	defer db.Close()
	db.SetMaxOpenConns(1)
	root := t.TempDir()
	for name, content := range map[string]string{
		"main.go":      "package main\n\nfunc Hello() {}\n",
		".pando.toml":  "[Remembrances]\nDocumentEmbeddingAPIKey = 'plain-key'\n",
		"secrets.toml": "[db]\npassword = 'plain-key'\n",
		"build.toml":   "[build]\ntarget = 'x'\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(".pando.toml", filepath.Join(root, "link.toml")); err != nil {
		t.Logf("no symbolic links here: %v", err)
	}
	ctx := context.Background()
	insertTestCodeProject(t, db, "proj", root, time.Now())
	emb := &recordingEmbedder{}
	idx := NewCodeIndexer(db, emb, 1)
	indexed := func() string {
		t.Helper()
		files, err := idx.ListIndexedFiles(ctx, root, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(files, " ")
	}

	if err := idx.indexProjectSync(ctx, &IndexingJob{ProjectID: "proj", ProjectPath: root}, nil); err != nil {
		t.Fatal(err)
	}
	if err := idx.ReindexFile(ctx, "proj", ".pando.toml"); err != nil { // what the file watcher calls
		t.Fatal(err)
	}
	if got := indexed(); got != "build.toml main.go" {
		t.Errorf("indexed files = %q", got)
	}
	if sent := emb.sent.String(); sent == "" || strings.Contains(sent, "plain-key") {
		t.Errorf("sent to the embedding provider: %q", sent)
	}

	// An index of an earlier version: the config file with its symbols.
	if _, err := db.Exec(`UPDATE code_files SET file_path = '.pando.toml' WHERE file_path = 'build.toml'`); err != nil {
		t.Fatal(err)
	}
	symbols := func() (toml, other int) {
		t.Helper()
		if err := db.QueryRow(`SELECT count(*) FILTER (WHERE language = 'toml'), count(*) FILTER (WHERE language <> 'toml') FROM code_symbols`).Scan(&toml, &other); err != nil {
			t.Fatal(err)
		}
		return toml, other
	}
	if toml, other := symbols(); toml == 0 || other == 0 {
		t.Fatalf("symbols before the clean-up: %d of the config file, %d others", toml, other)
	}
	if err := idx.RemoveSecretFiles(ctx); err != nil {
		t.Fatal(err)
	}
	if got := indexed(); got != "main.go" {
		t.Errorf("indexed files after the clean-up = %q", got)
	}
	if toml, other := symbols(); toml != 0 || other == 0 {
		t.Errorf("symbols after the clean-up: %d of the config file, %d others", toml, other)
	}

	// A project that is the global config folder itself.
	folder := filepath.Join(t.TempDir(), ".config", "pando")
	insertTestCodeProject(t, db, "global", folder, time.Now())
	if _, err := db.Exec(`INSERT INTO code_files (project_id, file_path, language, file_hash) VALUES ('global', 'config.toml', 'toml', 'x')`); err != nil {
		t.Fatal(err)
	}
	if err := idx.RemoveSecretFiles(ctx); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := db.QueryRow(`SELECT count(*) FROM code_files WHERE project_id = 'global'`).Scan(&left); err != nil || left != 0 {
		t.Errorf("config.toml of the global folder stays in the index (%d, %v)", left, err)
	}
}
