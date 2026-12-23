package tools

import (
	"context"
	"encoding/base64"
	"fmt"
	"math"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// Full-page screenshots are clipped to these CSS-pixel bounds. The image
// pipeline scales every image to a ~1568 px long side, so a taller capture
// only becomes unreadable; scroll and take another screenshot instead.
const (
	browserScreenshotMaxWidth  = 1920
	browserScreenshotMaxHeight = 4096
)

const (
	BrowserScreenshotToolName        = "browser_screenshot"
	browserScreenshotToolDescription = `Take a screenshot of the current page or a specific element.

WHEN TO USE THIS TOOL:
- Use to visually inspect the current state of the browser page
- Useful for verifying navigation results, UI elements, or page layout
- Scoped to the page/element (via a CSS selector), not the whole screen —
  use desktop_screenshot instead when you need to see the browser window
  alongside other native windows, or when you don't have a CSS selector for
  the region you want.

HOW TO USE:
- Optionally provide a CSS selector to capture a specific element
- Optionally set JPEG quality (1-100, default 80)
- By default only the visible viewport is captured
- Set full_page to capture the scrollable page (clipped to 1920x4096 CSS px)

RETURNS:
- Base64-encoded image bytes of the page or element`
)

type BrowserScreenshotParams struct {
	Selector string `json:"selector,omitempty"`
	Quality  int    `json:"quality,omitempty"`
	FullPage bool   `json:"full_page,omitempty"`
}

type BrowserScreenshotTool struct{}

func NewBrowserScreenshotTool() *BrowserScreenshotTool {
	return &BrowserScreenshotTool{}
}

func (t *BrowserScreenshotTool) Info() ToolInfo {
	return ToolInfo{
		Name:        BrowserScreenshotToolName,
		Description: browserScreenshotToolDescription,
		Parameters: map[string]any{
			"selector": map[string]any{
				"type":        "string",
				"description": "CSS selector of the element to capture; if empty, captures the viewport (optional)",
			},
			"quality": map[string]any{
				"type":        "integer",
				"description": "JPEG quality 1-100 (default 80, only used when format is jpeg) (optional)",
			},
			"full_page": map[string]any{
				"type":        "boolean",
				"description": "Capture the full scrollable page (clipped to 1920x4096 CSS px) instead of just the viewport (default false) (optional)",
			},
		},
		Required: []string{},
	}
}

func (t *BrowserScreenshotTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	var params BrowserScreenshotParams
	if err := DecodeToolInput(call.Input, &params); err != nil {
		return NewTextErrorResponse("failed to parse parameters: " + err.Error()), nil
	}

	quality := params.Quality
	if quality <= 0 || quality > 100 {
		quality = 80
	}

	browserCtx, cancel, err := getBrowserCtxWithTimeout(ctx)
	if err != nil {
		return NewTextErrorResponse("browser not available: " + err.Error()), nil
	}
	defer cancel()

	var buf []byte
	var action chromedp.Action
	var truncated bool

	switch {
	case params.Selector != "":
		if browserSessionIsJSDriven(ctx) {
			action = jsElementScreenshot(params.Selector, &buf, quality)
		} else {
			action = chromedp.Screenshot(params.Selector, &buf, chromedp.NodeVisible)
		}
	case params.FullPage:
		action = cappedFullPageScreenshot(&buf, quality, &truncated)
	default:
		action = viewportScreenshot(&buf, quality)
	}

	if err := chromedp.Run(browserCtx, action); err != nil {
		return NewTextErrorResponse("screenshot failed: " + err.Error()), nil
	}

	encoded := base64.StdEncoding.EncodeToString(buf)
	resp := ToolResponse{
		Type:    ToolResponseTypeImage,
		Content: encoded,
	}
	if truncated {
		resp = WithResponseMetadata(resp, map[string]any{
			"truncated": true,
			"note":      fmt.Sprintf("full page clipped to %dx%d CSS px; scroll and capture again for the rest", browserScreenshotMaxWidth, browserScreenshotMaxHeight),
		})
	}
	return resp, nil
}

// screenshotFormat picks PNG for quality 100 and JPEG otherwise, as the
// element capture does.
func screenshotFormat(quality int) page.CaptureScreenshotFormat {
	if quality >= 100 {
		return page.CaptureScreenshotFormatPng
	}
	return page.CaptureScreenshotFormatJpeg
}

// viewportScreenshot captures only what is visible in the viewport.
func viewportScreenshot(buf *[]byte, quality int) chromedp.Action {
	return chromedp.ActionFunc(func(ctx context.Context) error {
		data, err := page.CaptureScreenshot().
			WithFormat(screenshotFormat(quality)).
			WithQuality(int64(quality)).
			WithFromSurface(true).
			Do(ctx)
		if err != nil {
			return err
		}
		*buf = data
		return nil
	})
}

// fullPageClip bounds a page's content size to the screenshot cap. It reports
// whether the page was larger than the cap.
func fullPageClip(width, height float64) (*page.Viewport, bool) {
	w := math.Ceil(width)
	h := math.Ceil(height)
	truncated := false
	if w > browserScreenshotMaxWidth {
		w, truncated = browserScreenshotMaxWidth, true
	}
	if h > browserScreenshotMaxHeight {
		h, truncated = browserScreenshotMaxHeight, true
	}
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	return &page.Viewport{X: 0, Y: 0, Width: w, Height: h, Scale: 1}, truncated
}

// cappedFullPageScreenshot captures the scrollable page from the top, clipped
// to browserScreenshotMaxWidth x browserScreenshotMaxHeight.
func cappedFullPageScreenshot(buf *[]byte, quality int, truncated *bool) chromedp.Action {
	return chromedp.ActionFunc(func(ctx context.Context) error {
		_, _, contentSize, _, _, cssContentSize, err := page.GetLayoutMetrics().Do(ctx)
		if err != nil {
			return fmt.Errorf("layout metrics: %w", err)
		}
		size := cssContentSize
		if size == nil {
			size = contentSize
		}
		if size == nil {
			return fmt.Errorf("layout metrics: no content size")
		}
		clip, cut := fullPageClip(size.Width, size.Height)
		*truncated = cut
		data, err := page.CaptureScreenshot().
			WithFormat(screenshotFormat(quality)).
			WithQuality(int64(quality)).
			WithClip(clip).
			WithCaptureBeyondViewport(true).
			WithFromSurface(true).
			Do(ctx)
		if err != nil {
			return err
		}
		*buf = data
		return nil
	})
}
