package tools

import (
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/mesnada/conclusion"
	"github.com/digiogithub/pando/internal/mesnada/orchestrator"
	"github.com/digiogithub/pando/pkg/mesnada/models"
)

// fakeAwaitOrchWithMemory adds the optional MemoryLookup capability.
type fakeAwaitOrchWithMemory struct {
	fakeAwaitOrch
	lookup conclusion.MemoryLookup
}

func (f *fakeAwaitOrchWithMemory) MemoryLookup() conclusion.MemoryLookup { return f.lookup }

func TestAwaitMemoryLookup(t *testing.T) {
	if awaitMemoryLookup(&fakeAwaitOrch{}) != nil {
		t.Fatal("orchestrator without the capability must yield nil")
	}
	var nilOrch *orchestrator.Orchestrator
	if awaitMemoryLookup(nilOrch) != nil {
		t.Fatal("nil orchestrator must yield nil")
	}
	lookup := func(ref string) (string, bool, error) {
		if ref == "pando/plan.md" {
			return "# Plan\nbody", true, nil
		}
		return "", false, nil
	}
	orch := &fakeAwaitOrchWithMemory{lookup: lookup}
	got := awaitMemoryLookup(orch)
	if got == nil {
		t.Fatal("expected the orchestrator's lookup")
	}

	task := &models.Task{
		ID:     "t1",
		Status: models.TaskStatusCompleted,
		Conclusion: &models.Conclusion{
			Status:     "success",
			Summary:    "done",
			MemoryRefs: []string{"pando/plan.md", "gone"},
		},
	}
	resp := awaitAlreadySatisfiedResponse(orchestrator.AwaitPolicyAll, []*models.Task{task}, got)
	if !strings.Contains(resp.Content, "pando/plan.md (Plan)") || !strings.Contains(resp.Content, "gone (missing)") {
		t.Fatalf("memory refs not resolved:\n%s", resp.Content)
	}
}
