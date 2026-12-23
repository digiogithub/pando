package input

import "time"

// dragSteps is the number of intermediate pointer moves emitted between
// the press and the release of a drag, so applications that track motion
// (drag-and-drop, sliders, text selection) see a real gesture.
const dragSteps = 8

// dragPause is the delay between drag phases/steps.
const dragPause = 15 * time.Millisecond

// dragPoints returns the intermediate points from (x1,y1) to (x2,y2),
// excluding the start and ending exactly at (x2,y2).
func dragPoints(x1, y1, x2, y2 int) [][2]int {
	pts := make([][2]int, 0, dragSteps)
	for i := 1; i <= dragSteps; i++ {
		pts = append(pts, [2]int{x1 + (x2-x1)*i/dragSteps, y1 + (y2-y1)*i/dragSteps})
	}
	return pts
}
