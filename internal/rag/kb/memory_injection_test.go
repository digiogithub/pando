package kb

import (
	"context"
	"strings"
	"testing"
)

func TestGetMemoriesForInjectionSelectsRealMemoriesWithinRenderedBudget(t *testing.T) {
	db := openTestKBDB(t)
	db.SetMaxOpenConns(1)
	store := NewKBStore(db, fakeEmbedder{}, 0, 0)
	ctx := context.Background()

	big := "zebra " + strings.Repeat("long content ", 400) // >> budget when counted raw
	for _, o := range []MemoryUpsertOptions{
		{FilePath: "memory/a.md", Key: "a", Content: big},
		{FilePath: "memory/b.md", Key: "b", Content: "zebra short fact b"},
		{FilePath: "memory/c.md", Key: "c", Content: "zebra short fact c"},
		{FilePath: "memory/out.md", Key: "out", Content: "zebra outdated fact"},
	} {
		if _, err := store.UpsertMemory(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	// A document ABOUT memory: tagged "memory", but no key and not under memory/.
	if err := store.AddDocument(ctx, "plans/memory-survey.md", "zebra analysis of memory systems",
		InjectTagsIntoMetadata(nil, []string{"memory"})); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE kb_documents SET outdated = 1 WHERE memory_key = 'out'`); err != nil {
		t.Fatal(err)
	}

	got, err := store.GetMemoriesForInjection(ctx, "zebra", 5, 500, nil)
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]bool{}
	for _, r := range got {
		paths[r.Document.FilePath] = true
	}
	if paths["plans/memory-survey.md"] {
		t.Errorf("topic document selected as memory: %v", paths)
	}
	if paths["memory/out.md"] {
		t.Errorf("outdated memory selected: %v", paths)
	}
	if !paths["memory/b.md"] || !paths["memory/c.md"] {
		t.Errorf("short memories missing (oversized item must be skipped, not empty the block): %v", paths)
	}
}

func TestRenderedMemoryLenCapsContent(t *testing.T) {
	d := Document{Content: strings.Repeat("x", 5000)}
	if n := renderedMemoryLen(d); n != memoryLineMaxRunes {
		t.Fatalf("renderedMemoryLen = %d, want %d", n, memoryLineMaxRunes)
	}
}
