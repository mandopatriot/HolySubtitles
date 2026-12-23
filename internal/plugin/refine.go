package plugin

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"

	"whisper-subtitles/internal/media"
)

// Extra windows where pieces disagree. The 12 usual windows are about four
// minutes apart, so a part between two breaks that are close together, such
// as the stretch between two ad gaps, may hold only one or two of them: too
// few to be a part (breakMinWindows). Where two neighbouring runs of agreeing
// windows disagree and either has fewer than breakMinWindows, refine hears
// an extra window in the widest stretch between them that no window has
// heard, and again, until every run is long enough, no stretch is left that
// holds a window without overlapping another (overlapping windows hear the
// same lines, so they would not be separate evidence), a round's windows all
// heard too few lines, or refineMaxWindows were added. A video where enough windows agree is heard in the usual 12 only.
const (
	refineMaxWindows = 12 // extra windows for one subtitle
	refineMaxRounds  = 6
)

// run is a stretch of consecutive usable windows agreeing on one shift, as
// segmentize builds them.
type run struct {
	first, last int // window indices
	n           int
	b           float64 // the median of its windows' shifts
}

// runsOf builds the runs from the anchors of wins.
func runsOf(anchors []anchor, nWins int) []run {
	per := make([][]float64, nWins)
	for _, a := range anchors {
		per[a.window] = append(per[a.window], a.d)
	}
	var runs []run
	var bs []float64
	for w, ds := range per {
		if len(ds) < fitMinAnchors {
			continue
		}
		m := median(ds)
		if n := len(runs); n > 0 && math.Abs(m-runs[n-1].b) <= fitInlierTolMs {
			bs = append(bs, m)
			runs[n-1].last, runs[n-1].n, runs[n-1].b = w, runs[n-1].n+1, median(bs)
			continue
		}
		bs = []float64{m}
		runs = append(runs, run{first: w, last: w, n: 1, b: m})
	}
	return runs
}

// refineStarts gives where to hear an extra window: for each two
// neighbouring runs that disagree, either of them short, the middle of the
// widest stretch between them no window has heard, when a whole window fits
// there. why names each, for the log.
func refineStarts(wins []WindowText, anchors []anchor, durMs int64) (starts []int64, why []string) {
	runs := runsOf(anchors, len(wins))
	for i := 1; i < len(runs); i++ {
		a, b := runs[i-1], runs[i]
		if a.n >= breakMinWindows && b.n >= breakMinWindows {
			continue
		}
		// The free stretches between the end of a's last window and the
		// start of b's first, around every window in between.
		at, end := wins[a.last].endMs(durMs), wins[b.first].BaseMs
		lo, hi := int64(0), int64(0)
		for w := a.last + 1; w <= b.first; w++ {
			s := min(wins[w].BaseMs, end)
			if s-at > hi-lo {
				lo, hi = at, s
			}
			at = max(at, wins[w].endMs(durMs))
		}
		if hi-lo < durMs {
			continue
		}
		starts = append(starts, (lo+hi)/2-durMs/2)
		why = append(why, fmt.Sprintf("windows %d and %d heard %+d ms and %+d ms", a.last+1, b.first+1,
			int64(math.Round(a.b/10)*10), int64(math.Round(b.b/10)*10)))
	}
	return starts, why
}

// refine hears extra windows where pieces disagree and returns wins with
// them, in order. lang is sent with each upload; subLang is the
// subtitle's. A window that got no answer in time ends the check.
func (k *checker) refine(ctx context.Context, who string, v video, t media.Track, lang, subLang string, durMs int64, cues []Cue, wins []WindowText) ([]WindowText, error) {
	cands := candidates(cues)
	added := 0
	for round := 0; round < refineMaxRounds && added < refineMaxWindows; round++ {
		r := fitSubtitle(cues, subLang, wins)
		if r.LangWindows < fitMinLangWindows {
			return wins, nil
		}
		ratio := r.k
		if ratio == 0 {
			ratio = 1
		}
		counts := make([]bool, len(wins))
		for i, w := range wins {
			counts[i] = w.Err == nil && heardIn(w, subLang)
		}
		words := wordTimings(wins, counts)
		starts, why := refineStarts(wins, anchorsFor(cands, wins, counts, ratio, words), durMs)
		if len(starts) == 0 {
			return wins, nil
		}
		usable := 0
		for i, st := range starts {
			if added == refineMaxWindows {
				break
			}
			added++
			k.logf("%s: %s; extra window %d at %s", who, why[i], added, srtStamp(st))
			w := k.window(ctx, fmt.Sprintf("%s, extra window %d", who, added), v, t, st, durMs, lang)
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if errors.Is(w.Err, errASRTimeout) {
				return nil, w.Err
			}
			if withoutWords(w, subLang, words) {
				w.Err = errNoWords // lost, as in loseWordless
			}
			if w.Err == nil && heardIn(w, subLang) && len(anchorsFor(cands, []WindowText{w}, []bool{true}, ratio, words)) >= fitMinAnchors {
				usable++
			}
			wins = append(wins, w)
		}
		sort.SliceStable(wins, func(a, b int) bool { return wins[a].BaseMs < wins[b].BaseMs })
		if usable == 0 {
			// The stretches left are quiet: more windows there would hear
			// nothing either.
			return wins, nil
		}
	}
	return wins, nil
}

// Windows for a film with little speech. Too few of the usual windows match
// enough lines there, even when all that do agree. Where only their number
// falls short, hearQuiet hears up to quietMaxWindows more, one at a time,
// where the subtitle has many lines (quietStart), until enough agree or one
// of them disagrees. What a fix needs stays the same.
const (
	quietMaxWindows = 4
	// A window must hold this many lines with enough words to match. In
	// testing 89% of such windows heard enough of them to count, and 27% of
	// those with fewer; of the first, 2% heard another shift than the rest.
	quietMinLines = 9
)

// quietStart gives where to hear one more window for r, or none unless the
// windows heard point to one shift and only too few of them do: at least
// breakMinWindows, with the shares a fix needs. Of the stretches between two
// that agree (or before the first, or from the last to the end of the usual
// windows) it takes the one with the most lines, and there the place that
// holds the most of them, clear of every window heard. The lines are looked
// for where the agreeing windows say they are spoken.
func quietStart(r FitResult, cues []Cue, wins []WindowText, durMs int64) (start int64, ok bool) {
	if !r.TooFew || len(r.Segments) > 1 || r.Inliers < breakMinWindows ||
		float64(r.Inliers) < fitMinInlierShare*float64(r.Usable) || r.FitAfter < fitMinFitShare {
		return 0, false
	}
	var ts []int64
	for _, c := range cues {
		if len(tokens(c.Text)) >= fitMinTokens {
			ts = append(ts, r.scale(c.StartMs)+r.OffsetMs)
		}
	}
	lines := func(lo, hi int64) (n int) {
		for _, t := range ts {
			if t >= lo && t < hi {
				n++
			}
		}
		return n
	}
	heard := windowShifts(r.anchors)
	lo, most := int64(0), 0
	for i, w := range wins {
		hi := w.BaseMs
		if m, usable := heard[i]; !usable || math.Abs(m-float64(r.OffsetMs)) > fitInlierTolMs {
			if i < len(wins)-1 {
				continue
			}
			hi += durMs
		}
		if n := lines(lo, hi); n > most {
			best := quietMinLines - 1
			for _, t := range ts {
				st := t - saidSlackMs
				if st < lo || st+durMs > hi || slices.ContainsFunc(wins, func(w WindowText) bool { return abs64(w.BaseMs-st) < durMs }) {
					continue
				}
				if in := lines(st, st+durMs); in > best {
					start, ok, best, most = st, true, in, n
				}
			}
		}
		lo = w.endMs(durMs)
	}
	return start, ok
}

// hearQuiet hears the windows quietStart gives and returns wins with them, in
// order. It stops at one that hears another shift, since that part of the
// video may be right as it is, and at a lost one, since the check is then
// tried again later. One that got no answer in time ends the check. The
// windows heard are returned with any error, for the report.
func (k *checker) hearQuiet(ctx context.Context, who string, v video, t media.Track, lang, subLang string, durMs int64, cues []Cue, wins []WindowText) ([]WindowText, error) {
	odd := 0 // the usual windows that disagree
	for n := 1; n <= quietMaxWindows; n++ {
		if lost, _ := lostWindows(wins); lost > 0 {
			break
		}
		r := fitSubtitle(cues, subLang, wins)
		if n == 1 {
			odd = r.Usable - r.Inliers
		}
		st, ok := quietStart(r, cues, wins, durMs)
		if !ok || r.Usable-r.Inliers > odd {
			break
		}
		k.logf("%s: %s; further window %d where the subtitle has many lines, at %s", who, r.Reason, n, srtStamp(st))
		w := k.window(ctx, fmt.Sprintf("%s, further window %d", who, n), v, t, st, durMs, lang)
		if err := ctx.Err(); err != nil {
			return wins, err
		}
		if errors.Is(w.Err, errASRTimeout) {
			return wins, w.Err
		}
		if withoutWords(w, subLang, r.words) {
			w.Err = errNoWords // lost, as in loseWordless
		}
		wins = append(wins, w)
		sort.SliceStable(wins, func(a, b int) bool { return wins[a].BaseMs < wins[b].BaseMs })
	}
	return wins, nil
}

// Windows at the end. The usual windows stop short of the credits (media.
// WindowStarts), so where the shift changes again near the end, the lines
// after the last window take the last part's shift with nothing to check
// it: in testing a break at 90% of the lines left the last 10% two seconds
// off. With breaks, when more than endMinShare of the lines come after the
// last line heard at the last part's shift, hearEnds hears up to
// endMaxWindows windows over where those lines would be said, after the
// last window. Windows that agree with the last part make it longer; two or
// more at another shift are a part of their own, and its break is placed
// as any other. One usable window there at another shift, with no other to
// back it, a second or more from the last part's shift, leaves the subtitle
// alone: it was heard to check those lines, and it doesn't hear them at the
// shift they would get. So does a last part only end windows heard that
// nothing confirms. Lines better left as they are need neither (keepEnds).
const (
	endMinShare   = 0.05
	endMaxWindows = 3
)

// endStarts gives where to hear end windows for r, or none: over the heard
// times of the lines after the last one heard at the last part's shift,
// after the last window and within the video.
func endStarts(r FitResult, cues []Cue, wins []WindowText, durMs, videoMs int64) []int64 {
	segs := r.Segments
	if len(segs) < 2 || !r.words || len(cues) == 0 {
		return nil
	}
	_, tail := unheardEnds(segs, r.anchors, len(cues))
	if float64(tail) <= endMinShare*float64(len(cues)) {
		return nil
	}
	heardTo := int64(0)
	for _, w := range wins {
		heardTo = max(heardTo, w.endMs(durMs))
	}
	last := int64(math.Round(segs[len(segs)-1].raw))
	var ts []int64
	for c := len(cues) - tail; c < len(cues); c++ {
		if h := r.scale(cues[c].StartMs) + last; h >= heardTo && h < videoMs {
			ts = append(ts, h)
		}
	}
	if len(ts) < fitMinAnchors {
		return nil
	}
	lo, hi := max(heardTo, ts[0]-saidSlackMs), min(videoMs, ts[len(ts)-1]+saidSlackMs)
	n := int(min(int64(endMaxWindows), max(1, (hi-lo)/durMs)))
	if n == 1 {
		return []int64{max(lo, min((lo+hi)/2-durMs/2, videoMs-durMs))}
	}
	starts := make([]int64, n)
	for j := range starts {
		starts[j] = lo + int64(j)*(hi-lo-durMs)/int64(n-1)
	}
	return starts
}

// endNear says whether end window w heard its lines between fitMinShiftWordsMs
// and fitTolMs off the last part's shift, and at which shift. A closing song
// reads like that (each lyric line opens with a note sign: 630 ms in
// testing), and so do all the windows on it, so they can't be told from a
// small break and would move the part's shift, or be one of their own.
func endNear(r FitResult, raw float64, w WindowText, subLang string) (float64, bool) {
	if w.Err != nil || !heardIn(w, subLang) {
		return 0, false
	}
	if r.k == 0 {
		r.k = 1
	}
	var ds []float64
	for _, a := range anchorsFor(r.cands, []WindowText{w}, []bool{true}, r.k, r.words) {
		ds = append(ds, a.d)
	}
	if len(ds) < fitMinAnchors {
		return 0, false
	}
	m := median(ds)
	off := math.Abs(m - raw)
	return m, off >= fitMinShiftWordsMs && off < fitTolMs
}

// hearEnds hears the end windows endStarts gives and returns wins with them,
// in order, with errRule for one window there heard at another shift alone,
// unless its lines are better left as they are (keepEnds).
// One the server can't do (it fails on it, or gives no answer in time) is
// left out: the windows go where the credits are, and the check goes on as
// without them. So is one heard a little off the last part's shift
// (endNear). The windows heard are returned with any error, for the report.
func (k *checker) hearEnds(ctx context.Context, who string, v video, t media.Track, lang, subLang string, durMs int64, cues []Cue, wins []WindowText) ([]WindowText, error) {
	r := fitSubtitle(cues, subLang, wins)
	if r.TooFew {
		return wins, nil
	}
	starts := endStarts(r, cues, wins, durMs, v.Duration())
	if len(starts) == 0 {
		return wins, nil
	}
	_, tail := unheardEnds(r.Segments, r.anchors, len(cues))
	k.logf("%s: the last %d lines (%.0f%%) come after the last heard at the last part's shift; %d windows at the end", who, tail, 100*float64(tail)/float64(len(cues)), len(starts))
	ends := map[int64]bool{}
	last := r.Segments[len(r.Segments)-1]
	for i, st := range starts {
		w := k.window(ctx, fmt.Sprintf("%s, end window %d", who, i+1), v, t, st, durMs, lang)
		if err := ctx.Err(); err != nil {
			return wins, err
		}
		if errors.Is(w.Err, errASRTimeout) {
			k.logf("%s: end window at %s: %v; going on without the windows at the end", who, srtStamp(st), w.Err)
			break
		}
		if errors.Is(w.Err, errASRFailed) {
			k.logf("%s: end window at %s: %v; going on without it", who, srtStamp(st), w.Err)
			continue
		}
		// As for probes: a lost window, or one back without word timings,
		// is tried again later.
		if n, first := lostWindows([]WindowText{w}); n > 0 {
			return wins, fmt.Errorf("%w: an end window was lost (%v)", errCutOff, first)
		}
		if w.Err != nil { // refused, damaged, or no audio there
			k.logf("%s: end window at %s: %v; going on without it", who, srtStamp(st), w.Err)
			continue
		}
		if withoutWords(w, subLang, r.words) {
			return wins, fmt.Errorf("%w: the end window at %s came back without word timings; breaks are fixed only with word timings", errCutOff, srtStamp(st))
		}
		if m, ok := endNear(r, last.raw, w, subLang); ok {
			k.logf("%s: end window at %s heard the last lines at %+d ms, too near the last part's %+d ms to tell a change from a song's timing; left out", who, srtStamp(st), int64(math.Round(m/10)*10), last.OffsetMs)
			continue
		}
		ends[w.BaseMs] = true
		w.end = true
		wins = append(wins, w)
	}
	sort.SliceStable(wins, func(a, b int) bool { return wins[a].BaseMs < wins[b].BaseMs })
	r = fitSubtitle(cues, subLang, wins)
	if len(r.Segments) < 2 {
		return wins, nil
	}
	inPart := map[int]bool{}
	for _, g := range r.Segments {
		for _, w := range g.wins {
			inPart[w] = true
		}
	}
	per := map[int][]float64{}
	for _, a := range r.anchors {
		per[a.window] = append(per[a.window], a.d)
	}
	g := r.Segments[len(r.Segments)-1]
	for w := range wins {
		ds := per[w]
		if !ends[wins[w].BaseMs] || inPart[w] || len(ds) < fitMinAnchors {
			continue
		}
		// Under fitTolMs off is not taken as another shift: in testing an
		// end window on a closing song (its lines open with a note sign)
		// heard a correct subtitle 630 ms off.
		m := median(ds)
		if before := r.Segments[len(r.Segments)-2]; w < g.FirstWin && math.Abs(m-before.raw) < fitTolMs {
			continue
		}
		if math.Abs(m-g.raw) >= fitTolMs {
			return wins, fmt.Errorf("%w: end window at %s heard the last lines at %+d ms, not at the last part's %+d ms, and no other window backs it; the end of the subtitle is not given a shift it isn't heard at",
				errRule, srtStamp(wins[w].BaseMs), int64(math.Round(m/10)*10), g.OffsetMs)
		}
	}
	return wins, nil
}
