package config

import (
	"strings"
	"testing"
)

// The embedded Mesnada server has no token, so a new project names loopback.
func TestConfigTemplateBindsMesnadaToLoopback(t *testing.T) {
	_, section, ok := strings.Cut(DefaultConfigTemplate, "[Mesnada.Server]")
	if !ok || !strings.HasPrefix(strings.TrimSpace(section), "Host = '127.0.0.1'") {
		t.Fatalf("template has %.40q", section)
	}
}
