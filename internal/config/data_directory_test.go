package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/spf13/viper"
)

// TestSavingASettingKeepsTheDataDirectory: the file has no [Data] section. An
// account is saved and Pando starts again; it used to refuse, with no data
// directory. Files already saved that way recover too.
func TestSavingASettingKeepsTheDataDirectory(t *testing.T) {
	isolateGlobalConfig(t)
	t.Cleanup(func() { current.Store(nil); viper.Reset() })
	dir := t.TempDir()
	file := filepath.Join(dir, ".pando.toml")
	if err := os.WriteFile(file, []byte("[[ProviderAccounts]]\nid = 'a'\ntype = 'openai'\napiKey = 'k'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	load := func() *Config {
		t.Helper()
		current.Store(nil)
		viper.Reset()
		c, err := Load(dir, false)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	want := load().Data.Directory
	if err := UpdateProviderAccount("a", ProviderAccount{Type: models.ProviderOpenAI, APIKey: "k2"}); err != nil {
		t.Fatal(err)
	}
	if got := load().Data.Directory; got != want || got == "" {
		t.Errorf("data directory after a save = %q, want %q", got, want)
	}

	if err := os.WriteFile(file, []byte("[Data]\nDirectory = ''\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := load().Data.Directory; got != want {
		t.Errorf("data directory of a damaged file = %q, want %q", got, want)
	}

	// A project file damaged that way does not hide the global directory.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	custom := filepath.Join(t.TempDir(), "data")
	if err := os.WriteFile(filepath.Join(home, ".pando.toml"), []byte("[Data]\nDirectory = '"+custom+"'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := load().Data.Directory; got != custom {
		t.Errorf("data directory = %q, want the global one, %q", got, custom)
	}
}
