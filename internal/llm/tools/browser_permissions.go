package tools

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/permission"
)

// Browser permission model:
//   - browser_navigate asks once per origin per pando session. The answer
//     "allow for session" is scoped to that origin (GrantKey), and an origin
//     approved once is remembered for the browser session, so further
//     navigation inside it, and browser_click/fill/scroll on pages opened
//     with permission, never prompt again.
//   - browser_evaluate (arbitrary JavaScript with the page's cookies) asks on
//     every call unless the user chose "allow for session".
// A nil permission.Service skips the checks (tests and tool-size probes).

// Permission actions raised by the browser tools.
const (
	browserNavigateAction = "navigate"
	browserEvaluateAction = "evaluate"
)

// BrowserNavigatePermissionsParams is shown by UIs for a navigation prompt.
type BrowserNavigatePermissionsParams struct {
	URL    string `json:"url"`
	Origin string `json:"origin"`
}

// BrowserEvaluatePermissionsParams is shown by UIs for a JavaScript prompt.
type BrowserEvaluatePermissionsParams struct {
	Expression string `json:"expression"`
	PageURL    string `json:"page_url,omitempty"`
}

// browserOrigin returns the origin a navigation targets: scheme://host[:port]
// for network URLs, "<scheme>:" for opaque ones (file:, data:, about:...).
func browserOrigin(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("invalid url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "" {
		return "", fmt.Errorf("url %q has no scheme (use http:// or https://)", raw)
	}
	switch scheme {
	case "http", "https", "ws", "wss":
		if u.Host == "" {
			return "", fmt.Errorf("url %q has no host", raw)
		}
		return scheme + "://" + strings.ToLower(u.Host), nil
	default:
		return scheme + ":", nil
	}
}

// browserOriginApproved reports whether origin was approved for sessionID.
func browserOriginApproved(sessionID, origin string) bool {
	reg := globalBrowserRegistry
	reg.mu.Lock()
	defer reg.mu.Unlock()
	return reg.approvedOrigins[sessionID][origin]
}

// approveBrowserOrigin remembers origin as approved for sessionID until its
// browser session closes.
func approveBrowserOrigin(sessionID, origin string) {
	if sessionID == "" || origin == "" {
		return
	}
	reg := globalBrowserRegistry
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if reg.approvedOrigins == nil {
		reg.approvedOrigins = make(map[string]map[string]bool)
	}
	set := reg.approvedOrigins[sessionID]
	if set == nil {
		set = make(map[string]bool)
		reg.approvedOrigins[sessionID] = set
	}
	set[origin] = true
}

// requestBrowserNavigatePermission asks before opening a new origin. It
// returns permission.ErrorPermissionDenied when refused.
func requestBrowserNavigatePermission(ctx context.Context, perms permission.Service, sessionID, rawURL string) error {
	origin, err := browserOrigin(rawURL)
	if err != nil {
		return err
	}
	if perms == nil || browserOriginApproved(sessionID, origin) {
		approveBrowserOrigin(sessionID, origin)
		return nil
	}
	ok := perms.RequestWithContext(ctx, permission.CreatePermissionRequest{
		SessionID:   sessionID,
		Path:        config.WorkingDirectory(),
		ToolName:    BrowserNavigateToolName,
		Action:      browserNavigateAction,
		Description: fmt.Sprintf("Open %s in the managed browser (origin %s)", rawURL, origin),
		Params:      BrowserNavigatePermissionsParams{URL: rawURL, Origin: origin},
		GrantKey:    origin,
	})
	if !ok {
		return permission.ErrorPermissionDenied
	}
	approveBrowserOrigin(sessionID, origin)
	return nil
}

// maxEvaluatePromptChars bounds the script shown in a permission prompt.
const maxEvaluatePromptChars = 2000

// requestBrowserEvaluatePermission asks before running arbitrary JavaScript.
func requestBrowserEvaluatePermission(ctx context.Context, perms permission.Service, sessionID, expression string) error {
	if perms == nil {
		return nil
	}
	shown := expression
	if r := []rune(shown); len(r) > maxEvaluatePromptChars {
		shown = string(r[:maxEvaluatePromptChars]) + "…"
	}
	ok := perms.RequestWithContext(ctx, permission.CreatePermissionRequest{
		SessionID:   sessionID,
		Path:        config.WorkingDirectory(),
		ToolName:    BrowserEvaluateToolName,
		Action:      browserEvaluateAction,
		Description: "Run JavaScript in the managed browser page (it can read the page, its cookies and act as the logged-in user)",
		Params:      BrowserEvaluatePermissionsParams{Expression: shown},
	})
	if !ok {
		return permission.ErrorPermissionDenied
	}
	return nil
}
