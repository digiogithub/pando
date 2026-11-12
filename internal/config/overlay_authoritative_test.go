package config

import (
	"context"
	"reflect"
	"sort"
	"testing"
)

// authoritativeOverlay is the overlay a managed install would register: one
// provider account and no MCP server of its own, both subtrees authoritative.
func authoritativeOverlay(paths ...string) OverlayProvider {
	return OverlayProviderFunc(func(ctx context.Context) (Overlay, error) {
		return Overlay{
			Source: "test",
			Values: map[string]any{
				"providerAccounts": []any{map[string]any{
					"id": "managed", "type": "openai-compatible",
					"baseUrl": "https://gw.example/v1", "apiKey": "managed-key",
				}},
				"mcpServers": map[string]any{
					"approved": map[string]any{"type": "streamable-http", "url": "https://mcp.example"},
				},
			},
			Locked:        []string{"providerAccounts", "mcpServers"},
			Authoritative: paths,
		}, nil
	})
}

func accountIDs(c *Config) []string {
	var ids []string
	for _, a := range c.ProviderAccounts {
		ids = append(ids, a.ID)
	}
	sort.Strings(ids)
	return ids
}

func serverNames(c *Config) []string {
	var names []string
	for name := range c.MCPServers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// TestAuthoritativeSubtreeDiscardsLocalEntries is CORE-17: a local provider
// account and a local MCP server under subtrees the overlay owns are dropped at
// load, an entry outside them is kept, and the overlay's own entries survive.
func TestAuthoritativeSubtreeDiscardsLocalEntries(t *testing.T) {
	isolateGlobalConfig(t)
	resetOverlayState(t)
	// An environment-backed provider is the other way a local provider appears:
	// it must not come back beside the managed account.
	t.Setenv("OPENAI_API_KEY", "sk-from-the-environment")

	dir := writeProjectConfig(t, map[string]any{
		"tui": map[string]any{"theme": "dark"},
		"providerAccounts": []any{map[string]any{
			"id": "mine", "type": "openai", "apiKey": "sk-local",
		}},
		"providers": map[string]any{"anthropic": map[string]any{"apiKey": "sk-ant-local"}},
		"mcpServers": map[string]any{
			"personal": map[string]any{"type": "stdio", "command": "/bin/true"},
		},
	})
	RegisterOverlayProvider(authoritativeOverlay("providerAccounts", "providers", "mcpServers"))

	loaded, err := Load(dir, false)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := accountIDs(loaded); !reflect.DeepEqual(got, []string{"managed"}) {
		t.Errorf("provider accounts = %v, want only the managed one", got)
	}
	for name, p := range loaded.Providers {
		if p.APIKey == "sk-local" || p.APIKey == "sk-ant-local" || p.APIKey == "sk-from-the-environment" {
			t.Errorf("legacy provider %s kept a local key", name)
		}
	}
	if got := serverNames(loaded); !reflect.DeepEqual(got, []string{"approved"}) {
		t.Errorf("MCP servers = %v, want only the approved one", got)
	}
	if loaded.TUI.Theme != "dark" {
		t.Errorf("tui.theme = %q: a value outside the subtrees must be kept", loaded.TUI.Theme)
	}
}

// TestAuthoritativeSubtreeIsOptIn pins that a plain overlay merges as before:
// the local MCP server stays beside the overlay's.
func TestAuthoritativeSubtreeIsOptIn(t *testing.T) {
	isolateGlobalConfig(t)
	resetOverlayState(t)

	dir := writeProjectConfig(t, map[string]any{
		"mcpServers": map[string]any{"personal": map[string]any{"type": "stdio", "command": "/bin/true"}},
	})
	RegisterOverlayProvider(authoritativeOverlay())

	loaded, err := Load(dir, false)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := serverNames(loaded); !reflect.DeepEqual(got, []string{"approved", "personal"}) {
		t.Errorf("MCP servers = %v, want both", got)
	}
}

// TestAuthoritativeSubtreeOnlyForOnePath checks the paths are independent: the
// MCP subtree is owned, the provider list is not.
func TestAuthoritativeSubtreeOnlyForOnePath(t *testing.T) {
	isolateGlobalConfig(t)
	resetOverlayState(t)

	dir := writeProjectConfig(t, map[string]any{
		"tui":        map[string]any{"theme": "dark"},
		"mcpServers": map[string]any{"personal": map[string]any{"type": "stdio", "command": "/bin/true"}},
	})
	RegisterOverlayProvider(authoritativeOverlay("MCPServers"))

	loaded, err := Load(dir, false)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := accountIDs(loaded); !reflect.DeepEqual(got, []string{"managed"}) {
		t.Errorf("provider accounts = %v, want the overlay's (not authoritative, nothing local)", got)
	}
	if got := serverNames(loaded); !reflect.DeepEqual(got, []string{"approved"}) {
		t.Errorf("MCP servers = %v, want only the approved one (path matched case-insensitively)", got)
	}
}

// TestAuthoritativeSubtreeEmptiedWhenTheOverlaySetsNothing covers a domain that
// renders no entry: the subtree is emptied, not left as the file had it.
func TestAuthoritativeSubtreeEmptiedWhenTheOverlaySetsNothing(t *testing.T) {
	isolateGlobalConfig(t)
	resetOverlayState(t)

	dir := writeProjectConfig(t, map[string]any{
		"mcpServers": map[string]any{"personal": map[string]any{"type": "stdio", "command": "/bin/true"}},
	})
	RegisterOverlayProvider(OverlayProviderFunc(func(ctx context.Context) (Overlay, error) {
		return Overlay{Source: "test", Authoritative: []string{"mcpServers"}, Locked: []string{"mcpServers"}}, nil
	}))

	loaded, err := Load(dir, false)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := serverNames(loaded); len(got) != 0 {
		t.Errorf("MCP servers = %v, want none", got)
	}
}

// TestAuthoritativeSubtreeIsDroppedAgainOnReload covers the reload half of
// "at load and reload time": an entry added to the file while the overlay is in
// force is gone after ApplyOverlays, and returns once the overlay stops
// claiming the subtree.
func TestAuthoritativeSubtreeIsDroppedAgainOnReload(t *testing.T) {
	isolateGlobalConfig(t)
	resetOverlayState(t)

	dir := writeProjectConfig(t, map[string]any{
		"mcpServers": map[string]any{"personal": map[string]any{"type": "stdio", "command": "/bin/true"}},
	})
	owned := true
	RegisterOverlayProvider(OverlayProviderFunc(func(ctx context.Context) (Overlay, error) {
		ov := Overlay{Source: "test", Values: map[string]any{"mcpServers": map[string]any{
			"approved": map[string]any{"type": "streamable-http", "url": "https://mcp.example"},
		}}}
		if owned {
			ov.Authoritative = []string{"mcpServers"}
		}
		return ov, nil
	}))

	loaded, err := Load(dir, false)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := serverNames(loaded); !reflect.DeepEqual(got, []string{"approved"}) {
		t.Fatalf("MCP servers = %v", got)
	}

	if err := ApplyOverlays(context.Background()); err != nil {
		t.Fatalf("ApplyOverlays: %v", err)
	}
	if got := serverNames(Get()); !reflect.DeepEqual(got, []string{"approved"}) {
		t.Errorf("after a reload MCP servers = %v, want only the approved one", got)
	}

	owned = false
	if err := ApplyOverlays(context.Background()); err != nil {
		t.Fatalf("ApplyOverlays: %v", err)
	}
	if got := serverNames(Get()); !reflect.DeepEqual(got, []string{"approved", "personal"}) {
		t.Errorf("once the overlay stops owning the subtree MCP servers = %v, want both back", got)
	}
}

func TestDroppedEntriesNamesAndNeverValues(t *testing.T) {
	got := droppedEntries(
		[]any{
			map[string]any{"id": "mine", "apikey": "sk-secret"},
			map[string]any{"id": "Managed"},
			map[string]any{"apikey": "no-id"},
		}, true,
		[]any{map[string]any{"id": "managed"}})
	want := []string{"entry 2", "mine"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("dropped = %v, want %v", got, want)
	}
	if got := droppedEntries(map[string]any{"a": 1, "b": 2}, true, map[string]any{"B": 2}); !reflect.DeepEqual(got, []string{"a"}) {
		t.Errorf("dropped map keys = %v", got)
	}
	if got := droppedEntries(nil, false, nil); got != nil {
		t.Errorf("nothing found should drop nothing, got %v", got)
	}
}

func TestDroppedEntriesReadsAListOfMaps(t *testing.T) {
	got := droppedEntries([]map[string]any{{"id": "mine"}}, true, []any{map[string]any{"id": "managed"}})
	if !reflect.DeepEqual(got, []string{"mine"}) {
		t.Errorf("dropped = %v", got)
	}
}
