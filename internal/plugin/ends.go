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

// askedEnds are the usable windows ws from each end inwards, up to the
// first that agrees with its part.
func (r FitResult) askedEnds(ws []int, heard map[int]float64) (out []int) {
	back := slices.Clone(ws)
	slices.Reverse(back)
	for _, end := range [][]int{ws, back} {
		for _, w := range end {
			out = append(out, w)
			if part, _ := r.shiftAt(w); math.Abs(heard[w]-part) <= fitInlierTolMs {
				break
			}
		}
	}
	return out
}

// oddEnd says why the first or last usable window speaks against the fix:
// its lines would end up fitTolMs or more further off than they are now. A
// subtitle that is right again after a late cut is heard by that window
// alone, and segmentize takes a lone one for noise. Two windows that hear a
// shift each are noise to it as well, so the ones further in are asked too
// (askedEnds). An end that is off already may get up to that much worse, for
// the lines the fix puts right.
func (r FitResult) oddEnd() (why string, ok bool) {
	heard, asIs := windowShifts(r.anchors), windowShifts(r.before)
	ws := slices.Sorted(maps.Keys(heard))
	if len(ws) == 0 {
		return "", false
	}
	for _, w := range r.askedEnds(ws, heard) {
		// Too few lines matched as they are count as right now (0).
		_, sent := r.shiftAt(w)
		now, after := math.Abs(asIs[w]), math.Abs(heard[w]-sent)
		if after-now >= fitTolMs {
			return fmt.Sprintf("window %d, at an end of the subtitle, heard its lines %.0f ms off, and the fix would leave them %.0f ms off; no fix is sent that moves an end away from its speech", w+1, now, after), true
		}
	}
	return "", false
}

// clearWindow is a usable window most of whose matched lines agree on its
// shift. Lines matched by mistake are scattered.
type clearWindow struct {
	d           float64 // the median
	n           int     // the lines within fitInlierTolMs of it
	first, last int     // of those lines, in the subtitle
}

func clearWindows(anchors []anchor) map[int]clearWindow {
	out, all := map[int]clearWindow{}, map[int]int{}
	shifts := windowShifts(anchors)
	for _, a := range anchors {
		m, ok := shifts[a.window]
		all[a.window]++
		if !ok || math.Abs(a.d-m) > fitInlierTolMs {
			continue
		}
		c, seen := out[a.window]
		if !seen {
			c = clearWindow{d: m, first: a.first, last: a.last}
		}
		c.n++
		c.first, c.last = min(c.first, a.first), max(c.last, a.last)
		out[a.window] = c
	}
	maps.DeleteFunc(out, func(w int, c clearWindow) bool { return c.n < fitMinAnchors || 2*c.n <= all[w] })
	return out
}

// When an end of a subtitle that is in sync counts as wrong: its window is
// this far off, from now and from the rest, by at least this many lines. In
// right subtitles a last window read 1.02 s off by phrases, and one in the
// middle 1.75 s off by words, in a film with few lines.
const (
	wrongEndMs    = 2000
	wrongEndLines = 5
)

// wrongPart says which part isn't right in a subtitle that is in sync by
// most windows: an end whose window hears it well off, or two or more
// windows whose lines are further away than a sync can move them, as after a
// long scene the video lacks. No fix is safe for either. One window in the
// middle that disagrees is noise, as everywhere.
func (r FitResult) wrongPart(cues []Cue, subLang string, wins []WindowText) (why string, ok bool) {
	if !r.inSync {
		return "", false
	}
	heard, sure := windowShifts(r.anchors), clearWindows(r.anchors)
	agrees := func(w int) bool { return math.Abs(heard[w]-float64(r.OffsetMs)) <= fitInlierTolMs }
	// A window that hears a song or a scene again, which the subtitle has
	// only once, matches the lines of the first time. A part that is off
	// still comes after every line heard before it, and before the later ones.
	inOrder := func(w int, c clearWindow) bool {
		for o, x := range sure {
			if agrees(o) && (w > o && c.first <= x.last || w < o && c.last >= x.first) {
				return false
			}
		}
		return true
	}
	ws := slices.Sorted(maps.Keys(heard))
	back := slices.Clone(ws)
	slices.Reverse(back)
	for _, end := range [][]int{ws, back} {
		for _, w := range end {
			if agrees(w) {
				break
			}
			c, ok := sure[w]
			if ok && c.n >= wrongEndLines && min(math.Abs(c.d), math.Abs(c.d-float64(r.OffsetMs))) >= wrongEndMs && inOrder(w, c) {
				return fmt.Sprintf("only part of it is in sync: window %d, at an end of the subtitle, heard its lines %+.0f ms off", w+1, c.d), true
			}
		}
	}
	// The windows that matched too little within fitSearchMs, looked for in
	// the whole subtitle.
	rest := make([]bool, len(wins))
	for i, w := range wins {
		_, has := heard[i]
		rest[i] = !has && w.Err == nil && heardIn(w, subLang)
	}
	far := clearWindows(anchorsWithin(candidates(cues), wins, rest, 1, r.Timing == "words", math.Inf(1)))
	maps.DeleteFunc(far, func(w int, c clearWindow) bool { return math.Abs(c.d) <= fitSearchMs || !inOrder(w, c) })
	if len(far) < 2 {
		return "", false
	}
	first := slices.Min(slices.Collect(maps.Keys(far)))
	return fmt.Sprintf("only part of it is in sync: %d windows, the first window %d, heard its lines %+.0f ms off, more than the %d ms a sync can move them", len(far), first+1, far[first].d, fitMaxOffsetMs), true
}
