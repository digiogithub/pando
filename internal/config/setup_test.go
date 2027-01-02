package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// loadSetupTestConfig loads the configuration for a fresh working directory
// under an isolated $HOME, with no project config file.
func loadSetupTestConfig(t *testing.T) (home, workDir string) {
	t.Helper()
	isolateGlobalConfig(t)
	t.Setenv("PANDO_CONFIG_PARENT_SEARCH", "false")
	// Clear any configured local runtime URL: an env base URL registers the
	// runtime as an explicit account. A runtime auto-detected on its default
	// port is fine: it must not count as a user choice.
	t.Setenv("OLLAMA_BASE_URL", "")
	t.Setenv("LLAMACPP_BASE_URL", "")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(os.Getenv("HOME"), ".config"))
	home = os.Getenv("HOME")
	workDir = t.TempDir()
	if _, err := Load(workDir, false); err != nil {
		t.Fatalf("Load: %v", err)
	}
	return home, workDir
}

func TestSetupStatusFreshDirectoryNeedsSetup(t *testing.T) {
	_, workDir := loadSetupTestConfig(t)

	status, err := GetSetupStatus()
	if err != nil {
		t.Fatal(err)
	}
	if status.HasLocalConfig {
		t.Fatalf("fresh directory reported a project config: %+v", status)
	}
	if status.WorkingDir != workDir {
		t.Fatalf("workingDir = %q, want %q", status.WorkingDir, workDir)
	}
	if !status.Needed {
		t.Fatalf("fresh directory with no provider must need setup: %+v", status)
	}
}

func TestPrepareSetupScopeGlobalWritesGlobalFile(t *testing.T) {
	home, workDir := loadSetupTestConfig(t)

	path, err := PrepareSetupScope(SetupScopeGlobal)
	if err != nil {
		t.Fatalf("PrepareSetupScope(global): %v", err)
	}
	// Load may already have persisted defaults to ~/.pando.json (it does so
	// when a model registry is cached); otherwise the assistant creates
	// ~/.config/pando/.pando.toml. Either way it must be a global file.
	if path != filepath.Join(home, ".pando.json") && path != filepath.Join(home, ".config", "pando", ".pando.toml") {
		t.Fatalf("config path = %q, want a global file under %q", path, home)
	}
	want := path
	if _, err := os.Stat(filepath.Join(workDir, ".pando.toml")); !os.IsNotExist(err) {
		t.Fatalf("global scope must not create a project file (stat err %v)", err)
	}

	if err := ApplySetupRemembrances("nomic-embed-text", DefaultSetupCodeEmbeddingModel); err != nil {
		t.Fatalf("ApplySetupRemembrances: %v", err)
	}
	data, err := os.ReadFile(want)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "CodeRankEmbed") {
		t.Fatalf("remembrances not written to the global file:\n%s", data)
	}
}

func TestPrepareSetupScopeProjectWritesProjectFile(t *testing.T) {
	home, workDir := loadSetupTestConfig(t)

	path, err := PrepareSetupScope(SetupScopeProject)
	if err != nil {
		t.Fatalf("PrepareSetupScope(project): %v", err)
	}
	want := filepath.Join(workDir, ".pando.toml")
	if path != want {
		t.Fatalf("config path = %q, want %q", path, want)
	}

	if err := ApplySetupRemembrances("nomic-embed-text", DefaultSetupCodeEmbeddingModel); err != nil {
		t.Fatalf("ApplySetupRemembrances: %v", err)
	}
	data, err := os.ReadFile(want)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "CodeRankEmbed") {
		t.Fatalf("remembrances not written to the project file:\n%s", data)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "pando", ".pando.toml")); !os.IsNotExist(err) {
		t.Fatalf("project scope must not create a global file (stat err %v)", err)
	}

	// A project file now applies: global scope must be refused.
	if _, err := PrepareSetupScope(SetupScopeGlobal); err == nil {
		t.Fatal("global scope accepted although a project config applies")
	}
}

func TestMarkSetupCompletedStopsAutoOpen(t *testing.T) {
	loadSetupTestConfig(t)
	if SetupCompleted() {
		t.Fatal("fresh HOME reported setup completed")
	}
	if err := MarkSetupCompleted(); err != nil {
		t.Fatal(err)
	}
	status, err := GetSetupStatus()
	if err != nil {
		t.Fatal(err)
	}
	if !status.Completed || status.Needed {
		t.Fatalf("completed setup must not auto-open: %+v", status)
	}
}

func TestPrepareSetupScopeRejectsUnknownScope(t *testing.T) {
	loadSetupTestConfig(t)
	if _, err := PrepareSetupScope("team"); err == nil {
		t.Fatal("unknown scope accepted")
	}
}

func TestAutoDetectedLocalRuntimeIsNotAnExplicitAccount(t *testing.T) {
	accounts := []ProviderAccount{
		{ID: "ollama", Type: "ollama"},
		{ID: "llama-cpp", Type: "llama-cpp"},
	}
	if n := countExplicitProviderAccounts(accounts); n != 0 {
		t.Fatalf("auto-detected runtimes counted as %d explicit accounts", n)
	}
	accounts = append(accounts,
		ProviderAccount{ID: "ollama-2", Type: "ollama", BaseURL: "http://gpu-box:11434"},
		ProviderAccount{ID: "copilot", Type: "copilot"},
	)
	if n := countExplicitProviderAccounts(accounts); n != 2 {
		t.Fatalf("explicit accounts = %d, want 2", n)
	}
}

func TestRollbackSetupScopeRemovesOnlyCreatedFiles(t *testing.T) {
	_, workDir := loadSetupTestConfig(t)

	created := filepath.Join(workDir, ".pando.toml")
	if err := os.WriteFile(created, []byte(DefaultConfigTemplate), 0o644); err != nil {
		t.Fatal(err)
	}
	preExisting := filepath.Join(workDir, "keep.txt")
	if err := os.WriteFile(preExisting, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	rollbackSetupScope([]string{created})

	if _, err := os.Stat(created); !os.IsNotExist(err) {
		t.Fatalf("created config file was not removed (stat err %v)", err)
	}
	if _, err := os.Stat(preExisting); err != nil {
		t.Fatalf("unrelated file was touched: %v", err)
	}
	if Get() == nil {
		t.Fatal("configuration not restored after rollback")
	}
	if FindLocalConfigFile(workDir) != "" {
		t.Fatal("project config still applies after rollback")
	}
}

func TestGetSetupStatusNotLoadedIsRetryable(t *testing.T) {
	isolateGlobalConfig(t)
	prev := Get()
	current.Store(nil)
	t.Cleanup(func() { current.Store(prev) })
	if _, err := GetSetupStatus(); !errors.Is(err, ErrConfigNotLoaded) {
		t.Fatalf("err = %v, want ErrConfigNotLoaded", err)
	}
}

// managedOverlay supplies a provider account that serves a passthrough model
// and the coder model that uses it, the way an extension pushing a managed
// configuration does. lock adds the lock on the coder model.
func managedOverlay(lock bool, passthrough ...string) OverlayProvider {
	pt := []any{}
	for _, p := range passthrough {
		pt = append(pt, p)
	}
	return OverlayProviderFunc(func(ctx context.Context) (Overlay, error) {
		o := Overlay{
			Source: "test",
			Values: map[string]any{
				"providerAccounts": []any{map[string]any{
					"id": "gw", "type": "openai", "baseUrl": "https://gw.example/v1",
					"apiKey": "k", "passthroughModels": pt,
				}},
				"agents": map[string]any{"coder": map[string]any{"model": "corp/auto?type=code"}},
			},
		}
		if lock {
			o.Locked = []string{"agents.coder.model"}
		}
		return o, nil
	})
}

// CORE-13: a configuration whose overlay already yields a provider account and
// a usable coder model must not open the first-run wizard, locked or not; a
// plain fresh directory still does (TestSetupStatusFreshDirectoryNeedsSetup).
func TestSetupWizardSkippedWhenTheOverlayYieldsAUsableModel(t *testing.T) {
	for _, lock := range []bool{false, true} {
		isolateGlobalConfig(t)
		resetOverlayState(t)
		t.Setenv("PANDO_CONFIG_PARENT_SEARCH", "false")
		t.Setenv("OLLAMA_BASE_URL", "")
		t.Setenv("LLAMACPP_BASE_URL", "")
		RegisterOverlayProvider(managedOverlay(lock, "corp/*"))
		if _, err := Load(t.TempDir(), false); err != nil {
			t.Fatalf("Load: %v", err)
		}
		status, err := GetSetupStatus()
		if err != nil {
			t.Fatal(err)
		}
		if status.ProviderAccounts == 0 || status.CoderModel == "" {
			t.Fatalf("lock=%v: the overlay did not reach the status: %+v", lock, status)
		}
		if status.Needed {
			t.Errorf("lock=%v: the wizard opens although the overlay yields a usable model: %+v", lock, status)
		}
	}
}

// The same, with the overlay applied after Load, which is when a policy
// extension's first pull lands on a device that started without one: the
// agent is not re-validated, so the passthrough model has no catalogue entry
// yet and only the accounts can say it is usable.
func TestSetupWizardSkippedWhenTheOverlayArrivesAfterLoad(t *testing.T) {
	for _, lock := range []bool{false, true} {
		resetOverlayState(t)
		loadSetupTestConfig(t)
		RegisterOverlayProvider(managedOverlay(lock, "corp/*"))
		if err := ApplyOverlays(context.Background()); err != nil {
			t.Fatalf("ApplyOverlays: %v", err)
		}
		status, err := GetSetupStatus()
		if err != nil {
			t.Fatal(err)
		}
		if status.ProviderAccounts == 0 || status.CoderModel != "corp/auto?type=code" {
			t.Fatalf("lock=%v: the overlay did not reach the status: %+v", lock, status)
		}
		if status.Needed {
			t.Errorf("lock=%v: the wizard opens although the overlay yields a usable model: %+v", lock, status)
		}
	}
}

// SetupSatisfiedByOverlay is true only for what an extension owns: the same
// account and model with no lock is the user's own choice and does not
// qualify, so the "generate a config" prompt still shows for it.
func TestSetupSatisfiedByOverlayNeedsALock(t *testing.T) {
	for _, lock := range []bool{false, true} {
		resetOverlayState(t)
		loadSetupTestConfig(t)
		RegisterOverlayProvider(managedOverlay(lock, "corp/*"))
		if err := ApplyOverlays(context.Background()); err != nil {
			t.Fatalf("ApplyOverlays: %v", err)
		}
		if got := SetupSatisfiedByOverlay(); got != lock {
			t.Errorf("lock=%v: SetupSatisfiedByOverlay = %v", lock, got)
		}
	}
}
