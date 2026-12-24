package config

import "testing"

func TestNestedContextFilesEnabled(t *testing.T) {
	var nilCfg *Config
	if !nilCfg.NestedContextFilesEnabled() {
		t.Fatal("nil config must default to enabled")
	}
	if !(&Config{}).NestedContextFilesEnabled() {
		t.Fatal("unset must default to enabled")
	}
	off := false
	if (&Config{NestedContextFiles: &off}).NestedContextFilesEnabled() {
		t.Fatal("explicit false must disable")
	}
}

func TestPrioritizedProjectContextNames(t *testing.T) {
	names := PrioritizedProjectContextNames()
	if len(names) == 0 || names[0] != "AGENTS.md" || names[len(names)-1] != "CLAUDE.md" {
		t.Fatalf("names = %v", names)
	}
}
