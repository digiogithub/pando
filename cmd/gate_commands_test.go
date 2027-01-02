package cmd

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// commandsWithoutModels load the configuration but never call a model provider
// or an embedder, so they do not need the extensions. Add a command here only
// when that is true of it: one that does call them must load the extensions
// (app.New, api.NewServer or extensions.LoadStandalone), or it ignores the start-up gate, the
// configuration overlay and the headers an extension imposes.
var commandsWithoutModels = map[string]bool{
	"agentvcs.go": true, "db.go": true, "design.go": true,
	"extensions.go": true,
	"gain.go":       true, "kb.go": true, "mcp.go": true, "project.go": true,
	"sandbox.go": true, "skills.go": true, "skills_proposals.go": true,
	"skills_usage.go": true, "telemetry.go": true, "evaluator.go": true,
	"trust.go": true,
}

func TestEveryCommandThatLoadsConfigDecidesAboutExtensions(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	loads := regexp.MustCompile(`config\.Load\(`)
	extends := regexp.MustCompile(`LoadStandalone\(|LoadConfigPhase\(|app\.New\w*\(|api\.NewServer\(`)
	for _, f := range files {
		if regexp.MustCompile(`_test\.go$`).MatchString(f) || commandsWithoutModels[f] {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if loads.Match(src) && !extends.Match(src) {
			t.Errorf("%s loads the configuration and no extension: load them, or list it as a command that calls no model", f)
		}
	}
}
