package tools

import (
	"context"

	"github.com/chromedp/chromedp"
	"github.com/digiogithub/pando/internal/permission"
)

const (
	BrowserNavigateToolName        = "browser_navigate"
	browserNavigateToolDescription = `Navigate the browser to a URL and wait for the page to load.

WHEN TO USE THIS TOOL:
- Use when you need to open a specific URL in the managed browser session
- Useful before taking screenshots, reading content, or interacting with a page
- This is a browser_* tool: scripted page automation over the managed
  chromedp session. Once a page is open, desktop_apps/desktop_observe can
  also see it (as app_id "browser") and drive it via the OS accessibility
  tree, e.g. to interleave the page with native dialogs/windows in the same
  workflow. Use browser_* (this tool and its siblings) whenever you already
  know the URL/CSS selectors/JS you need; use desktop_* when the browser is
  just one more application you are addressing semantically.

HOW TO USE:
- Provide the URL to navigate to
- Optionally specify a CSS selector to wait for after navigation
- Optionally override the default timeout in seconds
- Opening a new origin asks the user for permission once per session

RETURNS:
- Structured response with url (final URL after redirects), requested_url, title, and status fields (serialized as TOON when possible, with TOML/JSON fallback)`
)

type BrowserNavigateParams struct {
	URL     string `json:"url"`
	WaitFor string `json:"wait_for,omitempty"`
	Timeout int    `json:"timeout,omitempty"`
}

type BrowserNavigateTool struct {
	permissions permission.Service
}

// NewBrowserNavigateTool builds browser_navigate. Navigation to an origin not
// yet approved in the session goes through permissions (nil skips the check).
func NewBrowserNavigateTool(permissions permission.Service) *BrowserNavigateTool {
	return &BrowserNavigateTool{permissions: permissions}
}

func (t *BrowserNavigateTool) Info() ToolInfo {
	return ToolInfo{
		Name:        BrowserNavigateToolName,
		Description: browserNavigateToolDescription,
		Parameters: map[string]any{
			"url": map[string]any{
				"type":        "string",
				"description": "URL to navigate to (must start with http:// or https://)",
			},
			"wait_for": map[string]any{
				"type":        "string",
				"description": "CSS selector to wait for after navigation (optional)",
			},
			"timeout": map[string]any{
				"type":        "integer",
				"description": "Override default timeout in seconds (optional)",
			},
		},
		Required: []string{"url"},
	}
}

func (t *BrowserNavigateTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	var params BrowserNavigateParams
	if err := DecodeToolInput(call.Input, &params); err != nil {
		return NewTextErrorResponse("failed to parse parameters: " + err.Error()), nil
	}

	if params.URL == "" {
		return NewTextErrorResponse("url parameter is required"), nil
	}

	sessionID, _ := GetContextValues(ctx)
	if sessionID == "" {
		return NewTextErrorResponse("browser not available: no session ID in context"), nil
	}
	if err := requestBrowserNavigatePermission(ctx, t.permissions, sessionID, params.URL); err != nil {
		if err == permission.ErrorPermissionDenied {
			return ToolResponse{}, err
		}
		return NewTextErrorResponse(err.Error()), nil
	}

	browserCtx, cancel, err := getBrowserCtxWithTimeout(ctx, params.Timeout)
	if err != nil {
		return NewTextErrorResponse("browser not available: " + err.Error()), nil
	}
	defer cancel()

	jsDriven := browserSessionIsJSDriven(ctx)

	var title, finalURL string
	var actions []chromedp.Action
	if jsDriven {
		// Obscura never emits the DOM node-cache events chromedp.WaitVisible
		// relies on (see browserNeedsJSDriver in browser_jsdriven.go), so
		// drive the wait through plain JavaScript polling instead.
		actions = []chromedp.Action{
			chromedp.Navigate(params.URL),
			jsWaitVisible("body", jsDriverWaitTimeout),
			chromedp.Title(&title),
		}
	} else {
		actions = []chromedp.Action{
			chromedp.Navigate(params.URL),
			chromedp.WaitVisible(`body`, chromedp.ByQuery),
			chromedp.Title(&title),
		}
	}

	if params.WaitFor != "" {
		if jsDriven {
			actions = append(actions, jsWaitVisible(params.WaitFor, jsDriverWaitTimeout))
		} else {
			actions = append(actions, chromedp.WaitVisible(params.WaitFor, chromedp.ByQuery))
		}
	}

	actions = append(actions, chromedp.Location(&finalURL))

	if err := chromedp.Run(browserCtx, actions...); err != nil {
		return NewTextErrorResponse("browser navigation failed: " + err.Error()), nil
	}
	if finalURL == "" {
		finalURL = params.URL
	} else if origin, err := browserOrigin(finalURL); err == nil {
		// A redirect the user's approved navigation led to is part of it.
		approveBrowserOrigin(sessionID, origin)
	}

	return NewStructuredResponse(map[string]string{
		"url":           finalURL,
		"requested_url": params.URL,
		"title":         title,
		"status":        "loaded",
	}), nil
}
