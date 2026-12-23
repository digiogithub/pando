package uiauto

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"testing"

	"github.com/digiogithub/pando/internal/uiauto/core"
	"github.com/digiogithub/pando/internal/uiauto/screen"
)

// fakeMouse is a fakePhysical that also implements core.PhysicalMouse.
type fakeMouse struct {
	fakePhysical
	buttonClicks []struct {
		X, Y, Clicks int
		Button       string
	}
	drags [][4]int
	dragB string
}

func (f *fakeMouse) ClickButton(x, y int, button string, clicks int) error {
	f.buttonClicks = append(f.buttonClicks, struct {
		X, Y, Clicks int
		Button       string
	}{x, y, clicks, button})
	return f.returnErr
}

func (f *fakeMouse) Drag(x1, y1, x2, y2 int, button string) error {
	f.drags = append(f.drags, [4]int{x1, y1, x2, y2})
	f.dragB = button
	return f.returnErr
}

func mouseManager(t *testing.T, p core.PhysicalInput) *Manager {
	t.Helper()
	restore := fakeNewPhysicalInput(p, core.Capabilities{Mouse: true})
	t.Cleanup(restore)
	rd := fakeListDisplays([]screen.DisplayInfo{{Bounds: core.Bounds{W: 3840, H: 2160}, Primary: true}}, nil)
	t.Cleanup(rd)
	mgr, err := NewManager(testOptions(func(o *Options) { o.Backend = "null"; o.AllowPhysicalInput = true }))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	return mgr
}

func TestScreenshotSingleDownscaleAndGeometry(t *testing.T) {
	restore := fakeCaptureScreen(func(ctx context.Context, target screen.Target) (image.Image, error) {
		return syntheticImage(3840, 2160, color.RGBA{A: 255}), nil
	})
	defer restore()
	mgr := managerWithBackend(t, newFakeBackend(), testOptions(nil))
	data, _, info, err := mgr.CaptureScreenshot(context.Background(), "screen", false)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != 1568 || img.Bounds().Dy() != 882 {
		t.Fatalf("expected a single downscale to 1568x882, got %v", img.Bounds())
	}
	if info.ImageW != 1568 || info.SourceW != 3840 || info.SourceH != 2160 {
		t.Fatalf("bad info: %+v", info)
	}
	if info.Scale < 2.44 || info.Scale > 2.45 {
		t.Fatalf("scale = %v, want ~2.449", info.Scale)
	}
}

func TestImageToScreenRoundTrip(t *testing.T) {
	restore := fakeCaptureScreen(func(ctx context.Context, target screen.Target) (image.Image, error) {
		return syntheticImage(3840, 2160, color.RGBA{A: 255}), nil
	})
	defer restore()
	mgr := managerWithBackend(t, newFakeBackend(), testOptions(nil))
	if _, _, _, err := mgr.CaptureScreenshot(context.Background(), "screen", false); err != nil {
		t.Fatal(err)
	}
	// Centre of the image maps to the centre of the screen.
	x, y, _ := mgr.ImageToScreen(context.Background(), 784, 441)
	if x < 1915 || x > 1925 || y < 1075 || y > 1085 {
		t.Fatalf("centre maps to (%d,%d), want ~(1920,1080)", x, y)
	}
	// Round trip: screen -> image (by the scale) -> screen is within 1 scale step.
	info, _ := mgr.LastScreenshot(context.Background())
	for _, sx := range []int{0, 100, 2000, 3839} {
		ix := int(float64(sx) / info.Scale)
		bx, _, _ := mgr.ImageToScreen(context.Background(), ix, 0)
		if d := bx - sx; d < -3 || d > 3 {
			t.Fatalf("round trip %d -> %d -> %d", sx, ix, bx)
		}
	}
}

func TestImageToScreenWithoutScreenshotUsesDisplayScale(t *testing.T) {
	mgr := mouseManager(t, &fakePhysical{})
	x, y, info := mgr.ImageToScreen(context.Background(), 1568, 882)
	if x < 3835 || y < 2155 || info.Scale < 2.4 {
		t.Fatalf("got (%d,%d) scale %v", x, y, info.Scale)
	}
}

func TestImageToScreenRegionOrigin(t *testing.T) {
	info := ScreenshotInfo{ImageW: 100, ImageH: 50, SourceW: 200, SourceH: 100, OriginX: 10, OriginY: 20, Scale: 2}
	if x, y := info.ToScreen(50, 25); x != 110 || y != 70 {
		t.Fatalf("got (%d,%d)", x, y)
	}
}

func TestClickAtWithButtonsClicksAndDrag(t *testing.T) {
	fm := &fakeMouse{}
	mgr := mouseManager(t, fm)
	ctx := context.Background()

	if _, err := mgr.ClickAtWith(ctx, 10, 20, ClickOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(fm.clicks) != 1 || len(fm.buttonClicks) != 0 {
		t.Fatalf("plain click must use Click: %v %v", fm.clicks, fm.buttonClicks)
	}
	if _, err := mgr.ClickAtWith(ctx, 10, 20, ClickOptions{Button: "right", Clicks: 2}); err != nil {
		t.Fatal(err)
	}
	if len(fm.buttonClicks) != 1 || fm.buttonClicks[0].Button != "right" || fm.buttonClicks[0].Clicks != 2 {
		t.Fatalf("got %+v", fm.buttonClicks)
	}
	if _, err := mgr.ClickAtWith(ctx, 1, 2, ClickOptions{Button: "middle", DragTo: &[2]int{30, 40}}); err != nil {
		t.Fatal(err)
	}
	if len(fm.drags) != 1 || fm.drags[0] != [4]int{1, 2, 30, 40} || fm.dragB != "middle" {
		t.Fatalf("got %v %q", fm.drags, fm.dragB)
	}
}

func TestClickAtWithValidationAndUnsupported(t *testing.T) {
	ctx := context.Background()
	mgr := mouseManager(t, &fakePhysical{}) // no PhysicalMouse
	for name, o := range map[string]ClickOptions{
		"bad button":      {Button: "x"},
		"bad clicks":      {Clicks: 3},
		"drag and double": {Clicks: 2, DragTo: &[2]int{1, 1}},
	} {
		_, err := mgr.ClickAtWith(ctx, 1, 1, o)
		if de, ok := core.AsDesktopError(err); !ok || de.Code != core.ErrInvalidArgs {
			t.Fatalf("%s: expected INVALID_ARGS, got %v", name, err)
		}
	}
	for name, o := range map[string]ClickOptions{
		"right": {Button: "right"}, "double": {Clicks: 2}, "drag": {DragTo: &[2]int{5, 5}},
	} {
		_, err := mgr.ClickAtWith(ctx, 1, 1, o)
		if de, ok := core.AsDesktopError(err); !ok || de.Code != core.ErrPlatformNotSupported {
			t.Fatalf("%s: expected PLATFORM_NOT_SUPPORTED, got %v", name, err)
		}
	}
	// Out-of-bounds drag end is rejected.
	fm := &fakeMouse{}
	mgr = mouseManager(t, fm)
	if _, err := mgr.ClickAtWith(ctx, 1, 1, ClickOptions{DragTo: &[2]int{99999, 1}}); err == nil || len(fm.drags) != 0 {
		t.Fatalf("expected out-of-bounds drag rejection, got %v", err)
	}
}
