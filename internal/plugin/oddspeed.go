package plugin

// An odd speed: a subtitle that runs evenly too slowly or too fast, by a share
// no usual frame rate explains (9.6 %, say). Of 197 films 3 had one, from 9.4
// to 10 %. The rest of the check tries the usual rates and breaks only, so it
// left them alone.
//
// Harm decided how strict the rule is: each limit below keeps out what a try
// without it took for a speed. On 148 films with 29 made-up changes each it
// named none where there is none (2,812 checks, rows of cuts and other films'
// subtitles among them), and no line ended over 0.5 s from where its original
// had it (848 fixes). It finds a bit over half of the made-up speeds, 57 %, and
// more with the further pieces it may ask for. A change of a limit needs that
// count again.
//
// It goes by places: four words in a row that begin a line and stand once in
// the subtitle, heard at one time and written at another. Only Latin letters and
// digits make words here, so other scripts have no places and go on as before.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"

	"whisper-subtitles/internal/media"
)

const (
	// rateMin: a row of 20 to 60 small, even cuts looks like a speed inside
	// each piece too, up to 3 %. From 4 % on none did.
	rateMin = .04
	// rateNear is how close to a usual rate a speed is that one: the rest of
	// the check tries those.
	rateNear = .0015
	rateOn   = .8  // of the places lie on the line, within 1 s
	rateMore = 3.0 // times as many as any one shift or usual rate holds
	// ratePieces have rateBig places or more, most of them on the line. A
	// single piece that disagrees is a no: it can be a cut.
	ratePieces = 6
	rateBig    = 3
	ratePlaces = 12 // places at least
	// rateInside: the lines move inside the pieces at the same speed, give or
	// take this share of it. Big cuts don't do that.
	rateInside = .3
	// rateAfter pieces are in step after the fix, each within rateOffS
	// seconds, and rateMost of all with rateBig places. Without rateMost, cuts
	// of about the same length got through.
	rateAfter = 5
	rateMost  = .7
	rateOffS  = .5
	// rateEnd is the most lines before the first or after the last of them:
	// nobody heard whether those go on at the same speed.
	rateEnd = .3
	// A speed that only lacks pieces, on rateAskPlaces places at least, gets up
	// to rateAskMax further ones, each with rateAskLines lines or more.
	rateAskPlaces = 10
	rateAskMax    = 6
	rateAskLines  = 6
)

// oddFromFPS marks an odd speed in a fix, which HolyArrs gets as a change from
// 100 to 100 times the speed. No frame rate the plugin tries is as high.
const oddFromFPS = 100

// syncReport.MaybeSpeed: the subtitle may run at an odd speed the check didn't
// put right. So it is never turned down for being off.
const (
	speedMaybe = "maybe"
	// speedUnheard: some pieces had no answer, so another check may tell.
	speedUnheard = "unheard"
)

type ratePlace struct {
	piece    int
	at, writ float64 // s
}

type rateStep struct { // a piece in step afterwards
	from float64 // where it starts, s
	off  float64
}

type rateFacts struct {
	q, s                    float64 // written = q*heard + s
	places, on, flat, usual int
	near                    float64
	big, good               int
	inside                  float64
	steps                   []rateStep
	off, first, last        float64
	fixed                   []float64 // the lines' starts after the fix, s
}

var (
	rateNotes = regexp.MustCompile(`<[^>]*>|\{[^}]*\}|\[[^\]]*\]|\([^)]*\)`)
	rateWord  = regexp.MustCompile(`[a-z0-9']+`)
)

func rateWords(t string) (out []string) {
	for _, w := range rateWord.FindAllString(strings.ReplaceAll(strings.ToLower(t), "’", "'"), -1) {
		if w = strings.Trim(w, "'"); w != "" {
			out = append(out, w)
		}
	}
	return out
}

type rateSaid struct {
	w  string
	at float64 // s
}

type rateSeq struct {
	w         string
	cue, word int
}

// rateLines are the subtitle's words in order, and where each four in a row
// that was heard stands. The others would only take memory.
func rateLines(cues []Cue, said [][]rateSaid) ([]rateSeq, map[[4]string][]int) {
	heard := map[[4]string]bool{}
	for _, s := range said {
		for k := 0; k+3 < len(s); k++ {
			heard[[4]string{s[k].w, s[k+1].w, s[k+2].w, s[k+3].w}] = true
		}
	}
	var seq []rateSeq
	for i, c := range cues {
		for j, w := range rateWords(rateNotes.ReplaceAllString(c.Text, " ")) {
			seq = append(seq, rateSeq{w, i, j})
		}
	}
	at := map[[4]string][]int{}
	for k := 0; k+3 < len(seq); k++ {
		g := [4]string{seq[k].w, seq[k+1].w, seq[k+2].w, seq[k+3].w}
		if heard[g] {
			at[g] = append(at[g], k)
		}
	}
	return seq, at
}

// rateHeard are the words of each piece in the subtitle's language.
func rateHeard(wins []WindowText, subLang string) [][]rateSaid {
	out := make([][]rateSaid, len(wins))
	for i, w := range wins {
		if w.Err != nil || !heardIn(w, subLang) {
			continue
		}
		for _, s := range w.Tr.Segments {
			for _, x := range s.Words {
				for _, y := range rateWords(x.Word) {
					out[i] = append(out[i], rateSaid{y, float64(w.BaseMs)/1000 + x.Start})
				}
			}
		}
	}
	return out
}

// rateMatch gives, for one piece, each line that begins there: its index and when it was heard.
func rateMatch(said []rateSaid, seq []rateSeq, at map[[4]string][]int, each func(cue int, at float64)) {
	for k := 0; k+3 < len(said); k++ {
		p := at[[4]string{said[k].w, said[k+1].w, said[k+2].w, said[k+3].w}]
		if len(p) == 1 && seq[p[0]].word == 0 && said[k+3].at-said[k].at < 4 {
			each(seq[p[0]].cue, said[k].at)
		}
	}
}

// rateHold is the most places one shift holds at rate q, within 1.2 s, and that shift.
func rateHold(pl []ratePlace, q float64, d []float64) (int, float64) {
	d = d[:0]
	for _, p := range pl {
		d = append(d, p.writ-q*p.at)
	}
	sort.Float64s(d)
	n, s, j := 0, 0.0, 0
	for i := range d {
		for d[i]-d[j] > 1.2 {
			j++
		}
		if i-j+1 > n {
			n, s = i-j+1, (d[i]+d[j])/2
		}
	}
	return n, s
}

// rateLook finds the speed that holds the most places and what speaks for it;
// nil when there is too little to go by.
func rateLook(cues []Cue, wins []WindowText, subLang string) *rateFacts {
	said := rateHeard(wins, subLang)
	seq, grams := rateLines(cues, said)
	start := func(i int) float64 { return float64(cues[i].StartMs) / 1000 }
	var pl []ratePlace
	for w := range said {
		rateMatch(said[w], seq, grams, func(cue int, at float64) { pl = append(pl, ratePlace{w, at, start(cue)}) })
	}
	if len(pl) < rateAskPlaces {
		return nil
	}
	d := make([]float64, 0, len(pl))
	f := &rateFacts{places: len(pl), near: math.Inf(1)}
	f.flat, _ = rateHold(pl, 1, d)
	n := -1
	for k := 0; k <= 1500; k++ {
		q := .86 + float64(k)*.0002
		if m, s := rateHold(pl, q, d); m > n || m == n && s >= f.s {
			n, f.q, f.s = m, q, s
		}
	}
	var on []ratePlace
	for range 6 {
		on = on[:0]
		for _, p := range pl {
			if math.Abs(p.writ-f.q*p.at-f.s) < 1 {
				on = append(on, p)
			}
		}
		if len(on) < 8 {
			return nil
		}
		var mx, my, xy, xx float64
		for _, p := range on {
			mx, my = mx+p.at/float64(len(on)), my+p.writ/float64(len(on))
		}
		for _, p := range on {
			xy, xx = xy+(p.at-mx)*(p.writ-my), xx+(p.at-mx)*(p.at-mx)
		}
		if xx <= 0 {
			return nil
		}
		f.q = xy / xx
		f.s = my - f.q*mx
	}
	f.on = len(on)
	for _, a := range fpsRates {
		for _, b := range fpsRates {
			if r := a.exact / b.exact; a.label != b.label {
				f.near = min(f.near, math.Abs(f.q-r))
				if r > .85 && r < 1.18 {
					m, _ := rateHold(pl, r, d)
					f.usual = max(f.usual, m)
				}
			}
		}
	}
	all, held := map[int]int{}, map[int][]ratePlace{}
	for _, p := range pl {
		all[p.piece]++
	}
	for _, p := range on {
		held[p.piece] = append(held[p.piece], p)
	}
	var num, den float64
	for w := range said {
		if all[w] < rateBig {
			continue
		}
		f.big++
		g := held[w]
		if len(g)*2 < all[w] || len(g) < rateBig {
			continue
		}
		f.good++
		var a, b float64
		for _, p := range g {
			a, b = a+p.at/float64(len(g)), b+p.writ/float64(len(g))
		}
		for _, p := range g {
			num, den = num+(p.at-a)*(p.writ-b), den+(p.at-a)*(p.at-a)
		}
	}
	if den > 0 && f.q != 1 {
		f.inside = (num/den - 1) / (f.q - 1)
	}
	for i := range cues {
		f.fixed = append(f.fixed, (start(i)-f.s)/f.q)
	}
	for w := range said { // the pieces against the lines after the fix
		var ds []float64
		rateMatch(said[w], seq, grams, func(cue int, at float64) { ds = append(ds, f.fixed[cue]-at) })
		if len(ds) < 4 {
			continue
		}
		m, in := median(ds), 0
		for _, x := range ds {
			if math.Abs(x-m) <= .6 {
				in++
			}
		}
		if in*4 >= 3*len(ds) {
			f.steps = append(f.steps, rateStep{float64(wins[w].BaseMs) / 1000, m})
		}
	}
	f.off, f.first, f.last = 9, 1, 1
	if len(f.steps) > 0 {
		f.off = 0
		for _, x := range f.steps {
			f.off = max(f.off, math.Abs(x.off))
		}
		f.first, f.last = f.upTo(f.steps[0].from), 1-f.upTo(f.steps[len(f.steps)-1].from+90)
	}
	return f
}

// upTo is the share of the lines that start at t or before it, after the fix.
func (f *rateFacts) upTo(t float64) float64 {
	n := 0
	for _, x := range f.fixed {
		if x <= t {
			n++
		}
	}
	return float64(n) / float64(max(1, len(f.fixed)))
}

// why says what is missing for a speed, or nothing. few is set when more
// pieces could settle it.
func (f *rateFacts) why() (why string, few bool) {
	switch {
	case f == nil:
		return "too few places", false
	case math.Abs(f.q-1) < rateMin:
		return "none", false
	case f.near <= rateNear:
		return "a usual frame rate", false
	case float64(f.on) < rateOn*float64(f.places):
		return "too few on the line", false
	case float64(f.on) < rateMore*float64(max(f.flat, f.usual)):
		return "another way holds as much", false
	case f.good < f.big:
		return "a piece disagrees", false
	case f.big < 2:
		return "too few pieces", false
	case math.Abs(f.inside-1) > rateInside:
		return "no slope inside the pieces", false
	case len(f.steps) > 0 && f.off > rateOffS:
		return "off afterwards", false
	case f.places < ratePlaces:
		return "too few places", true
	case f.good < ratePieces:
		return "too few pieces", true
	case len(f.steps) < rateAfter:
		return "too few pieces afterwards", true
	case float64(len(f.steps)) < rateMost*float64(f.big):
		return "too few in step afterwards", true
	case max(f.first, f.last) > rateEnd:
		return "start or end not heard", true
	}
	return "", false
}

// maybe says whether a speed the rule says no to may be one all the same: it
// holds most places, and no usual rate explains it. Whatever why calls few is.
func (f *rateFacts) maybe() bool {
	return f != nil && math.Abs(f.q-1) >= rateMin && f.near > rateNear && float64(f.on) >= rateOn*float64(f.places)
}

// noteSpeed keeps with the outcome that f, of the pieces wins, may be a speed.
func noteSpeed(ctx context.Context, f *rateFacts, wins []WindowText) {
	if !f.maybe() {
		return
	}
	o := outcomeOf(ctx)
	o.maybeSpeed = speedMaybe
	if n, _ := lostWindows(wins); n > 0 {
		o.maybeSpeed = speedUnheard
	}
}

func (f *rateFacts) String() string {
	if f == nil {
		return "nothing to go by"
	}
	return fmt.Sprintf("rate %+.2f %%, %d of %d places on the line, %d and %d without it, %d of %d pieces, inside %.2f, afterwards %d within %.2f s, before %.0f %%, after %.0f %%",
		100*(f.q-1), f.on, f.places, f.flat, f.usual, f.good, f.big, f.inside, len(f.steps), f.off, 100*f.first, 100*f.last)
}

// fix is the change as HolyArrs gets it, which takes any pair of rates from 1
// to 120, and why it can't be sent, if so.
func (f *rateFacts) fix(cues []Cue) (SyncFix, string) {
	x := SyncFix{OffsetMS: int64(math.Round(-f.s/f.q*100) * 10), FromFPS: oddFromFPS, ToFPS: math.Round(f.q*1e8) / 1e6}
	if abs64(x.OffsetMS) > fitMaxOffsetMs {
		return x, fmt.Sprintf("offset %d ms is over HolyArrs's limit", x.OffsetMS)
	}
	neg := 0
	for _, t := range f.fixed {
		if t < 0 {
			neg++
		}
	}
	if neg > fitMaxNegativeCues {
		return x, fmt.Sprintf("it would move %d lines before the start", neg)
	}
	return x, ""
}

// rateStarts are up to rateAskMax places to hear more, on the corrected
// lines: first where the start or the end is missing, then in the widest
// stretch of lines between two pieces in step, there where the most lines
// are within 10 minutes of its middle, clear of every piece heard. Places lie
// on whole 10 s.
func rateStarts(f *rateFacts, wins []WindowText, durMs, videoMs int64) (out []int64) {
	ts := slices.Clone(f.fixed)
	sort.Float64s(ts)
	dur := float64(durMs) / 1000
	lines := func(a, b float64) int { return sort.SearchFloat64s(ts, b) - sort.SearchFloat64s(ts, a) }
	var in []float64 // starts of pieces in step, and of the ones planned
	for _, s := range f.steps {
		in = append(in, s.from)
	}
	for len(out) < rateAskMax {
		slices.Sort(in)
		type gap struct {
			a, b float64
			n    int
			end  bool
		}
		var gaps []gap
		a := 0.0
		for i := 0; i <= len(in); i++ {
			b := float64(videoMs) / 1000
			if i < len(in) {
				b = in[i]
			}
			g := gap{a: a, b: b, n: lines(a, b)}
			g.end = (i == 0 || i == len(in)) && float64(g.n) > rateEnd*float64(len(ts))
			gaps = append(gaps, g)
			if i < len(in) {
				a = in[i] + dur
			}
		}
		sort.SliceStable(gaps, func(i, j int) bool {
			if gaps[i].end != gaps[j].end {
				return gaps[i].end
			}
			return gaps[i].n > gaps[j].n
		})
		best, most := -1.0, rateAskLines-1
		for _, g := range gaps {
			// Where a sixth of all lines is left outside for a missing end,
			// otherwise the middle of the lines between: near there first.
			i, n := sort.SearchFloat64s(ts, g.a), len(ts)
			aim := ts[min(i+g.n/2, n-1)]
			switch {
			case g.end && g.a == 0:
				aim = ts[n/6]
			case g.end:
				aim = ts[n-1-n/6]
			}
			for _, near := range []float64{600, math.Inf(1)} {
				for _, t := range ts {
					st := math.Floor((t-1)/10) * 10
					if math.Abs(st-aim) > near || st < g.a || st+dur > g.b || slices.ContainsFunc(wins, func(w WindowText) bool { return math.Abs(float64(w.BaseMs)/1000-st) < dur }) ||
						slices.ContainsFunc(out, func(o int64) bool { return math.Abs(float64(o)/1000-st) < dur }) {
						continue
					}
					if n := lines(st, st+dur); n > most {
						best, most = st, n
					}
				}
				if best >= 0 {
					break
				}
			}
			if best >= 0 {
				break
			}
		}
		if best < 0 {
			break
		}
		out, in = append(out, int64(best)*1000), append(in, best)
	}
	return out
}

// result is what the report shows of the speed: the pieces that agree and what
// a fix needed.
func (f *rateFacts) result(fix SyncFix, wins []WindowText, subLang string) *FitResult {
	r := &FitResult{Timing: "words", OffsetMs: fix.OffsetMS, FromFPS: fix.FromFPS, ToFPS: fix.ToFPS, k: fix.FromFPS / fix.ToFPS, words: true, odd: true,
		Usable: f.big, Inliers: len(f.steps), FitAfter: float64(f.on) / float64(f.places)}
	for _, w := range wins {
		if w.Err == nil && heardIn(w, subLang) {
			r.LangWindows++
		}
	}
	low, high := math.Inf(1), math.Inf(-1)
	for _, s := range f.steps {
		low, high = min(low, s.off), max(high, s.off)
	}
	r.SpreadMs = int64(math.Round(1000 * (high - low)))
	return r
}

// speedWords says how a subtitle ran that fix puts right, or nothing when its
// speed wasn't odd. The pages say it the same way (report.js).
func speedWords(fix SyncFix) string {
	if fix.FromFPS != oddFromFPS {
		return ""
	}
	p, how := fix.ToFPS-100, "slowly"
	if p < 0 {
		p, how = -p, "fast"
	}
	return fmt.Sprintf("ran %.1f %% too %s", p, how)
}

// oddSpeed looks for an odd speed in the pieces heard, wins. One that only
// lacks pieces is judged once more with up to rateAskMax further ones, asked
// for like any other piece of a check; all are the pieces judged. A piece the
// server had no answer for is missing and never speaks for the speed. r is nil
// when there is none, and the check goes on as if nothing had been asked, but
// for the note that there may be one (noteSpeed).
func (k *checker) oddSpeed(ctx context.Context, c Candidate, v video, t media.Track, lang string, durMs int64, cues []Cue, wins []WindowText) (fix SyncFix, r *FitResult, why string, all []WindowText, err error) {
	f := rateLook(cues, wins, c.Language)
	no, few := f.why()
	if all = wins; few {
		all = slices.Clone(wins)
		starts := rateStarts(f, wins, durMs, v.Duration())
		k.logf("%s: maybe an odd speed, but %s (%s); listening to %d further windows", c, no, f, len(starts))
		for i, st := range starts {
			w := k.window(ctx, fmt.Sprintf("%s, speed window %d", c, i+1), v, t, st, durMs, lang)
			if err := ctx.Err(); err != nil {
				return fix, nil, "", wins, err
			}
			all = append(all, w)
			if errors.Is(w.Err, errASRTimeout) {
				// The others would wait as long. What the check asks for after
				// this waits out the queue's pause first.
				break
			}
		}
		slices.SortStableFunc(all, func(a, b WindowText) int { return cmp.Compare(a.BaseMs, b.BaseMs) })
		f = rateLook(cues, all, c.Language)
		no, _ = f.why()
	}
	if no == "" {
		fix, no = f.fix(cues)
	}
	if no != "" {
		if few {
			k.logf("%s: no odd speed: %s (%s)", c, no, f)
		}
		noteSpeed(ctx, f, all)
		return SyncFix{}, nil, "", wins, nil
	}
	return fix, f.result(fix, all, c.Language), fmt.Sprintf("%s (%s)", speedWords(fix), f), all, nil
}
