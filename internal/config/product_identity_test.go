package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/digiogithub/pando/pkg/product"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestDefaultIdentityLocationsUnchanged pins the locations of a plain Pando
// build: no registered product means exactly the pre-CORE-23 names.
func TestDefaultIdentityLocationsUnchanged(t *testing.T) {
	restore := product.SetForTesting(product.Identity{})
	defer restore()
	IsolateForTests(t)
	home := os.Getenv("HOME")

	if got := ConfigFileNames(); got[0] != ".pando.toml" || got[1] != ".pando.json" {
		t.Fatalf("ConfigFileNames = %v", got)
	}
	if ProjectDirName() != ".pando" || defaultDataDirectory() != ".pando" || localConfigFilename() != ".pando.toml" {
		t.Fatalf("project names = %s %s %s", ProjectDirName(), defaultDataDirectory(), localConfigFilename())
	}
	if got, want := GlobalConfigDir(), filepath.Join(home, ".config", "pando"); got != want {
		t.Fatalf("GlobalConfigDir = %s, want %s", got, want)
	}
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	if got, want := GlobalConfigDir(), filepath.Join(xdg, "pando"); got != want {
		t.Fatalf("GlobalConfigDir (XDG) = %s, want %s", got, want)
	}

	project := filepath.Join(home, "work", "repo")
	writeTestFile(t, filepath.Join(project, ".pando.toml"), "")
	if got := FindLocalConfigFile(filepath.Join(project)); got != filepath.Join(project, ".pando.toml") {
		t.Fatalf("FindLocalConfigFile = %q", got)
	}
}

// TestRegisteredIdentityChangesDiscoveryAndFolders checks that a registered
// product reads only its own config file names, keeps its own folders, and
// gets its Adopt hook called before discovery.
func TestRegisteredIdentityChangesDiscoveryAndFolders(t *testing.T) {
	var adopted []string
	restore := product.SetForTesting(product.Identity{
		Name:  "acme-agent",
		Adopt: func(dir string) { adopted = append(adopted, dir) },
	})
	defer restore()
	IsolateForTests(t)
	home := os.Getenv("HOME")

	if ProjectDirName() != ".acme-agent" || localConfigFilename() != ".acme-agent.toml" {
		t.Fatalf("project names = %s %s", ProjectDirName(), localConfigFilename())
	}
	if got, want := GlobalConfigDir(), filepath.Join(home, ".config", "acme-agent"); got != want {
		t.Fatalf("GlobalConfigDir = %s, want %s", got, want)
	}

	// A Pando config next to the project is not this product's: discovery
	// skips it and finds the product's own file further up.
	root := filepath.Join(home, "work")
	project := filepath.Join(root, "repo")
	writeTestFile(t, filepath.Join(project, ".pando.toml"), "")
	writeTestFile(t, filepath.Join(root, ".acme-agent.toml"), "")

	got := FindLocalConfigFile(project)
	if want := filepath.Join(root, ".acme-agent.toml"); got != want {
		t.Fatalf("FindLocalConfigFile = %q, want %q", got, want)
	}
	absProject, _ := filepath.Abs(project)
	if len(adopted) != 2 || adopted[0] != "" || adopted[1] != absProject {
		t.Fatalf("Adopt calls = %q, want user level then the project", adopted)
	}

	// Discovery again for the same directory does not adopt again.
	FindLocalConfigFile(project)
	if len(adopted) != 2 {
		t.Fatalf("Adopt ran again: %q", adopted)
	}
}

// TestLoadAdoptsUserLevelBeforeReadingConfig checks that the user-level Adopt
// runs before the global config is read, so a file it imports is loaded.
func TestLoadAdoptsUserLevelBeforeReadingConfig(t *testing.T) {
	IsolateForTests(t)
	home := os.Getenv("HOME")
	restore := product.SetForTesting(product.Identity{
		Name: "acme-agent",
		Adopt: func(dir string) {
			if dir == "" {
				writeTestFile(t, filepath.Join(home, ".acme-agent.toml"), "[TUI]\nTheme = 'imported-theme'\n")
			}
		},
	})
	defer restore()

	work := t.TempDir()
	cfg, err := Load(work, false)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.TUI.Theme != "imported-theme" {
		t.Fatalf("TUI.Theme = %q, want the value from the adopted config", cfg.TUI.Theme)
	}
	if cfg.Data.Directory != ".acme-agent" {
		t.Fatalf("Data.Directory = %q, want .acme-agent", cfg.Data.Directory)
	}
}
