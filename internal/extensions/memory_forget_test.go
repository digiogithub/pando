package extensions

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite"

	"github.com/digiogithub/pando/internal/db"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/rag/kb"
	"github.com/digiogithub/pando/pkg/extension"
)

type flatEmbedder struct{}

func (flatEmbedder) EmbedDocuments(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range out {
		out[i] = []float32{1, 0, 0}
	}
	return out, nil
}
func (flatEmbedder) EmbedQuery(context.Context, string) ([]float32, error) {
	return []float32{1, 0, 0}, nil
}
func (flatEmbedder) Dimension() int { return 3 }

// TestForgetReachesOnlyTheSharedScopes: with the real schema, the forget tool
// tells the sink about a shared memory and never about a private one, not even
// when documents without a scope are shared.
func TestForgetReachesOnlyTheSharedScopes(t *testing.T) {
	conn, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "pando.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	goose.SetBaseFS(db.FS)
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatal(err)
	}
	if err := goose.Up(conn, "migrations"); err != nil {
		t.Fatal(err)
	}
	store := kb.NewKBStore(conn, flatEmbedder{}, 0, 0)
	sink := &sinkExt{baseExt: baseExt{id: "memory.sink.corp"}}
	p := NewMemoryPublisher(managerWith(t, sink), syncCfg("project/", ""), nil)
	t.Cleanup(p.Close)

	ctx := context.Background()
	for key, scope := range map[string]string{"shared": "project/", "private": "session/1"} {
		if _, err := store.UpsertMemory(ctx, kb.MemoryUpsertOptions{FilePath: "memory/" + key + ".md", Key: key, Scope: scope, Content: "fact"}); err != nil {
			t.Fatal(err)
		}
	}
	store.SetWriteObserver(p.Observer())
	forget := tools.NewForgetTool(store)
	for _, key := range []string{"private", "shared"} {
		res, err := forget.Run(ctx, tools.ToolCall{Input: `{"key":"` + key + `"}`})
		if err != nil || res.IsError {
			t.Fatalf("forget %s: %v %s", key, err, res.Content)
		}
	}

	got := sink.seen()
	if len(got) != 1 {
		t.Fatalf("the sink got %d events, want only the shared delete: %+v", len(got), got)
	}
	if ev := got[0]; ev.Op != extension.MemoryDeleted || ev.Kind != extension.KindMemory || ev.Key != "shared" || ev.Scope != "project/" {
		t.Errorf("event = %+v", ev)
	}
}
