package plugin

import (
	"fmt"
	"maps"
	"math"
	"slices"
)

// windowShifts is the median shift of each usable window.
func windowShifts(anchors []anchor) map[int]float64 {
	per, out := map[int][]float64{}, map[int]float64{}
	for _, a := range anchors {
		per[a.window] = append(per[a.window], a.d)
	}
	for w, ds := range per {
		if len(ds) >= fitMinAnchors {
			out[w] = median(ds)
		}
	}
	return out
}

// shiftAt is the shift heard in the part around window w, and the one the
// fix gives its lines: 0 for a part close enough to be left as it is.
func (r FitResult) shiftAt(w int) (heard, sent float64) {
	for i, g := range r.Segments {
		if w <= g.LastWin || i == len(r.Segments)-1 {
			return g.raw, float64(g.OffsetMs)
		}
	}
	return float64(r.OffsetMs), float64(r.OffsetMs)
}

// lostPart says whether windows went unheard where no other tells the shift:
// before the first or after the last that agrees with the fix, or two or
// more between such windows. The subtitle may be right there.
func (r FitResult) lostPart(wins []WindowText) bool {
	heard := windowShifts(r.anchors)
	lost, agreed := 0, false
	for i := range wins {
		part, _ := r.shiftAt(i)
		if m, ok := heard[i]; ok && math.Abs(m-part) <= fitInlierTolMs {
			if lost > 1 || lost == 1 && !agreed {
				return true
			}
			lost, agreed = 0, true
		} else if n, _ := unheardWindows(wins[i : i+1]); n > 0 {
			lost++
		}
	}
	return lost > 0
}

// oddEnd says why the first or last usable window speaks against the fix:
// its lines would end up fitTolMs or more further off than they are now. A
// subtitle that is right again after a late cut is heard by that window
// alone, and segmentize takes a lone one for noise. An end that is off
// already may get up to that much worse, for the lines the fix puts right.
func (r FitResult) oddEnd() (why string, ok bool) {
	heard, asIs := windowShifts(r.anchors), windowShifts(r.before)
	ws := slices.Sorted(maps.Keys(heard))
	if len(ws) == 0 {
		return "", false
	}
	for _, w := range []int{ws[0], ws[len(ws)-1]} {
		// Too few lines matched as they are count as right now (0).
		_, sent := r.shiftAt(w)
		now, after := math.Abs(asIs[w]), math.Abs(heard[w]-sent)
		if after-now >= fitTolMs {
			return fmt.Sprintf("window %d, at an end of the subtitle, heard its lines %.0f ms off, and the fix would leave them %.0f ms off; no fix is sent that moves an end away from its speech", w+1, now, after), true
		}
	}
	return "", false
}
