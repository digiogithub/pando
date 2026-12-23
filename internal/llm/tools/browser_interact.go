package tools

import (
	"context"
	"fmt"
	"time"

	"github.com/chromedp/chromedp"
)

// ─── BrowserClickTool ────────────────────────────────────────────────────────

type BrowserClickTool struct{}

func NewBrowserClickTool() *BrowserClickTool { return &BrowserClickTool{} }

func (t *BrowserClickTool) Info() ToolInfo {
	return ToolInfo{
		Name:        "browser_click",
		Description: "Click on an element identified by a CSS selector. Prefer this for scripted, selector-precise page automation; use desktop_click instead when the browser is one app among several native windows you are driving in the same workflow.",
		Parameters: map[string]any{
			"ref": map[string]any{
				"type":        "string",
				"description": "Element ref from browser_get_content mode=snapshot (e.g. \"e12\"); alternative to selector",
			},
			"selector": map[string]any{
				"type":        "string",
				"description": "CSS selector of the element to click",
			},
			"wait_after_ms": map[string]any{
				"type":        "integer",
				"description": "Milliseconds to wait after click (default 300)",
			},
		},
		Required: []string{},
	}
}

type browserClickParams struct {
	Ref         string `json:"ref"`
	Selector    string `json:"selector"`
	WaitAfterMs int    `json:"wait_after_ms"`
}

func (t *BrowserClickTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	var params browserClickParams
	if err := DecodeToolInput(call.Input, &params); err != nil {
		return NewTextErrorResponse("failed to parse parameters: " + err.Error()), nil
	}
	if params.Selector == "" && params.Ref == "" {
		return NewTextErrorResponse("selector or ref is required"), nil
	}
	if params.WaitAfterMs <= 0 {
		params.WaitAfterMs = 300
	}

	browserCtx, cancel, err := getBrowserCtxWithTimeout(ctx)
	if err != nil {
		return NewTextErrorResponse("browser session error: " + err.Error()), nil
	}
	defer cancel()

	var clickActions []chromedp.Action
	if params.Ref != "" {
		id, err := resolveRef(ctx, browserCtx, params.Ref)
		if err != nil {
			return NewTextErrorResponse(err.Error()), nil
		}
		clickActions = []chromedp.Action{
			refClickAction(id, params.Ref),
			chromedp.Sleep(time.Duration(params.WaitAfterMs) * time.Millisecond),
		}
	} else if browserSessionIsJSDriven(ctx) {
		clickActions = []chromedp.Action{
			jsWaitVisible(params.Selector, jsDriverWaitTimeout),
			jsClick(params.Selector),
			chromedp.Sleep(time.Duration(params.WaitAfterMs) * time.Millisecond),
		}
	} else {
		clickActions = []chromedp.Action{
			chromedp.WaitVisible(params.Selector, chromedp.ByQuery),
			chromedp.Click(params.Selector, chromedp.ByQuery),
			chromedp.Sleep(time.Duration(params.WaitAfterMs) * time.Millisecond),
		}
	}

	if err := chromedp.Run(browserCtx, clickActions...); err != nil {
		return NewTextErrorResponse(fmt.Sprintf("click failed: %v", err)), nil
	}

	return NewStructuredResponse(map[string]any{
		"clicked":  true,
		"selector": params.Selector,
		"ref":      params.Ref,
	}), nil
}

// ─── BrowserFillTool ─────────────────────────────────────────────────────────

type BrowserFillTool struct{}

func NewBrowserFillTool() *BrowserFillTool { return &BrowserFillTool{} }

func (t *BrowserFillTool) Info() ToolInfo {
	return ToolInfo{
		Name:        "browser_fill",
		Description: "Fill a form input or textarea with a value, addressed by CSS selector. Prefer this for scripted form-filling; use desktop_type instead when the field is part of a mixed native+browser workflow already driven by desktop_observe/desktop_find refs.",
		Parameters: map[string]any{
			"ref": map[string]any{
				"type":        "string",
				"description": "Element ref from browser_get_content mode=snapshot (e.g. \"e12\"); alternative to selector",
			},
			"selector": map[string]any{
				"type":        "string",
				"description": "CSS selector of the input or textarea element",
			},
			"value": map[string]any{
				"type":        "string",
				"description": "Value to fill into the element",
			},
			"clear_first": map[string]any{
				"type":        "boolean",
				"description": "Clear existing value before filling (default true)",
			},
		},
		Required: []string{"value"},
	}
}

type browserFillParams struct {
	Ref        string `json:"ref"`
	Selector   string `json:"selector"`
	Value      string `json:"value"`
	ClearFirst *bool  `json:"clear_first"`
}

func (t *BrowserFillTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	var params browserFillParams
	if err := DecodeToolInput(call.Input, &params); err != nil {
		return NewTextErrorResponse("failed to parse parameters: " + err.Error()), nil
	}
	if params.Selector == "" && params.Ref == "" {
		return NewTextErrorResponse("selector or ref is required"), nil
	}

	clearFirst := true
	if params.ClearFirst != nil {
		clearFirst = *params.ClearFirst
	}

	browserCtx, cancel, err := getBrowserCtxWithTimeout(ctx)
	if err != nil {
		return NewTextErrorResponse("browser session error: " + err.Error()), nil
	}
	defer cancel()

	var actions []chromedp.Action
	if params.Ref != "" {
		id, err := resolveRef(ctx, browserCtx, params.Ref)
		if err != nil {
			return NewTextErrorResponse(err.Error()), nil
		}
		actions = []chromedp.Action{refFillAction(id, params.Ref, params.Value, clearFirst)}
	} else if browserSessionIsJSDriven(ctx) {
		// jsFill always sets the element's full value directly, so
		// clear_first is a no-op here (there is nothing to append to).
		actions = []chromedp.Action{
			jsWaitVisible(params.Selector, jsDriverWaitTimeout),
			jsFill(params.Selector, params.Value),
		}
	} else {
		actions = []chromedp.Action{
			chromedp.WaitVisible(params.Selector, chromedp.ByQuery),
		}
		if clearFirst {
			actions = append(actions, chromedp.Clear(params.Selector, chromedp.ByQuery))
		}
		actions = append(actions, chromedp.SendKeys(params.Selector, params.Value, chromedp.ByQuery))
	}

	if err := chromedp.Run(browserCtx, actions...); err != nil {
		return NewTextErrorResponse(fmt.Sprintf("fill failed: %v", err)), nil
	}

	return NewStructuredResponse(map[string]any{
		"filled":   true,
		"selector": params.Selector,
		"ref":      params.Ref,
	}), nil
}

// ─── BrowserScrollTool ───────────────────────────────────────────────────────

type BrowserScrollTool struct{}

func NewBrowserScrollTool() *BrowserScrollTool { return &BrowserScrollTool{} }

func (t *BrowserScrollTool) Info() ToolInfo {
	return ToolInfo{
		Name:        "browser_scroll",
		Description: "Scroll the page by the specified pixel amounts, or scroll the element with the given ref (from browser_get_content mode=snapshot) into view.",
		Parameters: map[string]any{
			"ref": map[string]any{
				"type":        "string",
				"description": "Element ref from browser_get_content mode=snapshot (e.g. \"e12\"); alternative to selector",
			},

			"x": map[string]any{
				"type":        "integer",
				"description": "Horizontal scroll pixels (default 0)",
			},
			"y": map[string]any{
				"type":        "integer",
				"description": "Vertical scroll pixels (default 500)",
			},
		},
		Required: []string{},
	}
}

type browserScrollParams struct {
	Ref string `json:"ref"`
	X   *int   `json:"x"`
	Y   *int   `json:"y"`
}

func (t *BrowserScrollTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	var params browserScrollParams
	if err := DecodeToolInput(call.Input, &params); err != nil {
		return NewTextErrorResponse("failed to parse parameters: " + err.Error()), nil
	}

	x := 0
	if params.X != nil {
		x = *params.X
	}
	y := 500
	if params.Y != nil {
		y = *params.Y
	}

	browserCtx, cancel, err := getBrowserCtxWithTimeout(ctx)
	if err != nil {
		return NewTextErrorResponse("browser session error: " + err.Error()), nil
	}
	defer cancel()

	if params.Ref != "" {
		id, err := resolveRef(ctx, browserCtx, params.Ref)
		if err != nil {
			return NewTextErrorResponse(err.Error()), nil
		}
		if err := chromedp.Run(browserCtx, refScrollAction(id, params.Ref)); err != nil {
			return NewTextErrorResponse(fmt.Sprintf("scroll failed: %v", err)), nil
		}
		return NewStructuredResponse(map[string]any{"scrolled": true, "ref": params.Ref}), nil
	}

	if err := chromedp.Run(browserCtx,
		chromedp.Evaluate(fmt.Sprintf("window.scrollBy(%d, %d)", x, y), nil),
	); err != nil {
		return NewTextErrorResponse(fmt.Sprintf("scroll failed: %v", err)), nil
	}

	return NewStructuredResponse(map[string]any{
		"scrolled": true,
		"x":        x,
		"y":        y,
	}), nil
}
