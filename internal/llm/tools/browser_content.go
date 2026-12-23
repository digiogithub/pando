package tools

import (
	"context"

	"github.com/chromedp/chromedp"
)

const (
	BrowserGetContentToolName        = "browser_get_content"
	browserGetContentToolDescription = `Get the HTML, text content, or title of the current page.

WHEN TO USE THIS TOOL:
- Use to extract text, HTML structure, or title from the current browser page
- Useful for reading page content after navigation, scraping, or analysis
- Prefer this over desktop_observe/desktop_read when you need the actual
  HTML/DOM structure or a CSS-selector-scoped extract; desktop_observe
  instead returns the accessibility-tree view (roles/names), which is
  cheaper and more semantic but collapses a lot of DOM detail (classes,
  attributes, exact markup) this tool preserves.

RECOMMENDED: mode "snapshot" returns a compact accessibility tree, one line per
interactive or meaningful element, e.g.
  [ref=e12] button "Save"
  [ref=e13] textbox "Email" value=""
  [ref=e14] link "Docs" href=https://example.com/docs
Pass the ref (e.g. ref="e12") to browser_click / browser_fill / browser_scroll
instead of guessing CSS selectors. Refs are valid only for the latest snapshot
and until the page navigates; after that, take a new snapshot. Output is capped
at ~12k chars; use offset to page. The default stays "text" because a snapshot
omits long prose and raw markup; use snapshot to act on a page, text/html to read it.
Snapshots are not available on JS-driven engines (Obscura/Lightpanda).

HOW TO USE:
- Optionally specify mode "snapshot" (and offset), or
- Optionally specify format: "html", "text", or "title" (default "text")
- Optionally specify a CSS selector to scope the content (default "body")

RETURNS:
- Page content in the requested text format (HTML, text, or title)`
)

type BrowserGetContentParams struct {
	Format   string `json:"format,omitempty"`
	Selector string `json:"selector,omitempty"`
	Mode     string `json:"mode,omitempty"`
	Offset   int    `json:"offset,omitempty"`
}

type BrowserGetContentTool struct{}

func NewBrowserGetContentTool() *BrowserGetContentTool {
	return &BrowserGetContentTool{}
}

func (t *BrowserGetContentTool) Info() ToolInfo {
	return ToolInfo{
		Name:        BrowserGetContentToolName,
		Description: browserGetContentToolDescription,
		Parameters: map[string]any{
			"mode": map[string]any{
				"type":        "string",
				"description": `Recommended: "snapshot" = accessibility tree with element refs usable by browser_click/browser_fill/browser_scroll. Omit for the format-based extraction.`,
				"enum":        []string{"snapshot"},
			},
			"offset": map[string]any{
				"type":        "integer",
				"description": "Character offset to continue a truncated snapshot (mode snapshot only)",
			},
			"format": map[string]any{
				"type":        "string",
				"description": `Output format: "html", "text", or "title" (default "text")`,
				"enum":        []string{"html", "text", "title"},
			},
			"selector": map[string]any{
				"type":        "string",
				"description": `CSS selector to scope content extraction (default "body", ignored for "title" format)`,
			},
		},
		Required: []string{},
	}
}

func (t *BrowserGetContentTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	var params BrowserGetContentParams
	if err := DecodeToolInput(call.Input, &params); err != nil {
		return NewTextErrorResponse("failed to parse parameters: " + err.Error()), nil
	}

	format := params.Format
	if format == "" {
		format = "text"
	}

	selector := params.Selector
	if selector == "" {
		selector = "body"
	}

	browserCtx, cancel, err := getBrowserCtxWithTimeout(ctx)
	if err != nil {
		return NewTextErrorResponse("browser not available: " + err.Error()), nil
	}
	defer cancel()

	if params.Mode == "snapshot" {
		if browserSessionIsJSDriven(ctx) {
			return NewTextErrorResponse("snapshot mode is not supported by this browser engine; use format text/html"), nil
		}
		out, err := takeSnapshot(ctx, browserCtx, params.Offset)
		if err != nil {
			return NewTextErrorResponse("failed to take snapshot: " + err.Error()), nil
		}
		return NewTextResponse(out), nil
	} else if params.Mode != "" {
		return NewTextErrorResponse(`unknown mode (only "snapshot" is supported)`), nil
	}

	jsDriven := browserSessionIsJSDriven(ctx)

	var result string
	var action chromedp.Action

	switch format {
	case "html":
		if jsDriven {
			action = jsOuterHTML(selector, &result)
		} else {
			action = chromedp.OuterHTML(selector, &result, chromedp.ByQuery)
		}
	case "title":
		action = chromedp.Title(&result)
	default: // "text"
		if jsDriven {
			action = jsText(selector, &result)
		} else {
			action = chromedp.Text(selector, &result, chromedp.ByQuery)
		}
	}

	if err := chromedp.Run(browserCtx, action); err != nil {
		return NewTextErrorResponse("failed to get page content: " + err.Error()), nil
	}

	resp := NewTextResponse(result)

	// Auto-cache large responses
	cache := GetSessionCache(ctx)
	return InterceptToolResponse(cache, call.ID, BrowserGetContentToolName, resp), nil
}
