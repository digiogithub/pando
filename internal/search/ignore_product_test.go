package search

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/digiogithub/pando/pkg/product"
)

// writeIgnore writes an ignore file in dir with a single pattern.
func writeIgnore(t *testing.T, dir, name, pattern string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(pattern+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestDefaultProductReadsPandoIgnoreOnly covers the unchanged free build:
// .gitignore and .pandoignore apply, a file named for another product does not.
func TestDefaultProductReadsPandoIgnoreOnly(t *testing.T) {
	restore := product.SetForTesting(product.Identity{})
	defer restore()
	dir := t.TempDir()
	writeIgnore(t, dir, ".pandoignore", "from-pando.txt")
	writeIgnore(t, dir, ".acme-agentignore", "from-acme.txt")

	m, err := LoadIgnoreFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !m.Matches(filepath.Join(dir, "from-pando.txt"), false) {
		t.Error(".pandoignore was not applied")
	}
	if m.Matches(filepath.Join(dir, "from-acme.txt"), false) {
		t.Error("another product's ignore file was applied by the default build")
	}
}

// TestRenamedProductReadsItsOwnAndPandoIgnore covers CORE-23: a composed
// product reads its own ignore file and, read-only, the .pandoignore files
// that already exist in the project.
func TestRenamedProductReadsItsOwnAndPandoIgnore(t *testing.T) {
	restore := product.SetForTesting(product.Identity{})
	defer restore()
	product.Register(product.Identity{Name: "acme-agent"})
	dir := t.TempDir()
	writeIgnore(t, dir, ".pandoignore", "from-pando.txt")
	writeIgnore(t, dir, ".acme-agentignore", "from-acme.txt")

	m, err := LoadIgnoreFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"from-pando.txt", "from-acme.txt"} {
		if !m.Matches(filepath.Join(dir, name), false) {
			t.Errorf("%s was not ignored", name)
		}
	}

	nested := filepath.Join(dir, "sub")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	writeIgnore(t, nested, ".acme-agentignore", "nested.txt")
	m.AddDir(nested)
	if !m.Matches(filepath.Join(nested, "nested.txt"), false) {
		t.Error("a nested product ignore file was not applied by AddDir")
	}
}
