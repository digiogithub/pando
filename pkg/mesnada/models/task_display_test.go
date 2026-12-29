package models

import "testing"

func TestTaskDisplayModelPersona(t *testing.T) {
	var nilTask *Task
	if nilTask.DisplayModel() != "" || nilTask.DisplayPersona() != "" {
		t.Fatal("nil task must display empty")
	}
	task := &Task{Model: "req", Persona: "p-req"}
	if task.DisplayModel() != "req" || task.DisplayPersona() != "p-req" {
		t.Fatalf("fallback = (%q, %q)", task.DisplayModel(), task.DisplayPersona())
	}
	task.EffectiveModel, task.EffectivePersona = "prov.req", "p-eff"
	if task.DisplayModel() != "prov.req" || task.DisplayPersona() != "p-eff" {
		t.Fatalf("effective = (%q, %q)", task.DisplayModel(), task.DisplayPersona())
	}
}
