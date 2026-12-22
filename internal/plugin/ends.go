package plugin

import (
	"fmt"
	"maps"
	"math"
	"slices"
)

// heardShifts is the median shift of each usable window.
func (r FitResult) heardShifts() map[int]float64 {
	per, out := map[int][]float64{}, map[int]float64{}
	for _, a := range r.anchors {
		per[a.window] = append(per[a.window], a.d)
	}
	for w, ds := range per {
		if len(ds) >= fitMinAnchors {
			out[w] = median(ds)
		}
	}
	return out
}

// shiftAt is the shift the fix gives the lines around window w.
func (r FitResult) shiftAt(w int) float64 {
	for i, g := range r.Segments {
		if w <= g.LastWin || i == len(r.Segments)-1 {
			return g.raw
		}
	}
	return float64(r.OffsetMs)
}

// lostPart says whether windows were lost where no other tells the shift:
// before the first or after the last that agrees with the fix, or two or
// more between such windows. The subtitle may be right there.
func (r FitResult) lostPart(wins []WindowText) bool {
	heard := r.heardShifts()
	lost, agreed := 0, false
	for i := range wins {
		if m, ok := heard[i]; ok && math.Abs(m-r.shiftAt(i)) <= fitInlierTolMs {
			if lost > 1 || lost == 1 && !agreed {
				return true
			}
			lost, agreed = 0, true
		} else if n, _ := lostWindows(wins[i : i+1]); n > 0 {
			lost++
		}
	}
	return lost > 0
}

// oddEnd says why the first or last usable window speaks against the fix:
// it is fitTolMs or more off the shift its lines would get. A subtitle that
// is right again after a late cut is heard by that window alone, and
// segmentize takes a lone one for noise.
func (r FitResult) oddEnd() (why string, ok bool) {
	heard := r.heardShifts()
	ws := slices.Sorted(maps.Keys(heard))
	if len(ws) == 0 {
		return "", false
	}
	for _, w := range []int{ws[0], ws[len(ws)-1]} {
		if m, at := heard[w], r.shiftAt(w); math.Abs(m-at) >= fitTolMs {
			return fmt.Sprintf("window %d, at an end of the subtitle, heard its lines at %+.0f ms, not at %+.0f ms; that end is not given a shift it doesn't hear", w+1, m, at), true
		}
	}
	return "", false
}
