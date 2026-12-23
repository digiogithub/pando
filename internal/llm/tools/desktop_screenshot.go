package tools

import (
	"context"
	"encoding/base64"
	"fmt"

	"github.com/digiogithub/pando/internal/permission"
	"github.com/digiogithub/pando/internal/uiauto"
)

const (
	DesktopScreenshotToolName        = "desktop_screenshot"
	desktopScreenshotToolDescription = `Capture a screenshot of the screen, a window, or an element's bounds.

WHEN TO USE THIS TOOL:
- Use as a fallback when desktop_observe/desktop_find cannot describe what
  you need (custom-drawn UI, canvas/game content, visual verification) —
  prefer the semantic tools whenever the accessibility tree has the answer.
- Captures the whole screen/window, so it can show a browser window
  alongside native windows in one image — something browser_screenshot
  (page/element only) cannot do. Use browser_screenshot instead when you
  only need a picture of the page or one page element.

HOW TO USE:
- Provide target: "screen" (default), "window:<windowId>", or a qualified
  element ref (e.g. "@s8f3k2p9:e17") to crop to that element's bounds.
- This captures the user's whole screen or window, so it always asks for
  permission first, even though it does not change anything.
- Set grid:true to overlay a light coordinate grid with axis labels
  (in the returned image's own pixel coordinates, the default space of
  desktop_click_at) on the image. Use this when you intend to follow up
  with desktop_click_at: it makes it far easier to estimate accurate (x,y)
  values from the image than eyeballing a bare screenshot. Off by default to keep plain screenshots uncluttered.

RETURNS:
- The captured image (downscaled once to at most 1568 px on the long side)
  as a real image block, plus a text line stating the image size, the
  captured screen size and the scale factor.
- {ok:false, error:{code,message,suggestion}} on failure, including
  PERM_DENIED when the user declines the permission prompt, and
  PLATFORM_NOT_SUPPORTED when no screen-capture backend is available.`
)

type DesktopScreenshotParams struct {
	Target string `json:"target,omitempty"`
	Grid   bool   `json:"grid,omitempty"`
}

type DesktopScreenshotTool struct {
	permissions permission.Service
}

func NewDesktopScreenshotTool(permissions permission.Service) *DesktopScreenshotTool {
	return &DesktopScreenshotTool{permissions: permissions}
}

func (t *DesktopScreenshotTool) Info() ToolInfo {
	return ToolInfo{
		Name:        DesktopScreenshotToolName,
		Description: desktopScreenshotToolDescription,
		Parameters: map[string]any{
			"target": map[string]any{
				"type":        "string",
				"description": `"screen" (default), "window:<windowId>", or a qualified element ref to crop to its bounds`,
			},
			"grid": map[string]any{
				"type":        "boolean",
				"description": "Overlay a coordinate grid + axis labels (screenshot pixels) to help estimate desktop_click_at coordinates. Default false.",
			},
		},
		Required: []string{},
	}
}

func (t *DesktopScreenshotTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	var params DesktopScreenshotParams
	if err := DecodeToolInput(call.Input, &params); err != nil {
		return NewTextErrorResponse("failed to parse parameters: " + err.Error()), nil
	}
	target := params.Target
	if target == "" {
		target = "screen"
	}

	if resp, ok := requestDesktopPermission(ctx, t.permissions, DesktopScreenshotToolName, "screenshot",
		fmt.Sprintf("Capture a screenshot of %s", target), params); !ok {
		return resp, nil
	}

	mgr, err := desktopManager()
	if err != nil {
		return desktopErrorResponse(err), nil
	}

	data, _, info, err := mgr.CaptureScreenshot(desktopSessionContext(ctx), target, params.Grid)
	if err != nil {
		return desktopErrorResponse(err), nil
	}

	// The image is already downscaled exactly once by the manager; it is
	// not normalised again here so image size == reported image size.
	return ToolResponse{
		Type:    ToolResponseTypeImage,
		Content: base64.StdEncoding.EncodeToString(data),
		Caption: desktopScreenshotCaption(info),
	}, nil
}

// desktopScreenshotCaption states the image size, captured screen size and
// scale factor so the model knows which coordinate space it is looking at.
func desktopScreenshotCaption(info uiauto.ScreenshotInfo) string {
	backing := ""
	if info.BackingScale > 1 {
		backing = fmt.Sprintf("; display backing scale %.1fx (input coordinates are points = captured px / %.1f)", info.BackingScale, info.BackingScale)
	}
	return fmt.Sprintf(
		"Screenshot: image %dx%d px; captured area %dx%d px at origin (%d,%d); scale factor %.4f (captured px = image px x scale)%s. "+
			"desktop_click_at takes (x,y) in THIS image's pixel space by default; pass coordinate_space:\"screen\" for raw screen pixels.",
		info.ImageW, info.ImageH, info.SourceW, info.SourceH, info.OriginX, info.OriginY, info.Scale, backing)
}
