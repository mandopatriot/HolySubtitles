package plugin

import (
	"cmp"
	"math"
	"math/bits"
	"slices"
)

// Placing a subtitle by when somebody speaks, without its words. A subtitle
// that translates the original shares hardly a word with the dub, but its
// lines are up while somebody speaks in either of them. So it is slid over
// the voice heard in the usual pieces, and the place is only believed when
// it stands out from every other. The numbers are from a study of saved
// answers and real videos: 611 of 616 subtitles off by one shift or frame
// rate were placed, none of 3,758 that belong to another video was, and of
// 616 with a break 78 were taken for one steady shift.
const (
	voiceStepMs      = 100   // the search goes by this much
	voiceFineMs      = 20    // and closes in by this
	voiceRangeMs     = 60000 // how far a subtitle is slid either way
	voiceEdgeMs      = 2000  // a best place this near the end of that isn't one
	voiceRoomMs      = voiceRangeMs + voiceEdgeMs
	voiceMinPieces   = 7     // pieces with a voice; the study had no fewer
	voiceMinPieceMs  = 20000 // a shorter piece doesn't count
	voiceMinSaidMs   = 4000  // nor one with less speech
	voiceJoinMs      = 300   // words this close are one stretch of speech
	voiceStartMs     = 250   // how near a line's start is to the start of speech
	voiceSameMs      = 1500  // places this near the best are the same place
	voiceStandsOut   = 1.0   // by how much the best place beats every other, in spreads of the curve
	voiceThirdMs     = 700   // each third of the video agrees within this
	voiceNearMs      = 10000 // how far two pieces in a row are slid on their own
	voicePairBetter  = 0.25  // and by how much another place must suit them better
	voiceAsIsBetter  = 0.5   // by how much a piece fits better as it is, so a fix would spoil it
	voiceRateBetter  = 0.02  // what another frame rate must gain, also on one nearly the same
	voiceRateNoBreak = 0.01  // and by how much it must beat a break
	voiceFixMinMs    = 1000  // a shift under this is too small for this way to fix
	voiceInStepMs    = 500   // under this the subtitle is in step
	voiceOtherPieces = 4     // pieces of the other track heard before a fix
	voiceOtherMs     = 6000  // how far those are slid
	voiceFitsAsIs    = 0.5   // what one of those must fit as it is to speak against the fix; by chance it was up to 0.44
)

// Why a place isn't sure.
const (
	voiceTooLittle = "too little speech was heard"
	voiceNoPlace   = "no place stands out"
	voiceFarOff    = "no place within a minute stands out"
	voiceTwoRates  = "two frame rates fit it equally well"
	voiceParts     = "parts of it are off by different amounts, or it belongs to another version"
	voiceSpoils    = "a part of it is right as it is"
)

// span is from and to, in ms.
type span [2]float64

// voicePiece is one piece of the video and when somebody speaks in it.
type voicePiece struct {
	base, ms int64
	said     []span // from the piece's start, in order and apart
}

// voicePlace is where a subtitle belongs by the voice: at t*from/to + ms.
type voicePlace struct {
	sure     bool
	why      string // when it isn't
	ms       int64
	from, to float64 // 0 without a frame-rate change
	k        float64
	bases    []int64 // the pieces that counted
}

func (p voicePlace) fix() SyncFix { return SyncFix{OffsetMS: p.ms, FromFPS: p.from, ToFPS: p.to} }

// placeByVoice places cues by the voice in wins.
func placeByVoice(cues []Cue, wins []WindowText) voicePlace {
	return placeLines(voiceLines(cues), voicePieces(wins))
}

// voiceLines are the cues that say something, notes left out.
func voiceLines(cues []Cue) (out []span) {
	for _, c := range cues {
		if len(tokenList(c.Text)) > 0 {
			out = append(out, span{float64(c.StartMs), float64(c.EndMs)})
		}
	}
	return out
}

// voicePieces is when somebody speaks in each piece heard: at its words, or
// at its phrases where no word has a time (see segAt). Phrases Whisper marked
// as likely not speech count too, as they did in the study.
func voicePieces(wins []WindowText) (out []voicePiece) {
	for _, w := range wins {
		if w.Err != nil {
			continue
		}
		var at []span
		for _, s := range w.Tr.Segments {
			timed := len(at)
			for _, x := range s.Words {
				if x.End > 0 {
					at = append(at, span{x.Start * 1000, max(x.End, x.Start+0.05) * 1000})
				}
			}
			if len(at) == timed && len(tokenList(s.Text)) > 0 {
				at = append(at, span{s.Start * 1000, s.End * 1000})
			}
		}
		slices.SortFunc(at, func(a, b span) int { return cmp.Compare(a[0], b[0]) })
		p := voicePiece{base: w.BaseMs, ms: windowSpanMs(w)}
		for _, x := range at {
			if n := len(p.said); n > 0 && x[0]-p.said[n-1][1] < voiceJoinMs {
				p.said[n-1][1] = max(p.said[n-1][1], x[1])
			} else {
				p.said = append(p.said, x)
			}
		}
		out = append(out, p)
	}
	return out
}

func placeLines(lines []span, heard []voicePiece) voicePlace {
	coarse, fine := newVoice(heard, voiceStepMs), newVoice(heard, voiceFineMs)
	if len(coarse.pieces) < voiceMinPieces || len(lines) == 0 {
		return voicePlace{why: voiceTooLittle}
	}
	p := voicePlace{k: 1}
	best := coarse.slide(lines, 1, -voiceRangeMs, voiceRangeMs)
	at, top := best.best(best.all())
	tried := map[float64]float64{1: top}  // the fit by k
	for _, from := range []int{2, 1, 0} { // 25, 24 and 23.976
		for _, to := range []int{2, 1, 0} {
			if from == to {
				continue
			}
			k := fpsRates[from].exact / fpsRates[to].exact
			c := coarse.slide(lines, k, -voiceRangeMs, voiceRangeMs)
			i, v := c.best(c.all())
			if tried[k] = v; v > top+voiceRateBetter {
				best, at, top = c, i, v
				p.k, p.from, p.to = k, fpsRates[from].label, fpsRates[to].label
			}
		}
	}
	for _, x := range coarse.pieces {
		p.bases = append(p.bases, x.base)
	}
	near := best.ms(at)
	c := fine.slide(lines, p.k, near-400, near+400)
	i, _ := c.best(c.all())
	p.ms = c.ms(i)

	n := len(coarse.pieces)
	switch {
	case abs64(p.ms) > voiceRangeMs-voiceEdgeMs:
		p.why = voiceFarOff
		return p
	case best.standsOut(best.all(), at) < voiceStandsOut:
		p.why = voiceNoPlace
		return p
	}
	for _, third := range [][2]int{{0, n / 3}, {n / 3, n - n/3}, {n - n/3, n}} {
		j, _ := best.best(best.sum(third[0], third[1]))
		if abs64(best.ms(j)-p.ms) > voiceThirdMs {
			p.why = voiceParts
			return p
		}
	}
	if p.from != 0 {
		// 23.976 and 24 are 1.3 s apart after 22 minutes. In the study the
		// right one of the two was better by 0.048 and more.
		for k, v := range tried {
			if k != p.k && math.Abs(k/p.k-1) < 0.002 && top-v <= voiceRateBetter {
				p.why = voiceTwoRates
				return p
			}
		}
	}
	if p.from != 0 && top-coarse.brokenFit(lines, p) <= voiceRateNoBreak {
		p.why = voiceParts
		return p
	}
	near = int64(math.RoundToEven(float64(p.ms)/voiceStepMs)) * voiceStepMs
	around := coarse.slide(lines, p.k, near-voiceNearMs, near+voiceNearMs)
	for i := range n - 1 {
		if around.betterApart(around.sum(i, i+2)) >= voicePairBetter {
			p.why = voiceParts
			return p
		}
	}
	if p.from == 0 && abs64(p.ms) < voiceFixMinMs {
		p.sure = true
		return p
	}
	if coarse.spoils(lines, p.k, near, around, 0) {
		p.why = voiceSpoils
		return p
	}
	p.sure = true
	return p
}

// spoils says whether a piece fits better as it is than at k and ms. around
// is how it fits near there. One that fits no better than least as it is says
// nothing.
func (v voice) spoils(lines []span, k float64, ms int64, around slid, least float64) bool {
	asIs := v.slide(lines, 1, -voiceThirdMs, voiceThirdMs)
	then := v.slide(lines, k, ms-voiceThirdMs, ms+voiceThirdMs)
	for i := range v.pieces {
		_, now := asIs.best(asIs.sum(i, i+1))
		_, after := then.best(then.sum(i, i+1))
		if _, sd := spread(around.sum(i, i+1)); now > least && (now-after)/sd >= voiceAsIsBetter {
			return true
		}
	}
	return false
}

// unheardPart says whether wins without an answer leave a part of the video
// nobody can vouch for, as lostPart does for the words: before the first
// piece that counted, after the last, or two or more between such pieces.
func (p voicePlace) unheardPart(wins []WindowText) bool {
	lost, counted := 0, false
	for i, w := range wins {
		if slices.Contains(p.bases, w.BaseMs) {
			if lost > 1 || lost == 1 && !counted {
				return true
			}
			lost, counted = 0, true
		} else if n, _ := unheardWindows(wins[i : i+1]); n > 0 {
			lost++
		}
	}
	return lost > 0
}

// wordsElsewhere says whether lines whose words match, timed as they are in
// anchors, are left away from their speech by p: those of one piece, or all of
// them together, as most pieces have too few alone. They count when they agree
// on a place, by the subtitle's own frame rate or by p's. A line up late is
// worse than one up early: early ones are away from a second on, late ones from
// 0.7 s on, and a shift that makes lines later may leave them no later than
// they are early now.
func (p voicePlace) wordsElsewhere(anchors []anchor) bool {
	late := float64(voiceThirdMs)
	if p.from == 0 && p.ms > 0 {
		late = min(late, float64(p.ms)/2)
	}
	moved := slices.Clone(anchors)
	for i, a := range moved {
		moved[i].d = p.k*a.d + (1-p.k)*a.at - float64(p.ms)
	}
	for _, timed := range [][]anchor{anchors, moved} {
		for _, together := range []bool{false, true} {
			lines := slices.Clone(timed)
			for i := range lines {
				if together {
					lines[i].window = 0
				}
			}
			for w, c := range clearWindows(lines) {
				var off []float64
				for i, a := range lines {
					if a.window == w && math.Abs(a.d-c.d) <= fitInlierTolMs {
						off = append(off, moved[i].d)
					}
				}
				if m := median(off); m >= voiceFixMinMs || m < -late {
					return true
				}
			}
		}
	}
	return false
}

// voiceAgrees says whether the few pieces heard of another track put the
// subtitle at the same place. All of them must have a voice, and none may
// clearly fit better as it is.
func voiceAgrees(cues []Cue, wins []WindowText, p voicePlace) bool {
	v := newVoice(voicePieces(wins), voiceStepMs)
	if len(v.pieces) < voiceOtherPieces {
		return false
	}
	near := int64(math.RoundToEven(float64(p.ms)/voiceStepMs)) * voiceStepMs
	lines := voiceLines(cues)
	c := v.slide(lines, p.k, near-voiceOtherMs, near+voiceOtherMs)
	i, _ := c.best(c.all())
	return abs64(c.ms(i)-near) <= voiceThirdMs && !v.spoils(lines, p.k, near, c, voiceFitsAsIs)
}

// voice is the pieces as bits, one for each step of time: where somebody
// speaks, and where speech starts.
type voice struct {
	step   int64
	pieces []voiceBits
}

type voiceBits struct {
	base           int64
	n              int // steps
	said, starts   bitset
	nSaid, nStarts float64
}

func newVoice(heard []voicePiece, step int64) voice {
	v := voice{step: step}
	for _, p := range heard {
		said := 0.0
		for _, x := range p.said {
			said += x[1] - x[0]
		}
		if p.ms < voiceMinPieceMs || said < voiceMinSaidMs {
			continue
		}
		b := voiceBits{base: p.base, n: int(p.ms / step)}
		b.said, b.starts = newBits(b.n), newBits(b.n)
		for _, x := range p.said {
			b.said.mark(x, step)
			b.starts.mark(span{x[0] - voiceStartMs, x[0] + voiceStartMs}, step)
		}
		_, b.nSaid = b.said.under(0, b.said, b.n)
		_, b.nStarts = b.starts.under(0, b.starts, b.n) // without what a start at the end marks past it
		v.pieces = append(v.pieces, b)
	}
	return v
}

// slid is how well the lines fit each piece at each shift, from first*step on.
type slid struct {
	step, first int64
	shifts      int
	pieces      []slidPiece
}

// slidPiece has, for each shift, how much more the lines are up during the
// speech than by chance and how much more they start with it, and what is
// needed to put several pieces together as one correlation.
type slidPiece struct {
	said, starts float64
	at           [][4]float64
}

// slide moves lines, at k times their own time, over the pieces by every
// shift from lo to hi. Lines too late to reach the last piece are left out, so
// a broken time doesn't make the rows long.
func (v voice) slide(lines []span, k float64, lo, hi int64) slid {
	s := slid{step: v.step, first: floorDiv(lo, v.step)}
	s.shifts = int(floorDiv(hi, v.step)-s.first) + 1
	end := int64(0)
	for _, p := range v.pieces {
		end = max(end, p.base+int64(p.n)*v.step)
	}
	n := int((end-min(lo, 0)+voiceRoomMs)/v.step) + 1
	up, on := newBits(n), newBits(n)
	for _, l := range lines {
		a, b := k*l[0]+voiceRoomMs, k*l[1]+voiceRoomMs
		up.mark(span{a, b}, v.step)
		on.mark(span{a, a + float64(v.step)}, v.step)
	}
	for _, p := range v.pieces {
		n := float64(p.n)
		said, starts := p.nSaid, p.nStarts
		r := slidPiece{said: said * (n - said) / n, starts: starts * (n - starts) / n, at: make([][4]float64, s.shifts)}
		zero := int((p.base + voiceRoomMs) / v.step)
		for i := range r.at {
			from := zero - int(s.first) - i
			x, both := up.under(from, p.said, p.n)
			y, begin := on.under(from, p.starts, p.n)
			r.at[i] = [4]float64{both - x*said/n, x * (n - x) / n, begin - y*starts/n, y * (n - y) / n}
		}
		s.pieces = append(s.pieces, r)
	}
	return s
}

func (s slid) ms(i int) int64 { return (s.first + int64(i)) * s.step }

func (s slid) all() []float64 { return s.sum(0, len(s.pieces)) }

// sum is the fit at each shift of the pieces from up to to, together: the
// correlation of lines and speech, plus that of their starts.
func (s slid) sum(from, to int) []float64 {
	said, starts := 0.0, 0.0
	for _, p := range s.pieces[from:to] {
		said, starts = said+p.said, starts+p.starts
	}
	out := make([]float64, s.shifts)
	for i := range out {
		var a [4]float64
		for _, p := range s.pieces[from:to] {
			for j, x := range p.at[i] {
				a[j] += x
			}
		}
		out[i] = together(a, said, starts)
	}
	return out
}

func together(a [4]float64, said, starts float64) (fit float64) {
	if a[1] > 0 {
		fit += a[0] / math.Sqrt(said*a[1]+1e-9)
	}
	if a[3] > 0 {
		fit += a[2] / math.Sqrt(starts*a[3]+1e-9)
	}
	return fit
}

// brokenFit is the best fit of lines at their own frame rate, with a break
// between two of the pieces, near where p puts them. In 45 minutes 23.976 and
// 24 frames a second drift apart by less than 3 s, so a break of a second or
// two looks much like it.
func (v voice) brokenFit(lines []span, p voicePlace) (top float64) {
	n := len(v.pieces)
	mid := float64(v.pieces[n/2].base)
	near := int64(math.RoundToEven((mid-(mid-float64(p.ms))/p.k)/voiceStepMs)) * voiceStepMs
	s := v.slide(lines, 1, near-voiceNearMs, near+voiceNearMs)
	for cut := 1; cut < n; cut++ {
		before, _ := s.best(s.sum(0, cut))
		after, _ := s.best(s.sum(cut, n))
		var a [4]float64
		said, starts := 0.0, 0.0
		for i, q := range s.pieces {
			at := before
			if i >= cut {
				at = after
			}
			for j, x := range q.at[at] {
				a[j] += x
			}
			said, starts = said+q.said, starts+q.starts
		}
		if fit := together(a, said, starts); cut == 1 || fit > top {
			top = fit
		}
	}
	return top
}

func (s slid) best(fit []float64) (at int, top float64) {
	for i, x := range fit {
		if i == 0 || x > top {
			at, top = i, x
		}
	}
	return at, top
}

// standsOut is by how many spreads the fit at at beats every place that isn't
// the same.
func (s slid) standsOut(fit []float64, at int) float64 {
	same := int(voiceSameMs / s.step)
	rest := append(slices.Clone(fit[:max(0, at-same)]), fit[min(len(fit), at+same+1):]...)
	_, sd := spread(rest)
	return (fit[at] - slices.Max(rest)) / sd
}

// betterApart is by how many spreads the best place more than voiceThirdMs
// from the middle beats those near it.
func (s slid) betterApart(fit []float64) float64 {
	mid, near := len(fit)/2, int(voiceThirdMs/s.step)
	_, in := s.best(fit[mid-near : mid+near+1])
	out := max(slices.Max(fit[:mid-near]), slices.Max(fit[mid+near+1:]))
	_, sd := spread(fit)
	return (out - in) / sd
}

func spread(xs []float64) (mean, sd float64) {
	for _, x := range xs {
		mean += x / float64(len(xs))
	}
	for _, x := range xs {
		sd += (x - mean) * (x - mean) / float64(len(xs))
	}
	return mean, math.Sqrt(sd) + 1e-9
}

func floorDiv(a, b int64) int64 { return int64(math.Floor(float64(a) / float64(b))) }

// bitset is a row of bits.
type bitset []uint64

func newBits(n int) bitset { return make(bitset, (n+63)/64) }

// mark sets the steps x touches, at least one.
func (b bitset) mark(x span, step int64) {
	from := int(math.Floor(x[0] / float64(step)))
	to := max(from+1, int(math.Ceil(x[1]/float64(step))))
	for i := max(from, 0); i < min(to, 64*len(b)); i++ {
		b[i/64] |= 1 << (i % 64)
	}
}

// under counts the bits set from from on, n of them, and those of them set
// in with too. Bits outside b count as not set.
func (b bitset) under(from int, with bitset, n int) (all, both float64) {
	word := func(i int) uint64 {
		if i < 0 || i >= len(b) {
			return 0
		}
		return b[i]
	}
	q, r := from>>6, uint(from&63)
	na, nb := 0, 0
	for i := range with {
		x := word(q+i) >> r
		if r > 0 {
			x |= word(q+i+1) << (64 - r)
		}
		if left := n - 64*i; left < 64 {
			x &= 1<<left - 1
		}
		na += bits.OnesCount64(x)
		nb += bits.OnesCount64(x & with[i])
	}
	return float64(na), float64(nb)
}
