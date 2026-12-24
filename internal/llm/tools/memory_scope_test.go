package tools

import (
	"context"
	"slices"
	"testing"
)

func stubLeg(context.Context, memorySearchQuery) ([]memoryHit, error) { return nil, nil }

func fullMemorySearch() *MemorySearchTool {
	return &MemorySearchTool{
		legs: map[string]memoryLeg{
			memorySourceKB: stubLeg, memorySourceMemories: stubLeg,
			memorySourceEvents: stubLeg, memorySourceCode: stubLeg,
		},
		legacy: map[string]BaseTool{},
	}
}

func only(names ...string) func(string) bool {
	return func(n string) bool { return slices.Contains(names, n) }
}

func TestScopeUnifiedMemoryToolSearch(t *testing.T) {
	got, ok := ScopeUnifiedMemoryTool(fullMemorySearch(), only(kbSearchDocumentsToolName))
	if !ok {
		t.Fatal("kb_search_documents allowed: memory_search should survive")
	}
	if srcs := got.(*MemorySearchTool).sources(); !slices.Equal(srcs, []string{memorySourceKB}) {
		t.Fatalf("sources = %v, want [kb]", srcs)
	}

	got, _ = ScopeUnifiedMemoryTool(fullMemorySearch(), only(hybridSearchRemembrancesToolName, recallToolName))
	if srcs := got.(*MemorySearchTool).sources(); len(srcs) != 4 {
		t.Fatalf("hybrid+recall should cover all four sources, got %v", srcs)
	}

	if _, ok := ScopeUnifiedMemoryTool(fullMemorySearch(), only()); ok {
		t.Fatal("nothing allowed: memory_search should be dropped")
	}
}

func TestScopeUnifiedMemoryToolWrite(t *testing.T) {
	full := &MemoryWriteTool{addDoc: fakeTool{}, remember: fakeTool{}}
	got, ok := ScopeUnifiedMemoryTool(full, only(rememberToolName))
	if !ok {
		t.Fatal("remember allowed: memory_write should survive")
	}
	w := got.(*MemoryWriteTool)
	if w.addDoc != nil || w.remember == nil {
		t.Fatalf("want fact mode only, got addDoc=%v remember=%v", w.addDoc, w.remember)
	}
	if _, ok := ScopeUnifiedMemoryTool(full, only()); ok {
		t.Fatal("nothing allowed: memory_write should be dropped")
	}
}

func TestScopeUnifiedMemoryToolOtherToolUnchanged(t *testing.T) {
	in := fakeTool{}
	got, ok := ScopeUnifiedMemoryTool(in, only())
	if !ok || got != BaseTool(in) {
		t.Fatal("non-memory tools must pass through unchanged")
	}
}

func TestSupersededTools(t *testing.T) {
	if got := SupersededTools(MemoryWriteToolName); !slices.Equal(got, []string{kbAddDocumentToolName, rememberToolName}) {
		t.Fatalf("SupersededTools(memory_write) = %v", got)
	}
	if SupersededTools("bash") != nil {
		t.Fatal("bash supersedes nothing")
	}
}

type fakeTool struct{}

func (fakeTool) Info() ToolInfo { return ToolInfo{Name: "fake"} }
func (fakeTool) Run(context.Context, ToolCall) (ToolResponse, error) {
	return ToolResponse{}, nil
}
