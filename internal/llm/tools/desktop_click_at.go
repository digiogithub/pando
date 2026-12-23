package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/digiogithub/pando/internal/permission"
	"github.com/digiogithub/pando/internal/uiauto"
	"github.com/digiogithub/pando/internal/uiauto/core"
)

const (
	DesktopClickAtToolName        = "desktop_click_at"
	desktopClickAtToolDescription = `Click a raw screen coordinate. This is the VISION FALLBACK, not a shortcut.

WHEN TO USE THIS TOOL:
- Only when desktop_observe/desktop_find genuinely cannot describe the
  target: custom-drawn UI (canvas apps, games), a remote desktop window
  rendered as a single opaque surface, or an app whose accessibility
  implementation is broken/missing. Always try desktop_find/desktop_observe
  first -- this tool acts blind, with no idea what is actually at (x,y).
- A quick signal before reaching for this: call desktop_find with a broad
  selector first. If it returns nothing and the backend genuinely lacks
  accessibility support for this app (PLATFORM_NOT_SUPPORTED/no matches
  despite the element being visible), coordinate clicking is warranted.

HOW TO USE:
- First call desktop_screenshot (grid:true helps) and estimate (x,y) of
  the target in THAT IMAGE's pixel space. By default x,y (and drag_to_x/
  drag_to_y) are screenshot-image coordinates; they are converted to real
  screen pixels with the last screenshot's scale factor (reported in the
  screenshot text). Pass coordinate_space:"screen" to give raw screen
  pixels instead. If no screenshot was taken yet the scale the next one
  would have is used.
- button: "left" (default), "right" or "middle". clicks: 1 (default) or 2
  (double click). Drag: set both drag_to_x and drag_to_y to press at
  (x,y), move to the target and release (clicks must be 1).
- Right/middle/double click and drag need a backend with extended mouse
  support; otherwise PLATFORM_NOT_SUPPORTED is returned.
- The converted coordinates are validated against the actual captured
  display bounds before anything is sent to the OS.
- Requires the desktop policy to allow physical input
  (DesktopAllowPhysicalInput); always asks for permission first, since this
  is a blind coordinate action with no semantic target to describe.

RETURNS:
- {ok:true, method:"physical", source:"vision", screen_x, screen_y} --
  every result is marked source:"vision" so it is always distinguishable
  from a semantic (accessibility-tree) action; screen_x/screen_y are the
  real screen pixels actually used.
- {ok:false, error:{code,message,suggestion}} on failure, including
  INVALID_ARGS for out-of-bounds coordinates, POLICY_DENIED when physical
  input is disabled, and PERM_DENIED when the user declines the prompt.`
)

// Coordinate spaces accepted by desktop_click_at.
const (
	DesktopCoordSpaceImage  = "image"
	DesktopCoordSpaceScreen = "screen"
)

type DesktopClickAtParams struct {
	X               int    `json:"x"`
	Y               int    `json:"y"`
	CoordinateSpace string `json:"coordinate_space,omitempty"`
	Button          string `json:"button,omitempty"`
	Clicks          int    `json:"clicks,omitempty"`
	DragToX         *int   `json:"drag_to_x,omitempty"`
	DragToY         *int   `json:"drag_to_y,omitempty"`
}

// desktopClickPlan is a validated, screen-space click request.
type desktopClickPlan struct {
	X, Y   int
	Opts   uiauto.ClickOptions
	Scale  float64
	Screen bool
}

// planDesktopClickAt validates params and converts coordinates to real
// screen pixels. convert maps a screenshot-space point to screen pixels
// (Manager.ImageToScreen); it is only used for coordinate_space "image".
func planDesktopClickAt(p DesktopClickAtParams, convert func(x, y int) (int, int, float64)) (desktopClickPlan, error) {
	var plan desktopClickPlan
	space := strings.ToLower(strings.TrimSpace(p.CoordinateSpace))
	switch space {
	case "", DesktopCoordSpaceImage, "screenshot":
		space = DesktopCoordSpaceImage
	case DesktopCoordSpaceScreen:
	default:
		return plan, core.NewInvalidArgsError(`coordinate_space must be "image" (default) or "screen"`)
	}
	button, err := core.NormalizeMouseButton(p.Button)
	if err != nil {
		return plan, err
	}
	clicks := p.Clicks
	if clicks == 0 {
		clicks = 1
	}
	if clicks != 1 && clicks != 2 {
		return plan, core.NewInvalidArgsError("clicks must be 1 or 2")
	}
	if (p.DragToX == nil) != (p.DragToY == nil) {
		return plan, core.NewInvalidArgsError("drag_to_x and drag_to_y must be given together")
	}
	if p.DragToX != nil && clicks != 1 {
		return plan, core.NewInvalidArgsError("a drag cannot be combined with clicks=2")
	}
	plan.Opts = uiauto.ClickOptions{Button: button, Clicks: clicks}
	plan.Scale = 1
	plan.Screen = space == DesktopCoordSpaceScreen
	plan.X, plan.Y = p.X, p.Y
	var dx, dy int
	if p.DragToX != nil {
		dx, dy = *p.DragToX, *p.DragToY
	}
	if !plan.Screen {
		plan.X, plan.Y, plan.Scale = convert(p.X, p.Y)
		if p.DragToX != nil {
			dx, dy, _ = convert(dx, dy)
		}
	}
	if p.DragToX != nil {
		plan.Opts.DragTo = &[2]int{dx, dy}
	}
	return plan, nil
}

type DesktopClickAtTool struct {
	permissions permission.Service
}

func NewDesktopClickAtTool(permissions permission.Service) *DesktopClickAtTool {
	return &DesktopClickAtTool{permissions: permissions}
}

func (t *DesktopClickAtTool) Info() ToolInfo {
	return ToolInfo{
		Name:        DesktopClickAtToolName,
		Description: desktopClickAtToolDescription,
		Parameters: map[string]any{
			"x": map[string]any{
				"type":        "integer",
				"description": "X coordinate in the desktop_screenshot image's pixel space (or screen pixels if coordinate_space is \"screen\")",
			},
			"y": map[string]any{
				"type":        "integer",
				"description": "Y coordinate in the desktop_screenshot image's pixel space (or screen pixels if coordinate_space is \"screen\")",
			},
			"coordinate_space": map[string]any{
				"type":        "string",
				"enum":        []string{"image", "screen"},
				"description": `"image" (default): coordinates as seen in the last screenshot, converted with its scale factor; "screen": raw screen pixels`,
			},
			"button": map[string]any{
				"type":        "string",
				"enum":        []string{"left", "right", "middle"},
				"description": `Mouse button (default "left")`,
			},
			"clicks": map[string]any{
				"type":        "integer",
				"enum":        []int{1, 2},
				"description": "1 (default) or 2 for a double click",
			},
			"drag_to_x": map[string]any{
				"type":        "integer",
				"description": "Drag: X of the release point (same coordinate space as x); requires drag_to_y",
			},
			"drag_to_y": map[string]any{
				"type":        "integer",
				"description": "Drag: Y of the release point (same coordinate space as y); requires drag_to_x",
			},
		},
		Required: []string{"x", "y"},
	}
}

func (t *DesktopClickAtTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	var params DesktopClickAtParams
	if err := DecodeToolInput(call.Input, &params); err != nil {
		return NewTextErrorResponse("failed to parse parameters: " + err.Error()), nil
	}

	mgr, err := desktopManager()
	if err != nil {
		return desktopErrorResponse(err), nil
	}

	plan, err := planDesktopClickAt(params, func(x, y int) (int, int, float64) {
		sx, sy, info := mgr.ImageToScreen(desktopSessionContext(ctx), x, y)
		return sx, sy, info.Scale
	})
	if err != nil {
		return desktopErrorResponse(err), nil
	}

	kind := "click"
	switch {
	case plan.Opts.DragTo != nil:
		kind = fmt.Sprintf("%s-button drag to (%d,%d)", plan.Opts.Button, plan.Opts.DragTo[0], plan.Opts.DragTo[1])
	case plan.Opts.Button != "left" || plan.Opts.Clicks != 1:
		kind = fmt.Sprintf("%s-button x%d click", plan.Opts.Button, plan.Opts.Clicks)
	}
	description := fmt.Sprintf(
		"Blind coordinate %s at screen position (%d,%d) -- no semantic element target, this is the vision fallback",
		kind, plan.X, plan.Y)
	if resp, ok := requestDesktopPermission(ctx, t.permissions, DesktopClickAtToolName, "click_at", description, params); !ok {
		return resp, nil
	}

	result, err := mgr.ClickAtWith(ctx, plan.X, plan.Y, plan.Opts)
	if err != nil {
		return desktopErrorResponse(err), nil
	}

	return NewStructuredResponse(map[string]any{
		"ok":       true,
		"method":   result.Method,
		"source":   "vision",
		"screen_x": plan.X,
		"screen_y": plan.Y,
		"notes":    result.Notes,
	}), nil
}
