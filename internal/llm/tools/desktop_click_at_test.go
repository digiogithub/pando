package tools

import (
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/uiauto"
	"github.com/digiogithub/pando/internal/uiauto/core"
)

func scale2(x, y int) (int, int, float64) { return x * 2, y * 2, 2 }

func TestPlanDesktopClickAtImageSpaceDefault(t *testing.T) {
	dx, dy := 10, 20
	plan, err := planDesktopClickAt(DesktopClickAtParams{X: 5, Y: 6, Button: "Right", Clicks: 1, DragToX: &dx, DragToY: &dy}, scale2)
	if err != nil {
		t.Fatal(err)
	}
	if plan.X != 10 || plan.Y != 12 || plan.Opts.Button != "right" || plan.Opts.DragTo == nil || *plan.Opts.DragTo != [2]int{20, 40} {
		t.Fatalf("bad plan: %+v", plan)
	}
}

func TestPlanDesktopClickAtScreenSpaceNoConversion(t *testing.T) {
	plan, err := planDesktopClickAt(DesktopClickAtParams{X: 5, Y: 6, CoordinateSpace: "screen", Clicks: 2}, func(x, y int) (int, int, float64) {
		t.Fatal("convert must not be called for screen space")
		return 0, 0, 0
	})
	if err != nil || plan.X != 5 || plan.Y != 6 || plan.Opts.Clicks != 2 || plan.Opts.Button != "left" {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
}

func TestPlanDesktopClickAtValidation(t *testing.T) {
	one := 1
	cases := map[string]DesktopClickAtParams{
		"space":     {CoordinateSpace: "bogus"},
		"button":    {Button: "side"},
		"clicks":    {Clicks: 3},
		"half drag": {DragToX: &one},
		"drag x2":   {Clicks: 2, DragToX: &one, DragToY: &one},
	}
	for name, p := range cases {
		_, err := planDesktopClickAt(p, scale2)
		if de, ok := core.AsDesktopError(err); !ok || de.Code != core.ErrInvalidArgs {
			t.Errorf("%s: expected INVALID_ARGS, got %v", name, err)
		}
	}
}

func TestDesktopClickAtToolRejectsBadArgsBeforePermission(t *testing.T) {
	withDesktopTestConfig(t, nil, func() {
		tool := NewDesktopClickAtTool(newTestPermissionService(false))
		resp, _ := tool.Run(desktopTestCtx(), ToolCall{Input: `{"x":1,"y":1,"button":"side"}`})
		assertErrorCode(t, resp, "INVALID_ARGS")
	})
}

func TestDesktopScreenshotCaptionReportsScale(t *testing.T) {
	c := desktopScreenshotCaption(uiauto.ScreenshotInfo{ImageW: 1568, ImageH: 882, SourceW: 3840, SourceH: 2160, Scale: 2.449})
	for _, want := range []string{"1568x882", "3840x2160", "2.4490", "coordinate_space"} {
		if !strings.Contains(c, want) {
			t.Errorf("caption %q missing %q", c, want)
		}
	}
}
