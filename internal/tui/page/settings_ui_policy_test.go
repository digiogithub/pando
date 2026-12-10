package page

import (
	"context"
	"strings"
	"testing"

	pandoapp "github.com/digiogithub/pando/internal/app"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/extensions"
	"github.com/digiogithub/pando/internal/tui/components/settings"
)

func policySections() []settings.Section {
	return []settings.Section{
		{Title: "General", Fields: []settings.Field{
			{Label: "Theme", Key: "tui.theme", Value: "pando-light", Type: settings.FieldText},
			{Label: "Nerd Fonts", Key: "tui.nerdFonts", Value: "true", Type: settings.FieldToggle},
		}},
		{Title: "Provider Accounts", Fields: []settings.Field{
			{Label: "Anthropic key", Key: "providerAccounts.anthropic.apiKey", Value: "sk-x", Type: settings.FieldText},
		}},
	}
}

// With no policy declared, the page must be exactly what it was before the
// capability existed: every section, every field, nothing marked.
func TestSettingsWithoutUIPolicy(t *testing.T) {
	config.ClearOverlayProviders()
	t.Cleanup(config.ClearOverlayProviders)
	extensions.SetUIPolicyResolver(nil)

	got := applyFieldPolicy(nil, policySections())
	if len(got) != 2 || len(got[0].Fields) != 2 || len(got[1].Fields) != 1 {
		t.Fatalf("sections changed with no policy: %+v", got)
	}
	for _, section := range got {
		for _, field := range section.Fields {
			if field.Locked || field.ManagedNote != "" || !field.Editable() {
				t.Fatalf("%q was marked with no policy declared: %+v", field.Label, field)
			}
		}
	}
	if managedBanner(nil, 40) != "" {
		t.Fatal("a banner was drawn with no policy declared")
	}
}

// A hidden section is dropped, a read-only one is marked with the caller's
// label and stops being editable, and a section left with no fields goes away.
func TestSettingsAppliesUIPolicy(t *testing.T) {
	config.ClearOverlayProviders()
	t.Cleanup(config.ClearOverlayProviders)
	t.Cleanup(func() { extensions.SetUIPolicyResolver(nil) })

	extensions.SetUIPolicyResolver(func(context.Context) extensions.UIPolicy {
		return extensions.UIPolicy{
			HiddenSections:   []string{"providerAccounts"},
			ReadOnlySections: []string{"tui.theme"},
			ReadOnlyLabel:    "Managed by the operator",
			Banner:           extensions.UIPolicyBanner{Text: "This device is managed", Link: "https://example.test"},
		}
	})
	app := &pandoapp.App{UIPolicy: extensions.CurrentUIPolicy}

	got := applyFieldPolicy(app, policySections())
	if len(got) != 1 || got[0].Title != "General" {
		t.Fatalf("hidden section still rendered: %+v", got)
	}

	theme, fonts := got[0].Fields[0], got[0].Fields[1]
	if !theme.Locked || theme.Editable() {
		t.Fatalf("a read-only key is still editable: %+v", theme)
	}
	if theme.ManagedNote != "Managed by the operator" || theme.LockMarker() != "[Managed by the operator]" {
		t.Fatalf("the caller's label is not rendered: note=%q marker=%q", theme.ManagedNote, theme.LockMarker())
	}
	if theme.Value != "pando-light" {
		t.Fatalf("a read-only field lost its value: %q", theme.Value)
	}
	if fonts.Locked || !fonts.Editable() {
		t.Fatalf("a field the policy says nothing about was marked: %+v", fonts)
	}

	// The same paths reach the write path, so the refusal does not depend on
	// the field having been drawn.
	if err := config.ErrIfLocked("providerAccounts.anthropic.apiKey"); err == nil {
		t.Fatal("a write to a hidden section was not refused")
	}
	if err := config.ErrIfLocked("tui.theme"); err == nil {
		t.Fatal("a write to a read-only section was not refused")
	}

	if banner := managedBanner(app, 60); banner == "" {
		t.Fatal("no banner was drawn for a policy that declares one")
	}
}

func TestApplyFieldPolicyDropsOrphanHeadersAndEmptySections(t *testing.T) {
	sections := []settings.Section{
		{Title: "Providers", Fields: []settings.Field{
			headerField("providers.header.accounts", "Accounts"),
			infoNote("providers.accounts.info", "Info", "This note belongs to a hidden account."),
			{Label: "Name", Key: "providerAccount.hidden.displayName", Type: settings.FieldText, Value: "Hidden"},
			headerField("providers.header.visible", "Visible"),
			infoNote("providers.visible.info", "Info", "This group stays."),
			{Label: "Enabled", Key: "providerAccount.visible.enabled", Type: settings.FieldToggle, Value: "true"},
		}},
		{Title: "Skills", Fields: []settings.Field{
			headerField("skills.header.catalog", "Catalog"),
			infoNote("skills.catalog.info", "Info", "Nothing focusable remains here."),
		}},
	}

	t.Cleanup(func() { extensions.SetUIPolicyResolver(nil) })
	extensions.SetUIPolicyResolver(func(context.Context) extensions.UIPolicy {
		return extensions.UIPolicy{HiddenSections: []string{"providerAccount.hidden"}}
	})

	got := applyFieldPolicy(&pandoapp.App{UIPolicy: extensions.CurrentUIPolicy}, sections)
	if len(got) != 1 || got[0].Title != "Providers" {
		t.Fatalf("unexpected filtered sections: %+v", got)
	}

	fields := got[0].Fields
	for _, field := range fields {
		if field.Key == "providers.header.accounts" || field.Key == "providers.accounts.info" || field.Key == "providerAccount.hidden.displayName" {
			t.Fatalf("orphaned header group was not removed: %+v", fields)
		}
	}
	if sectionFieldByKey(t, got[0], "providerAccount.visible.enabled").Label != "Enabled" {
		t.Fatal("visible focusable row should remain")
	}
}

// An organisation that pushes some MCP servers and lets the user keep their
// own hides the pushed ones by name; the list has no card for them, and the
// user's own servers are listed as usual.
func TestMCPServersSectionDropsTheEntriesThePolicyHides(t *testing.T) {
	cfg := &config.Config{MCPServers: map[string]config.MCPServer{
		"github": {Type: config.MCPStreamableHTTP, URL: "https://mcp.example/github"},
		"mine":   {Type: config.MCPStdio, Command: "my-mcp"},
	}}
	cards := func(section settings.Section) map[string]bool {
		out := map[string]bool{}
		for _, f := range section.Fields {
			if f.CardID != "" {
				out[f.CardID] = true
			}
		}
		return out
	}

	all := cards(buildMCPServersSection(cfg, extensions.UIPolicy{}))
	if !all["github"] || !all["mine"] {
		t.Fatalf("without a policy both servers are listed, got %v", all)
	}
	kept := buildMCPServersSection(cfg, extensions.UIPolicy{HiddenSections: []string{"MCPServers.github"}})
	got := cards(kept)
	if got["github"] || !got["mine"] {
		t.Fatalf("cards = %v, want only the user's own server", got)
	}
	for _, f := range kept.Fields {
		if strings.Contains(f.Key, "github") {
			t.Errorf("a row of the hidden server is still listed: %+v", f)
		}
	}
}
