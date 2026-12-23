package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSkillManagerLoadCacheAndRecall(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	alphaPath := writeSkillFixture(t, root, "alpha", "Alpha instructions.", map[string]string{"guide.txt": "alpha resource"})
	betaPath := writeSkillFixture(t, root, "beta", "Beta instructions.", nil)

	manager := NewSkillManager(1)
	if err := manager.LoadAll([]string{filepath.Dir(alphaPath), filepath.Dir(betaPath)}); err != nil {
		t.Fatalf("LoadAll() error = %v", err)
	}

	metadata := manager.GetAllMetadata()
	if len(metadata) != 2 {
		t.Fatalf("expected 2 metadata entries, got %d", len(metadata))
	}

	alphaInstructions, err := manager.GetInstructions("alpha")
	if err != nil {
		t.Fatalf("GetInstructions(alpha) error = %v", err)
	}
	if alphaInstructions != "Alpha instructions." {
		t.Fatalf("unexpected alpha instructions %q", alphaInstructions)
	}

	resource, err := manager.GetResource("alpha", "guide.txt")
	if err != nil {
		t.Fatalf("GetResource(alpha) error = %v", err)
	}
	if string(resource) != "alpha resource" {
		t.Fatalf("unexpected resource content %q", string(resource))
	}

	if _, err := manager.GetInstructions("beta"); err != nil {
		t.Fatalf("GetInstructions(beta) error = %v", err)
	}
	if manager.skills["alpha"].LoadedLevel != LevelMetadata {
		t.Fatalf("expected alpha to be evicted, got level %v", manager.skills["alpha"].LoadedLevel)
	}

	if err := manager.Recall("alpha"); err != nil {
		t.Fatalf("Recall(alpha) error = %v", err)
	}
	if manager.skills["alpha"].Instructions != "Alpha instructions." {
		t.Fatalf("expected alpha instructions to reload, got %q", manager.skills["alpha"].Instructions)
	}
}

func TestSkillManagerRejectsEscapingResources(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	skillPath := writeSkillFixture(t, root, "alpha", "Alpha instructions.", nil)
	outsidePath := filepath.Join(root, "outside.txt")
	if err := os.WriteFile(outsidePath, []byte("outside"), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}

	manager := NewSkillManager(1)
	if err := manager.LoadAll([]string{skillPath}); err != nil {
		t.Fatalf("LoadAll() error = %v", err)
	}

	if _, err := manager.GetResource("alpha", "../outside.txt"); err == nil {
		t.Fatalf("expected escaping resource path to fail")
	}
}

func TestSkillManagerSetLoaded(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	skillPath := writeSkillFixture(t, root, "alpha", "Alpha instructions.", nil)

	manager := NewSkillManager(1)
	if err := manager.LoadAll([]string{skillPath}); err != nil {
		t.Fatalf("LoadAll() error = %v", err)
	}

	if manager.IsLoaded("alpha") {
		t.Fatalf("expected alpha to start unloaded")
	}

	if err := manager.SetLoaded("alpha", true); err != nil {
		t.Fatalf("SetLoaded(alpha, true) error = %v", err)
	}
	if !manager.IsLoaded("alpha") {
		t.Fatalf("expected alpha to be loaded")
	}

	if err := manager.SetLoaded("alpha", false); err != nil {
		t.Fatalf("SetLoaded(alpha, false) error = %v", err)
	}
	if manager.IsLoaded("alpha") {
		t.Fatalf("expected alpha to be unloaded")
	}
	if manager.skills["alpha"].LoadedLevel != LevelMetadata {
		t.Fatalf("expected alpha level to reset to metadata, got %v", manager.skills["alpha"].LoadedLevel)
	}
}

func writeSkillFixture(t *testing.T, root, name, instructions string, resources map[string]string) string {
	t.Helper()

	skillDir := filepath.Join(root, name)
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatalf("mkdir skill dir: %v", err)
	}

	skillPath := filepath.Join(skillDir, SkillFileName)
	content := "---\nname: " + name + "\n---\n" + instructions + "\n"
	if err := os.WriteFile(skillPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write skill file: %v", err)
	}

	for relativePath, resourceContent := range resources {
		resourcePath := filepath.Join(skillDir, relativePath)
		if err := os.MkdirAll(filepath.Dir(resourcePath), 0o755); err != nil {
			t.Fatalf("mkdir resource dir: %v", err)
		}
		if err := os.WriteFile(resourcePath, []byte(resourceContent), 0o644); err != nil {
			t.Fatalf("write resource file: %v", err)
		}
	}

	return skillPath
}

func writeSkillDir(t *testing.T, root, name, desc, body string) string {
	t.Helper()
	d := filepath.Join(root, name)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(d, SkillFileName)
	if err := os.WriteFile(p, []byte("---\nname: "+name+"\ndescription: "+desc+"\n---\n"+body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestManagerRefreshPicksUpChangesAndNewSkills(t *testing.T) {
	root := t.TempDir()
	p := writeSkillDir(t, root, "alpha", "first", "v1 body")
	m := NewSkillManager(5)
	if err := m.LoadAll([]string{p}); err != nil {
		t.Fatal(err)
	}
	m.SetDiscoveryPaths([]string{root})
	if got, _ := m.GetInstructions("alpha"); !strings.Contains(got, "v1 body") {
		t.Fatalf("got %q", got)
	}

	// Edit in place (size changes): instructions and metadata are served fresh.
	if err := os.WriteFile(p, []byte("---\nname: alpha\ndescription: second\n---\nv2 body longer"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.GetInstructions("alpha"); !strings.Contains(got, "v2 body") {
		t.Fatalf("stale instructions: %q", got)
	}
	if md := m.GetAllMetadata(); len(md) != 1 || md[0].Description != "second" {
		t.Fatalf("metadata not refreshed: %+v", md)
	}

	// New skill appears after a forced reload; removed one disappears.
	writeSkillDir(t, root, "beta", "new", "b")
	if !m.Reload() {
		t.Fatal("Reload reported no change")
	}
	if !m.Exists("beta") {
		t.Fatal("new skill not discovered")
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	m.RefreshIfChanged()
	if m.Exists("alpha") {
		t.Fatal("removed skill still listed")
	}
}

func TestManagerListResources(t *testing.T) {
	root := t.TempDir()
	p := writeSkillDir(t, root, "res", "d", "b")
	dir := filepath.Dir(p)
	for _, f := range []string{"scripts/run.sh", "references/api.md", ".hidden/x", "a.txt"} {
		full := filepath.Join(dir, f)
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		_ = os.WriteFile(full, []byte("x"), 0o644)
	}
	m := NewSkillManager(5)
	if err := m.LoadAll([]string{p}); err != nil {
		t.Fatal(err)
	}
	files, more := m.ListResources("res", 50)
	want := []string{"a.txt", "references/api.md", "scripts/run.sh"}
	if strings.Join(files, ",") != strings.Join(want, ",") || more != 0 {
		t.Fatalf("files=%v more=%d", files, more)
	}
	files, more = m.ListResources("res", 2)
	if len(files) != 2 || more != 1 {
		t.Fatalf("cap: files=%v more=%d", files, more)
	}
	if m.BaseDir("res") != dir {
		t.Fatalf("base dir %q", m.BaseDir("res"))
	}
}
