package plugin

import (
	"fmt"
	"math"

	"whisper-subtitles/internal/media"
)

// shortTailShare is how many of a short video's lines (media.ShortMs) may
// come after the last one heard at the new timing. With every window heard,
// at most 21% did in 88 real episodes of 7 to 12 minutes, so past a quarter
// the last window heard nothing at that timing.
const shortTailShare = 0.25

// tooShort says why a video can't be checked at all: it holds fewer windows
// than must agree on a fix (media.WindowStarts), whatever they hear.
func tooShort(wins []WindowText) (why string, ok bool) {
	return fmt.Sprintf("the video is too short to check: a fix needs %d pieces of it that agree, and it holds %d", fitMinInliers, len(wins)), len(wins) < fitMinInliers
}

// endUnheard says why too little of a short video was heard to give its end
// the fix: too many lines come after the last one heard at the new timing.
// A longer video is heard to four fifths of its runtime or further.
func (r FitResult) endUnheard(cues []Cue, durMs int64) (why string, ok bool) {
	if durMs >= media.ShortMs {
		return "", false
	}
	last := int64(-1)
	for _, a := range r.anchors {
		if part, _ := r.shiftAt(a.window); math.Abs(a.d-part) <= fitInlierTolMs {
			last = max(last, cues[a.last].StartMs)
		}
	}
	n := 0
	for _, c := range cues {
		if c.StartMs > last {
			n++
		}
	}
	if float64(n) <= shortTailShare*float64(len(cues)) {
		return "", false
	}
	return fmt.Sprintf("too little of this short video was heard to say that the new timing holds to the end: %d of the %d lines come after the last one heard at it", n, len(cues)), true
}
