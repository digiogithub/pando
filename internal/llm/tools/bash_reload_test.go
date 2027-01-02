package tools

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/permission"
)

// A command approved for a container must not run on the host because the
// setting changed while the question was open.
func TestBashDoesNotMoveToAnotherPlaceAfterApproval(t *testing.T) {
	for _, tc := range []struct{ name, before, after string }{
		{"container to host", "docker", ""},
		{"host to container", "", "docker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := setupBashSandbox(t, false)
			cfg.Container.Runtime = tc.before
			perms := &recordingPermissions{Service: permission.NewPermissionService()}
			asked := 0
			perms.RegisterSessionHandler(bashSandboxSession, func(permission.CreatePermissionRequest) bool {
				asked++
				next := *cfg
				next.Container.Runtime = tc.after
				config.SetForTests(&next)
				return true
			})
			resp, err := runBash(t, perms, "touch ran-on-host")
			if _, statErr := os.Stat(filepath.Join(cfg.WorkingDir, "ran-on-host")); statErr == nil {
				t.Fatal("the command ran on the host")
			}
			if asked != 1 || err != nil || !resp.IsError {
				t.Fatalf("asked %d, err %v, response %+v; want one question and a refusal", asked, err, resp)
			}
		})
	}
}

// What the user forbids and where commands run hold while a reload runs, and a
// change is seen by a tool that already exists.
func TestBashRulesDuringAndAfterAReload(t *testing.T) {
	config.IsolateForTests(t)
	tool := NewBashTool(nil).(*bashTool)
	banned := "first-rule"
	host, missing := 0, 0
	config.RegisterOverlayProvider(config.OverlayProviderFunc(func(context.Context) (config.Overlay, error) {
		if c := config.Get(); c == nil || usesHostShell(c) {
			host++
		}
		if got := effectiveBannedCommands(); len(got) != 1 {
			missing++
		}
		return config.Overlay{Values: map[string]any{
			"container": map[string]any{"runtime": "docker"},
			"bash":      map[string]any{"bannedCommands": []string{banned}},
		}}, nil
	}))
	if _, err := config.Load(t.TempDir(), false); err != nil {
		t.Fatal(err)
	}
	host, missing = 0, 0
	banned = "second-rule"
	if err := config.Reload(); err != nil {
		t.Fatal(err)
	}
	if host != 0 || missing != 0 {
		t.Fatalf("during the reload: no container %d, rules missing %d", host, missing)
	}
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "s")
	ctx = context.WithValue(ctx, MessageIDContextKey, "m")
	resp, err := tool.Run(ctx, ToolCall{Name: BashToolName, Input: `{"command":"second-rule now"}`})
	if err != nil || !resp.IsError {
		t.Fatalf("the new rule is not applied: %+v, %v", resp, err)
	}
}

// The same when the user allows a command outside the sandbox.
func TestBashEscalationDoesNotRunAfterThePlaceChanged(t *testing.T) {
	cfg := setupBashSandbox(t, true)
	perms := &recordingPermissions{Service: permission.NewPermissionService()}
	asked := 0
	perms.RegisterSessionHandler(bashSandboxSession, func(permission.CreatePermissionRequest) bool {
		asked++
		next := *cfg
		next.Container.Runtime = "docker"
		config.SetForTests(&next)
		return true
	})
	resp, err := runBashParams(t, perms, BashParams{
		Command: "touch ran-on-host", SandboxPermissions: SandboxPermissionsEscalated, Justification: "test",
	})
	if _, statErr := os.Stat(filepath.Join(cfg.WorkingDir, "ran-on-host")); statErr == nil {
		t.Fatal("the command ran on the host")
	}
	if asked != 1 || err != nil || !resp.IsError {
		t.Fatalf("asked %d, err %v, response %+v; want one question and a refusal", asked, err, resp)
	}
}

func TestBrowserRegistryFollowsReloads(t *testing.T) {
	prevCfg, prevLive, prev := globalBrowserRegistry.cfg, globalBrowserRegistry.live, config.Get()
	t.Cleanup(func() {
		globalBrowserRegistry.cfg, globalBrowserRegistry.live = prevCfg, prevLive
		config.SetForTests(prev)
	})
	config.SetForTests(&config.Config{InternalTools: config.InternalToolsConfig{BrowserMaxSessions: 1}})
	InitBrowserRegistry(nil)
	config.SetForTests(&config.Config{InternalTools: config.InternalToolsConfig{BrowserMaxSessions: 7}})
	if got := globalBrowserRegistry.settings().BrowserMaxSessions; got != 7 {
		t.Fatalf("BrowserMaxSessions = %d, want 7", got)
	}
}
