package api

import (
	"testing"
	"time"
)

// A replay window's default frames end on its end: the 1 hour window
// ending 8:50 has its last frame at 8:50, not at 8:49:20.
func TestRoundStepEndsOnTheWindow(t *testing.T) {
	for _, minutes := range []int{15, 60, 360} {
		to := time.Date(2026, 12, 24, 3, 20, 0, 0, time.UTC)
		from := to.Add(-time.Duration(minutes) * time.Minute)
		step := roundStep(to.Sub(from) / 59)
		if to.UnixMilli()%step.Milliseconds() != 0 {
			t.Errorf("%d min: step %s leaves no frame at the end", minutes, step)
		}
		if n := int(to.Sub(from)/step) + 1; n < 60 || n > MaxFrames {
			t.Errorf("%d min: %d frames", minutes, n)
		}
	}
	if got := roundStep(30 * 24 * time.Hour / 59); int(30*24*time.Hour/got)+1 > MaxFrames {
		t.Errorf("a 30 day window takes %s steps, too many frames", got)
	}
}
