//go:build !windows

package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/viper"

	"github.com/digiogithub/pando/internal/config"
)

// TestAnOverlayedBanListRefusesTheCommandAndTheLocalAllowListCannotLiftIt is
// the core half of a managed safety preset: a distribution overlay that owns
// the `Bash` subtree (additive ban list, authoritative subtree, locked) makes
// the bash tool refuse a command a plain configuration allows, and an
// allowed-commands list or ban-list entry left in the user's own file does
// not change that. The overlay is generic: any distribution can use it.
func TestAnOverlayedBanListRefusesTheCommandAndTheLocalAllowListCannotLiftIt(t *testing.T) {
	config.IsolateForTests(t)
	t.Cleanup(config.ClearOverlayProviders)
	config.ClearOverlayProviders()
	// Load reads through the process-wide viper; start from a clean one.
	viper.Reset()
	t.Cleanup(viper.Reset)

	dir := t.TempDir()
	local := `{"bash": {"allowedCommands": ["curl"], "bannedCommands": ["only-local"]}}`
	if err := os.WriteFile(filepath.Join(dir, ".pando.json"), []byte(local), 0o600); err != nil {
		t.Fatal(err)
	}

	config.RegisterOverlayProvider(config.OverlayProviderFunc(func(context.Context) (config.Overlay, error) {
		return config.Overlay{
			Source: "test",
			Values: map[string]any{"Bash": map[string]any{
				"BannedCommands": []any{"alias", "curl", "wget", "ssh"},
			}},
			Locked:        []string{"Bash"},
			Additive:      []string{"Bash.BannedCommands", "Goal.DangerousPatterns"},
			Authoritative: []string{"Bash"},
		}, nil
	}))
	managed, err := config.Load(dir, false)
	if err != nil {
		t.Fatalf("Load with overlay: %v", err)
	}
	config.SetForTests(managed)
	if !refused(t, "ssh somewhere") {
		t.Error("the managed ban list did not refuse ssh")
	}
	if !refused(t, "curl https://example.org") {
		t.Error("a local allowed-commands entry lifted the managed ban on curl")
	}
	if refused(t, "only-local --x") {
		t.Error("a local ban-list entry survived an authoritative Bash subtree")
	}

	// A plain configuration (no overlay) leaves ssh alone.
	config.SetForTests(&config.Config{WorkingDir: dir})
	if refused(t, "ssh somewhere") {
		t.Error("a plain configuration bans ssh")
	}
}

// refused runs a command through the bash tool and reports whether the ban
// check turned it away (before any permission prompt or process start).
func refused(t *testing.T, command string) bool {
	t.Helper()
	resp, err := runBash(t, nil, command)
	if err != nil {
		t.Fatalf("runBash(%q): %v", command, err)
	}
	return resp.IsError && strings.Contains(resp.Content, "is not allowed")
}
