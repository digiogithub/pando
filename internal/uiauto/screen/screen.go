// Package screen implements the cross-platform screen capture layer of the
// Pando Desktop Controller, used by Manager.Screenshot
// (internal/uiauto/manager.go). Each platform-specific file
// (screen_windows.go, screen_linux.go, screen_darwin.go, screen_other.go)
// provides its own Capture/Displays/Capabilities implementation, selected
// at compile time by //go:build tags. No file in this package uses cgo.
package screen

import (
	"image"
	"math"

	"github.com/digiogithub/pando/internal/uiauto/core"
)

// Target selects what to capture: the whole of Display (0 = primary/first
// display when Region and WindowID are both unset), a specific pixel
// Region (screen coordinates), or a specific WindowID (backend-defined
// identifier, as returned by core.WindowInfo.ID). At most one of Region /
// WindowID should be set; when both are empty, the whole Display is
// captured.
type Target struct {
	Display  int
	Region   *core.Bounds
	WindowID string
}

// DisplayInfo describes one physical/logical display.
type DisplayInfo struct {
	Index   int
	Name    string
	Bounds  core.Bounds
	Primary bool
	// Scale is the backing scale factor: captured pixels per Bounds unit
	// (Bounds are input coordinates). 2 on a macOS Retina display; 0 or 1
	// elsewhere.
	Scale float64
}

// BackingScale returns Scale, defaulting to 1.
func (d DisplayInfo) BackingScale() float64 {
	if d.Scale <= 0 {
		return 1
	}
	return d.Scale
}

// scaledRegion converts a region given in input coordinates (points) into
// a pixel rectangle of a display whose top-left is (originX, originY) in
// the same coordinates and whose backing scale is scale.
func scaledRegion(r core.Bounds, originX, originY int, scale float64) image.Rectangle {
	if scale <= 0 {
		scale = 1
	}
	x0 := int(math.Round(float64(r.X-originX) * scale))
	y0 := int(math.Round(float64(r.Y-originY) * scale))
	x1 := int(math.Round(float64(r.X+r.W-originX) * scale))
	y1 := int(math.Round(float64(r.Y+r.H-originY) * scale))
	return image.Rect(x0, y0, x1, y1)
}
