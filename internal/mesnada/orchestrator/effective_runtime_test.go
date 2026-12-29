package orchestrator

import (
	"testing"

	"github.com/digiogithub/pando/pkg/mesnada/models"
)

// TestTryStartWarmRecordsEffectiveRuntime: the model/persona reported by the warm
// child land on the task; a missing persona falls back to the requested one.
func TestTryStartWarmRecordsEffectiveRuntime(t *testing.T) {
	resolver := &fakeWarmResolver{result: &WarmRunResult{
		ChildSessionID: "child-1",
		Output:         "done",
		Model:          "copilot.gpt-x",
	}}
	o := newWarmOrch(t, DelegationConfig{Enabled: true, ReuseWarmInstances: true, SynthesizeFallback: true}, resolver)
	task := warmTask()
	task.Model = "requested-model"
	task.Persona = "coder"
	if err := o.store.Save(task); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if !o.tryStartWarm(task) {
		t.Fatal("tryStartWarm returned false")
	}
	if task.EffectiveModel != "copilot.gpt-x" {
		t.Errorf("EffectiveModel = %q, want child-reported model", task.EffectiveModel)
	}
	if task.EffectivePersona != "coder" {
		t.Errorf("EffectivePersona = %q, want requested persona fallback", task.EffectivePersona)
	}
	stored, err := o.store.Get(task.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if stored.EffectiveModel != "copilot.gpt-x" {
		t.Errorf("stored EffectiveModel = %q", stored.EffectiveModel)
	}

	resolver.result = &WarmRunResult{ChildSessionID: "child-2", Output: "done", Persona: "reviewer"}
	task2 := warmTask()
	task2.ID = "task-warm-2"
	task2.Persona = "coder"
	_ = o.store.Save(task2)
	o.tryStartWarm(task2)
	if task2.EffectivePersona != "reviewer" || task2.EffectiveModel != "" {
		t.Errorf("runtime = (%q, %q), want ('', reviewer)", task2.EffectiveModel, task2.EffectivePersona)
	}
}

func TestSetColdEffectiveRuntime(t *testing.T) {
	task := &models.Task{Model: "gpt-x", Persona: "coder"}
	setColdEffectiveRuntime(task, models.EngineClaude)
	if task.EffectiveModel != "gpt-x" || task.EffectivePersona != "coder" {
		t.Fatalf("cold runtime = (%q, %q)", task.EffectiveModel, task.EffectivePersona)
	}

	// ACP agent engines store the agent id in Model: no model recorded.
	acp := &models.Task{Model: "my-agent"}
	setColdEffectiveRuntime(acp, models.EngineACPCustom)
	if acp.EffectiveModel != "" {
		t.Fatalf("ACP EffectiveModel = %q, want empty", acp.EffectiveModel)
	}

	// Already-set values are kept.
	pre := &models.Task{Model: "a", EffectiveModel: "provider.a"}
	setColdEffectiveRuntime(pre, models.EnginePando)
	if pre.EffectiveModel != "provider.a" {
		t.Fatalf("EffectiveModel overwritten: %q", pre.EffectiveModel)
	}
	setColdEffectiveRuntime(nil, models.EnginePando) // nil-safe
}
