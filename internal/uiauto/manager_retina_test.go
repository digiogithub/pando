package uiauto

import (
	"context"
	"image"
	"image/color"
	"testing"

	"github.com/digiogithub/pando/internal/uiauto/core"
	"github.com/digiogithub/pando/internal/uiauto/screen"
)

// A Retina main display: 1512x982 points, 3024x1964 pixels (backing 2x).
func retinaDisplays() func() {
	return fakeListDisplays([]screen.DisplayInfo{{Bounds: core.Bounds{W: 1512, H: 982}, Primary: true, Scale: 2}}, nil)
}

func TestRetinaScreenshotToPoints(t *testing.T) {
	defer retinaDisplays()()
	defer fakeCaptureScreen(func(ctx context.Context, target screen.Target) (image.Image, error) {
		return syntheticImage(3024, 1964, color.RGBA{A: 255}), nil
	})()
	mgr := managerWithBackend(t, newFakeBackend(), testOptions(nil))
	_, _, info, err := mgr.CaptureScreenshot(context.Background(), "screen", false)
	if err != nil {
		t.Fatal(err)
	}
	if info.BackingScale != 2 || info.SourceW != 3024 {
		t.Fatalf("info = %+v", info)
	}
	// Image is 3024 px wide (< 1568 cap? no: capped to 1568). Right edge of
	// the image must map to the right edge in POINTS (1512), not pixels.
	x, y, _ := mgr.ImageToScreen(context.Background(), info.ImageW, info.ImageH)
	if x != 1512 || y != 982 {
		t.Fatalf("bottom-right maps to (%d,%d), want (1512,982)", x, y)
	}
	if x, y, _ := mgr.ImageToScreen(context.Background(), info.ImageW/2, info.ImageH/2); x < 755 || x > 757 || y < 490 || y > 492 {
		t.Fatalf("centre maps to (%d,%d)", x, y)
	}
}

func TestRetinaImageToScreenBeforeAnyScreenshot(t *testing.T) {
	defer retinaDisplays()()
	mgr := managerWithBackend(t, newFakeBackend(), testOptions(nil))
	_, _, info := mgr.ImageToScreen(context.Background(), 0, 0)
	x, y, _ := mgr.ImageToScreen(context.Background(), info.ImageW, info.ImageH)
	if info.BackingScale != 2 || x != 1512 || y != 982 {
		t.Fatalf("got (%d,%d) %+v", x, y, info)
	}
}

func TestRetinaRegionOriginInPoints(t *testing.T) {
	// 100x50 pt element at (200,300) points captured as 200x100 px, no downscale.
	info := ScreenshotInfo{ImageW: 200, ImageH: 100, SourceW: 200, SourceH: 100, OriginX: 200, OriginY: 300, Scale: 1, BackingScale: 2}
	if x, y := info.ToScreen(100, 50); x != 250 || y != 325 {
		t.Fatalf("got (%d,%d), want (250,325)", x, y)
	}
	// Non-Retina and unset backing scale behave identically.
	plain := ScreenshotInfo{ImageW: 200, ImageH: 100, SourceW: 200, SourceH: 100, Scale: 1}
	if x, _ := plain.ToScreen(100, 0); x != 100 {
		t.Fatalf("got %d", x)
	}
}

func TestLastScreenshotPerSession(t *testing.T) {
	defer fakeListDisplays([]screen.DisplayInfo{{Bounds: core.Bounds{W: 1000, H: 500}, Primary: true}}, nil)()
	size := map[string]int{"a": 1000, "b": 500}
	var cur string
	defer fakeCaptureScreen(func(ctx context.Context, target screen.Target) (image.Image, error) {
		return syntheticImage(size[cur], size[cur]/2, color.RGBA{A: 255}), nil
	})()
	mgr := managerWithBackend(t, newFakeBackend(), testOptions(nil))
	ca, cb := WithSession(context.Background(), "a"), WithSession(context.Background(), "b")
	cur = "a"
	if _, _, _, err := mgr.CaptureScreenshot(ca, "screen", false); err != nil {
		t.Fatal(err)
	}
	cur = "b"
	if _, _, _, err := mgr.CaptureScreenshot(cb, "screen", false); err != nil {
		t.Fatal(err)
	}
	ia, _ := mgr.LastScreenshot(ca)
	ib, _ := mgr.LastScreenshot(cb)
	if ia.SourceW != 1000 || ib.SourceW != 500 {
		t.Fatalf("sessions mixed: %+v %+v", ia, ib)
	}
	if _, ok := mgr.LastScreenshot(context.Background()); ok {
		t.Fatal("global slot must not see session screenshots")
	}
	if _, ok := mgr.LastScreenshot(WithSession(context.Background(), "c")); ok {
		t.Fatal("unknown session must have no screenshot")
	}
}

func TestClickWithButtonUsesPhysicalCenter(t *testing.T) {
	fm := &fakeMouse{}
	defer fakeNewPhysicalInput(fm, core.Capabilities{Mouse: true})()
	b := newFakeBackend()
	target := elem(core.RoleButton, "Save")
	target.AppID = "app1"
	target.Bounds = core.Bounds{X: 10, Y: 20, W: 20, H: 40}
	b.findResult = []*core.Element{target}
	mgr := managerWithBackend(t, b, testOptions(nil))
	mgr.physical = fm
	els, _, err := mgr.Find(context.Background(), core.Scope{AppID: "app1"}, `button[name="Save"]`, 0)
	if err != nil {
		t.Fatal(err)
	}
	ref := els[0].ID

	res, err := mgr.ClickWith(context.Background(), ref, ClickOptions{Button: "right", Clicks: 1})
	if err != nil || res.Method != "physical" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if len(fm.buttonClicks) != 1 || fm.buttonClicks[0].X != 20 || fm.buttonClicks[0].Y != 40 || fm.buttonClicks[0].Button != "right" {
		t.Fatalf("clicks = %+v", fm.buttonClicks)
	}
	// Plain left click stays on the accessibility path.
	if res, err := mgr.ClickWith(context.Background(), ref, ClickOptions{}); err != nil || res.Method != "native" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if _, err := mgr.ClickWith(context.Background(), ref, ClickOptions{DragTo: &[2]int{1, 1}}); err == nil {
		t.Fatal("drag must be rejected")
	}
}
