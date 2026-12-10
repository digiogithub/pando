package config

import "testing"

func TestSetModesDefaultPersistReload(t *testing.T) {
	isolateGlobalConfig(t)
	dir := t.TempDir()
	if _, err := Load(dir, false); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := SetModesDefault(" write "); err != nil {
		t.Fatalf("SetModesDefault: %v", err)
	}
	if got := Get().Modes.Default; got != "write" {
		t.Fatalf("in-memory default = %q", got)
	}
	ResetForTests()
	if _, err := Load(dir, false); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := Get().Modes.Default; got != "write" {
		t.Fatalf("reloaded default = %q", got)
	}
}
