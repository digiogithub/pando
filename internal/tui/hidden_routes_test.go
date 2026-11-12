package tui

import (
	"context"
	"testing"

	"github.com/digiogithub/pando/internal/app"
	"github.com/digiogithub/pando/internal/extensions"
	"github.com/digiogithub/pando/internal/tui/page"
)

// CORE-14: a page whose route the UI policy hides cannot be opened from the
// terminal, and the chat page never is.
func TestPageHiddenByPolicy(t *testing.T) {
	a := &app.App{UIPolicy: func(context.Context) extensions.UIPolicy {
		return extensions.UIPolicy{HiddenRoutes: []string{"orchestrator", "logs", "chat"}}
	}}
	for id, want := range map[page.PageID]bool{
		page.OrchestratorPage: true,
		page.LogsPage:         true,
		page.SettingsPage:     false,
		page.ChatPage:         false,
	} {
		if got := pageHiddenByPolicy(a, id); got != want {
			t.Errorf("pageHiddenByPolicy(%s) = %v, want %v", id, got, want)
		}
	}
	if pageHiddenByPolicy(nil, page.LogsPage) || pageHiddenByPolicy(&app.App{}, page.LogsPage) {
		t.Error("a TUI with no policy hid a page")
	}
}
