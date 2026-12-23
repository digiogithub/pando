package screen

import (
	"image"
	"testing"

	"github.com/digiogithub/pando/internal/uiauto/core"
)

func TestScaledRegionRetina(t *testing.T) {
	got := scaledRegion(core.Bounds{X: 110, Y: 220, W: 50, H: 30}, 0, 0, 2)
	if want := image.Rect(220, 440, 320, 500); got != want {
		t.Fatalf("got %v want %v", got, want)
	}
	// Secondary display with origin offset, scale 1.
	got = scaledRegion(core.Bounds{X: 1930, Y: 10, W: 20, H: 20}, 1920, 0, 1)
	if want := image.Rect(10, 10, 30, 30); got != want {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestDisplayBackingScaleDefault(t *testing.T) {
	if (DisplayInfo{}).BackingScale() != 1 || (DisplayInfo{Scale: 2}).BackingScale() != 2 {
		t.Fatal("bad default")
	}
}
