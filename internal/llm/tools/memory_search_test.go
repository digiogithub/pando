package tools

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/rag"
	"github.com/digiogithub/pando/internal/rag/kb"
)

func hitsOf(keys ...string) []memoryHit {
	out := make([]memoryHit, len(keys))
	for i, k := range keys {
		out[i] = memoryHit{Key: k, Title: k}
	}
	return out
}

func staticLeg(h []memoryHit) memoryLeg {
	return func(context.Context, memorySearchQuery) ([]memoryHit, error) { return slices.Clone(h), nil }
}

func TestMemorySearchFusesByRank(t *testing.T) {
	tool := &MemorySearchTool{legs: map[string]memoryLeg{
		memorySourceKB:     staticLeg(hitsOf("doc:a.md", "doc:shared.md", "doc:c.md")),
		memorySourceEvents: staticLeg(hitsOf("doc:shared.md", "event:1")),
	}}
	resp, err := tool.Run(context.Background(), ToolCall{Name: MemorySearchToolName, Input: `{"query":"q"}`})
	if err != nil || resp.IsError {
		t.Fatalf("Run: %v %s", err, resp.Content)
	}
	// shared.md (ranks 2 and 1) beats a.md (rank 1 once); then event:1
	// (rank 2), then c.md (rank 3).
	want := []string{"1. [kb+events] doc:shared.md", "2. [kb] doc:a.md", "3. [events] event:1", "4. [kb] doc:c.md"}
	last := -1
	for _, w := range want {
		i := strings.Index(resp.Content, w)
		if i < 0 || i < last {
			t.Fatalf("expected %q in order in:\n%s", w, resp.Content)
		}
		last = i
	}
}

func TestMemorySearchRunsLegsInParallelAndSurvivesAFailingLeg(t *testing.T) {
	// Every leg waits until all three have started: only a parallel run
	// gets past the barrier before the timeout.
	var started sync.WaitGroup
	started.Add(3)
	barrier := func(h []memoryHit, err error) memoryLeg {
		return func(ctx context.Context, _ memorySearchQuery) ([]memoryHit, error) {
			started.Done()
			done := make(chan struct{})
			go func() { started.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				return nil, errors.New("legs did not run in parallel")
			}
			return h, err
		}
	}
	tool := &MemorySearchTool{legs: map[string]memoryLeg{
		memorySourceKB:     barrier(hitsOf("doc:plan.md"), nil),
		memorySourceEvents: barrier(nil, errors.New("events store locked")),
		memorySourceCode:   barrier(hitsOf("code:p:main.go:1:main"), nil),
	}}
	resp, err := tool.Run(context.Background(), ToolCall{Name: MemorySearchToolName, Input: `{"query":"q"}`})
	if err != nil || resp.IsError {
		t.Fatalf("Run: %v %s", err, resp.Content)
	}
	for _, w := range []string{"doc:plan.md", "code:p:main.go:1:main", "events failed: events store locked", "2 result(s)"} {
		if !strings.Contains(resp.Content, w) {
			t.Fatalf("missing %q in:\n%s", w, resp.Content)
		}
	}
	if strings.Contains(resp.Content, "did not run in parallel") {
		t.Fatalf("legs ran sequentially:\n%s", resp.Content)
	}
}

func TestMemorySearchSourcesAndFilters(t *testing.T) {
	var got []string
	var mu sync.Mutex
	rec := func(name string) memoryLeg {
		return func(context.Context, memorySearchQuery) ([]memoryHit, error) {
			mu.Lock()
			got = append(got, name)
			mu.Unlock()
			return nil, nil
		}
	}
	tool := &MemorySearchTool{legs: map[string]memoryLeg{
		memorySourceKB: rec("kb"), memorySourceMemories: rec("memories"), memorySourceEvents: rec("events"),
	}}
	run := func(input string) string {
		got = nil
		resp, err := tool.Run(context.Background(), ToolCall{Name: MemorySearchToolName, Input: input})
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(got)
		return resp.Content
	}
	run(`{"query":"q","sources":["events","sessions","kb"]}`)
	if !slices.Equal(got, []string{"events", "kb"}) {
		t.Fatalf("sources = %v", got)
	}
	// A path_prefix or tags filter only describes KB documents.
	run(`{"query":"q","path_prefix":"pando/plans/"}`)
	if !slices.Equal(got, []string{"kb"}) {
		t.Fatalf("filtered sources = %v", got)
	}
	out := run(`{"query":"q","sources":"code,memory"}`)
	if !slices.Equal(got, []string{"memories"}) || !strings.Contains(out, `source "code" is not configured`) {
		t.Fatalf("sources = %v, out = %s", got, out)
	}
}

func TestMemorySearchSchemaOnlyExposesConfiguredSources(t *testing.T) {
	store, _ := openKBSearchTestStore(t, kbSearchTestEmbedder{dim: 3})

	// KB only (remembrances' events/code absent, memories off): no source
	// choice, no code parameter.
	info := NewMemorySearchTool(&rag.RemembrancesService{KB: store}, false, 0).Info()
	for _, p := range []string{"sources", "project_ids"} {
		if _, ok := info.Parameters[p]; ok {
			t.Fatalf("KB-only schema exposes %q", p)
		}
	}
	if strings.Contains(info.Description, "(code)") || strings.Contains(info.Description, "(events)") {
		t.Fatalf("description names absent sources: %s", info.Description)
	}

	info = NewMemorySearchTool(&rag.RemembrancesService{KB: store}, true, 0).Info()
	src, ok := info.Parameters["sources"].(map[string]any)
	if !ok {
		t.Fatal("sources missing with two sources")
	}
	enum := src["items"].(map[string]any)["enum"].([]string)
	if !slices.Equal(enum, []string{"kb", "memories"}) {
		t.Fatalf("enum = %v", enum)
	}

	// The write tool hides fact mode when memories are off.
	if _, ok := NewMemoryWriteTool(store, false, 0).Info().Parameters["key"]; ok {
		t.Fatal("memory_write exposes key with memories disabled")
	}
	if _, ok := NewMemoryWriteTool(store, true, 0).Info().Parameters["key"]; !ok {
		t.Fatal("memory_write lacks key with memories enabled")
	}
}

type recordingTool struct {
	name  string
	calls []ToolCall
}

func (r *recordingTool) Info() ToolInfo { return ToolInfo{Name: r.name} }
func (r *recordingTool) Run(_ context.Context, c ToolCall) (ToolResponse, error) {
	r.calls = append(r.calls, c)
	return NewTextResponse("legacy " + r.name), nil
}

func TestSupersededNamesAliasTheUnifiedTools(t *testing.T) {
	for name, want := range map[string]string{
		"kb_search_documents": MemorySearchToolName, "hybrid_search_remembrances": MemorySearchToolName,
		"search_events": MemorySearchToolName, "recall": MemorySearchToolName,
		"remember": MemoryWriteToolName, "kb_add_document": MemoryWriteToolName,
	} {
		if got := ResolveToolAlias(name); got != want {
			t.Errorf("ResolveToolAlias(%q) = %q, want %q", name, got, want)
		}
		// Deferred only next to the unified tool (see the discovery policy).
		if IsDeferredBuiltin(name) || SupersedingTool(name) != want {
			t.Errorf("%s: static deferral %v, superseded by %q", name, IsDeferredBuiltin(name), SupersedingTool(name))
		}
		// The discovery policy forces CrossModelAliasNames visible, so the
		// superseded names must not be in it.
		if slices.Contains(CrossModelAliasNames(), name) {
			t.Errorf("%s must not be a cross-model alias", name)
		}
	}
	for _, n := range []string{MemorySearchToolName, MemoryWriteToolName} {
		if IsDeferredBuiltin(n) || !IsBuiltinTool(n) {
			t.Errorf("%s must be a visible builtin", n)
		}
	}

	// A call under a legacy name runs the legacy implementation untouched.
	legacy := &recordingTool{name: kbSearchDocumentsToolName}
	tool := &MemorySearchTool{legs: map[string]memoryLeg{}, legacy: map[string]BaseTool{kbSearchDocumentsToolName: legacy}}
	resp, err := tool.Run(context.Background(), ToolCall{Name: "kb_search_documents", Input: `{"query":"q","sort_by_date":true}`})
	if err != nil || resp.Content != "legacy kb_search_documents" || len(legacy.calls) != 1 || !strings.Contains(legacy.calls[0].Input, "sort_by_date") {
		t.Fatalf("legacy routing: %v %q %+v", err, resp.Content, legacy.calls)
	}
	// A legacy name whose tool is not configured gets an actionable error.
	resp, _ = tool.Run(context.Background(), ToolCall{Name: "recall", Input: `{"query":"q"}`})
	if !resp.IsError || !strings.Contains(resp.Content, "use memory_search") {
		t.Fatalf("recall without memories: %q", resp.Content)
	}
}

// openMemoryTestStore is the KB search store plus the memory-key index the
// memory upsert relies on (migration 20260611000001_add_kb_memory.sql).
func openMemoryTestStore(t *testing.T) *kb.KBStore {
	t.Helper()
	store, db := openKBSearchTestStore(t, kbSearchTestEmbedder{dim: 3})
	if _, err := db.Exec(`CREATE UNIQUE INDEX idx_kb_documents_memory_key ON kb_documents(memory_key) WHERE memory_key != ''`); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestMemoryWriteBothModes(t *testing.T) {
	store := openMemoryTestStore(t)
	if err := store.ConfigureFilesystemMirror(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	w := NewMemoryWriteTool(store, true, 30)
	run := func(name string, in map[string]any) ToolResponse {
		raw, _ := json.Marshal(in)
		resp, err := w.Run(ctx, ToolCall{Name: name, Input: string(raw)})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// Fact mode: key-based upsert.
	if r := run(MemoryWriteToolName, map[string]any{"key": "project.test_command", "content": "go test ./..."}); r.IsError {
		t.Fatalf("fact: %s", r.Content)
	}
	if r := run(MemoryWriteToolName, map[string]any{"key": "project.test_command", "content": "go test ./... -count=1"}); r.IsError || !strings.Contains(r.Content, "updated") {
		t.Fatalf("fact upsert: %s", r.Content)
	}
	doc, err := store.GetMemoryByKey(ctx, "project.test_command")
	if err != nil || doc == nil || !strings.Contains(doc.Content, "-count=1") {
		t.Fatalf("memory by key = %+v, %v", doc, err)
	}

	// Document mode: a KB document with tags.
	if r := run(MemoryWriteToolName, map[string]any{"file_path": "pando/changes/x.md", "content": "# X\nbody", "tags": []string{"change"}}); r.IsError {
		t.Fatalf("document: %s", r.Content)
	}
	d, err := store.GetDocument(ctx, "pando/changes/x.md")
	if err != nil || d == nil || !slices.Contains(d.Tags, "change") {
		t.Fatalf("document = %+v, %v", d, err)
	}

	// Both or neither are refused.
	if r := run(MemoryWriteToolName, map[string]any{"key": "k", "file_path": "p.md", "content": "c"}); !r.IsError {
		t.Fatal("key+file_path accepted")
	}
	if r := run(MemoryWriteToolName, map[string]any{"content": "c"}); !r.IsError {
		t.Fatal("neither key nor file_path accepted")
	}

	// Legacy names run the legacy tools with their own parameters.
	if r := run("remember", map[string]any{"key": "user.lang", "content": "es"}); r.IsError {
		t.Fatalf("remember alias: %s", r.Content)
	}
	if r := run("kb_add_document", map[string]any{"file_path": "notes/y.md", "content": "y"}); r.IsError || !strings.Contains(r.Content, "Document added") {
		t.Fatalf("kb_add_document alias: %s", r.Content)
	}

	// Memories off: fact mode refused, documents still work.
	off := NewMemoryWriteTool(store, false, 0)
	raw, _ := json.Marshal(map[string]any{"key": "k", "content": "c"})
	if r, _ := off.Run(ctx, ToolCall{Name: MemoryWriteToolName, Input: string(raw)}); !r.IsError {
		t.Fatal("fact mode accepted with memories disabled")
	}
}

func TestMemorySearchOverRealKBAndMemories(t *testing.T) {
	store := openMemoryTestStore(t)
	if err := store.ConfigureFilesystemMirror(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.AddDocument(ctx, "pando/plans/zebra.md", "zebra migration plan", nil); err != nil {
		t.Fatal(err)
	}
	w := NewMemoryWriteTool(store, true, 30)
	if r, _ := w.Run(ctx, ToolCall{Name: MemoryWriteToolName, Input: `{"key":"project.zebra","content":"zebra uses port 9000"}`}); r.IsError {
		t.Fatal(r.Content)
	}
	s := NewMemorySearchTool(&rag.RemembrancesService{KB: store}, true, 30)
	resp, err := s.Run(ctx, ToolCall{Name: MemorySearchToolName, Input: `{"query":"zebra"}`})
	if err != nil || resp.IsError {
		t.Fatalf("%v %s", err, resp.Content)
	}
	for _, w := range []string{"pando/plans/zebra.md", "zebra uses port 9000", "over kb, memories"} {
		if !strings.Contains(resp.Content, w) {
			t.Fatalf("missing %q in:\n%s", w, resp.Content)
		}
	}
}
