package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/spf13/viper"
)

// TestSavingASettingKeepsTheOthers: a save changes the setting that was saved
// and no other, whatever the file left out.
func TestSavingASettingKeepsTheOthers(t *testing.T) {
	files := map[string]string{
		".pando.toml": "[[ProviderAccounts]]\nid = 'a'\ntype = 'openai'\napiKey = 'k'\n\n[tui]\ntheme = 'dracula'\n\n[AGUI]\nenabled = true\n",
		".pando.json": `{"providerAccounts":[{"id":"a","type":"openai","apiKey":"k"}],"tui":{"theme":"dracula"},"agui":{"enabled":true}}`,
	}
	for name, content := range files {
		t.Run(name, func(t *testing.T) {
			isolateGlobalConfig(t)
			t.Cleanup(func() { current.Store(nil); viper.Reset() })
			dir := t.TempDir()
			file := filepath.Join(dir, name)
			if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			load := func() map[string]string {
				t.Helper()
				current.Store(nil)
				viper.Reset()
				c, err := Load(dir, false)
				if err != nil {
					t.Fatal(err)
				}
				data, err := json.Marshal(c)
				if err != nil {
					t.Fatal(err)
				}
				var tree map[string]any
				if err := json.Unmarshal(data, &tree); err != nil {
					t.Fatal(err)
				}
				out := map[string]string{}
				flattenTree("", tree, out)
				return out
			}
			expect := func(step string, before, after map[string]string, changed ...string) {
				t.Helper()
				allowed := map[string]bool{}
				for _, k := range changed {
					allowed[k] = true
				}
				for k := range before {
					if before[k] != after[k] && !allowed[k] {
						t.Errorf("%s: %s changed from %q to %q", step, k, before[k], after[k])
					}
				}
				for k := range after {
					if _, ok := before[k]; !ok && !allowed[k] {
						t.Errorf("%s: %s appeared as %q", step, k, after[k])
					}
				}
			}

			start := load()
			if start["agui.requireToken"] != "true" || start["tui.theme"] != `"dracula"` {
				t.Fatalf("the file was not read: %v", start)
			}
			if err := UpdateProviderAccount("a", ProviderAccount{Type: models.ProviderOpenAI, APIKey: "k2"}); err != nil {
				t.Fatal(err)
			}
			saved := load()
			expect("account", start, saved, "providerAccounts", "providers.openai.apiKey")

			// Turning off what is on by default has to last.
			// (A JSON file cannot hold most of them: their tags omit false.)
			turnOff := []error{UpdateLLMCache(false)}
			if name == ".pando.toml" {
				turnOff = append(turnOff, UpdateAutoCompact(false), UpdateSkillsEnabled(false))
			}
			if err := errors.Join(turnOff...); err != nil {
				t.Fatal(err)
			}
			off := load()
			expect("off", saved, off, "autoCompact", "skills.enabled", "llmCache.enabled", "providerAccounts", "providers.openai.apiKey")
			if Get().LLMCache.Enabled || name == ".pando.toml" && (Get().AutoCompact || Get().Skills.Enabled) {
				t.Error("a setting that was turned off came back")
			}

			// And it survives the next save of something else.
			if err := UpdateTheme("pando"); err != nil {
				t.Fatal(err)
			}
			expect("theme", off, load(), "tui.theme", "providerAccounts", "providers.openai.apiKey")
		})
	}
}

// TestSaveDoesNotReadTheConfigInUse: a reload in the middle of a save puts the
// old values back in use; what the user chose is saved all the same. And a
// configuration that cannot be compared is saved anyway.
func TestSaveDoesNotReadTheConfigInUse(t *testing.T) {
	isolateGlobalConfig(t)
	t.Cleanup(func() { current.Store(nil); viper.Reset() })
	dir := t.TempDir()
	file := filepath.Join(dir, ".pando.toml")
	if err := os.WriteFile(file, []byte("[tui]\ntheme = 'dracula'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	current.Store(nil)
	viper.Reset()
	if _, err := Load(dir, false); err != nil {
		t.Fatal(err)
	}
	saved := func() map[string]any {
		t.Helper()
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		tree, err := decodeConfigTree(data, "toml")
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}

	if !Get().AutoCompact {
		t.Fatal("automatic compaction should be on by default")
	}
	if err := updateCfgFile(Get(), func(c *Config) { c.AutoCompact = false }); err != nil {
		t.Fatal(err)
	}
	if got, ok := lookupFold(saved(), "AutoCompact"); !ok || got != false {
		t.Errorf("AutoCompact saved as %v (present: %v), want false", got, ok)
	}

	broken := []byte("not json")
	loadedConfig.Store(&broken)
	if err := UpdateTheme("pando"); err != nil {
		t.Errorf("the save was refused: %v", err)
	}
	tui, _ := lookupFold(saved(), "tui")
	if theme, _ := lookupFold(tui.(map[string]any), "theme"); theme != "pando" {
		t.Errorf("theme saved as %v", theme)
	}
	agui, _ := lookupFold(saved(), "AGUI")
	if got, ok := lookupFold(agui.(map[string]any), "RequireToken"); ok {
		t.Errorf("RequireToken written as %v without the comparison", got)
	}
}

// TestMigrationAtStartKeepsTheDefaults: loading an old decision-model section
// saves the file by itself.
func TestMigrationAtStartKeepsTheDefaults(t *testing.T) {
	isolateGlobalConfig(t)
	t.Cleanup(func() { current.Store(nil); viper.Reset(); loadedConfig.Store(nil) })
	dir := t.TempDir()
	file := filepath.Join(dir, ".pando.toml")
	old := "[ModelAutoMode]\nenabled = true\n[ModelAutoMode.Router]\nprovider = 'ollama'\nmodel = 'm'\n"
	if err := os.WriteFile(file, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	loadedConfig.Store(nil)
	for range 2 {
		current.Store(nil)
		viper.Reset()
		if _, err := Load(dir, false); err != nil {
			t.Fatal(err)
		}
		if !Get().AutoCompact || !Get().Skills.Enabled || !Get().AGUI.RequireToken || Get().Data.Directory == "" {
			t.Errorf("defaults lost: AutoCompact %v, skills %v, AG-UI token %v, data directory %q",
				Get().AutoCompact, Get().Skills.Enabled, Get().AGUI.RequireToken, Get().Data.Directory)
		}
	}
	if data, err := os.ReadFile(file); err != nil || string(data) == old {
		t.Errorf("the migration did not save the file (%v): this test checks nothing", err)
	}
}

func flattenTree(path string, v any, out map[string]string) {
	if m, ok := v.(map[string]any); ok {
		for k, x := range m {
			p := k
			if path != "" {
				p = path + "." + k
			}
			flattenTree(p, x, out)
		}
		return
	}
	data, _ := json.Marshal(v)
	if string(data) == "null" {
		data = []byte("[]") // the only null here is an empty list
	}
	out[path] = string(data)
}
