package plugin

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"whisper-subtitles/internal/media"
)

// The integrity check: does a saved subtitle plainly not fit the speech? It
// reads the windows a sync check hears anyway (no extra uploads) and is
// measured on 10 real subtitles in both timings: no flag on 100 good or
// borderline cases (as is, shifted, another frame rate, two breaks, one
// line in three), and every forced-like, other-language, other-film and
// half-length subtitle flagged.
const (
	// A speech window is one heard in the subtitle's language (as fit
	// counts it) with at least this many words.
	integMinHeard = 20
	// Fewer speech windows than this: too little speech to judge.
	integMinSpeech = 4
	// The subtitle's words within a speech window (±integMarginMs of what
	// was heard) cover it when they are at least this share of the words
	// heard there. Good subtitles held 0.95 to 1.34 overall.
	integCoverShare = 0.20
	integMarginMs   = 3000
	// Ends early: this many uncovered speech windows after the last line,
	// or one that heard at least integTailHeard words, with none there that
	// heard no speech: that is how a song in long credits looks.
	integTailWindows = 2
	integTailHeard   = 60
	// Too sparse: the subtitle's words are under this share of the words
	// heard over all speech windows (one line in 25 read 0.04 to 0.07; one
	// line in 3, which is not flagged, 0.30 to 0.46).
	integSparse = 0.25
	// Doesn't match the speech: with at least integMinCovered covered
	// windows, under this share of their segments anchor to a line (fit's
	// own matching), and too few windows agree on any shift, none at all
	// included: another video's text is not heard in sync. Good subtitles
	// matched 0.40 to 0.82; another film's or language's text 0.00 to 0.01.
	integMinCovered = 3
	integMatch      = 0.10
)

// What an integrity check can say.
const (
	integEndsEarly = "ends early"
	integSparseTxt = "too sparse"
	integNoMatch   = "doesn't match the speech"
)

// integrity is what the check found. Flags is empty for a subtitle that
// fits, or when there was too little speech to judge (Judged false).
type integrity struct {
	Judged                         bool
	Flags                          []string
	Speech, Uncovered, Tail, Heard int
	Density, Match                 float64
	LastLineMs                     int64
	// OtherVersion is why a subtitle that doesn't match the speech isn't
	// judged for it (otherVersion).
	OtherVersion string
	// tail are the words of each window heard after the last line, and
	// tailQuiet is set when another one there heard no speech.
	tail      map[int]int
	tailQuiet bool
	// byVoice: only when somebody speaks could be compared (voiceAlone).
	byVoice bool
	// fit is the fit it read the subtitle with, for the report.
	fit FitResult
}

func (ig integrity) has(flag string) bool {
	for _, f := range ig.Flags {
		if f == flag {
			return true
		}
	}
	return false
}

// String says why, with the numbers, for the log and the status page.
func (ig integrity) String() string {
	var why []string
	for _, f := range ig.Flags {
		switch f {
		case integEndsEarly:
			why = append(why, fmt.Sprintf("it ends early: no lines after %s, and %d of the %d windows with speech were heard after that",
				srtStamp(ig.LastLineMs), ig.Tail, ig.Speech))
		case integSparseTxt:
			why = append(why, fmt.Sprintf("it is too sparse: its lines hold %.0f%% as many words as were heard in %d windows with speech",
				100*ig.Density, ig.Speech))
		case integNoMatch:
			why = append(why, fmt.Sprintf("it doesn't match the speech: %.0f%% of the segments heard in %d windows match one of its lines (wrong language, film or episode)",
				100*ig.Match, ig.Speech-ig.Uncovered))
		}
	}
	return "doesn't fit the speech: " + strings.Join(why, "; ")
}

// without is ig with flag taken out.
func (ig integrity) without(flag string) integrity {
	var fs []string
	for _, f := range ig.Flags {
		if f != flag {
			fs = append(fs, f)
		}
	}
	ig.Flags = fs
	return ig
}

// fitReading is where fit puts a subtitle time in the video, one reading
// per part when the fit found parts at different shifts (another cut), and
// whether agreeing windows back it; unbacked, a time is read as it is.
func fitReading(fit FitResult) (reads []func(ms int64) int64, backed bool) {
	if fit.LangWindows < fitMinLangWindows || fit.TooFew {
		return []func(int64) int64{func(ms int64) int64 { return ms }}, false
	}
	offs := []int64{fit.OffsetMs}
	if len(fit.Segments) > 1 {
		offs = offs[:0]
		for _, g := range fit.Segments {
			offs = append(offs, g.OffsetMs)
		}
	}
	for _, off := range offs {
		reads = append(reads, func(ms int64) int64 { return fit.scale(ms) + off })
	}
	return reads, true
}

// integMatches counts, for each counting window, its segments that anchor to
// a line anywhere in the subtitle, as anchorsFor would with no search limit
// and phrase timing. Lines are found through the tokens they share with the
// segment: a line sharing none has no overlap, so it can be neither the
// match nor change whether one is clear of the runner-up. That keeps a
// whole-subtitle search fast on subtitles of any length.
func integMatches(cues []Cue, wins []WindowText, counts []bool) []int {
	cands := candidates(cues)
	index := map[string][]int{}
	for i, c := range cands {
		for t := range c.toks {
			index[t] = append(index[t], i)
		}
	}
	perWin := make([]int, len(wins))
	shared := map[int]int{}
	for wi, w := range wins {
		if !counts[wi] {
			continue
		}
		for _, s := range w.Tr.Segments {
			st := tokens(s.Text)
			if len(st) < fitMinTokens {
				continue
			}
			clear(shared)
			for t := range st {
				for _, i := range index[t] {
					shared[i]++
				}
			}
			idx := make([]int, 0, len(shared))
			for i := range shared {
				idx = append(idx, i)
			}
			sort.Ints(idx) // in start order, as anchorsFor goes through them
			best, second := -1.0, -1.0
			var bestC cueCand
			var bestShared int
			for _, i := range idx {
				sh := shared[i]
				j := float64(sh) / float64(len(st)+len(cands[i].toks)-sh)
				switch {
				case j > best:
					if best >= 0 && startApart(cands[i], bestC) {
						second = max(second, best)
					}
					best, bestC, bestShared = j, cands[i], sh
				case startApart(cands[i], bestC) && j > second:
					second = j
				}
			}
			if best < fitMinJaccard || bestShared < fitMinTokens || best-max(second, 0) < fitMinMargin {
				continue
			}
			perWin[wi]++
		}
	}
	return perWin
}

// checkIntegrity reads the subtitle as fit reads it (its shift and frame
// rate applied, so a subtitle that only needs a sync looks normal) against
// what each speech window heard. fit fills in a shift and frame rate even
// when it refuses them; they are used only when enough windows agreed on
// them (not TooFew), and otherwise the subtitle is read as it is and not
// judged for ending early, since a frame rate it needs but fit couldn't
// confirm moves its last lines by minutes.
func checkIntegrity(cues []Cue, subLang string, wins []WindowText) integrity {
	return integrityAs(cues, subLang, wins, fitSubtitle(cues, subLang, wins))
}

// integrityAs is checkIntegrity with fit given: the one fitSubtitle finds, or
// an odd speed's (oddspeed.go).
func integrityAs(cues []Cue, subLang string, wins []WindowText, fit FitResult) integrity {
	var ig integrity
	ig.fit = fit
	reads, backed := fitReading(fit)
	want := media.BaseLanguage(subLang)
	counts := make([]bool, len(wins))
	for i, w := range wins {
		counts[i] = w.Err == nil && want != "" && media.BaseLanguage(w.Tr.Language) == want && w.Tr.Probability >= fitLangProbMin
	}
	// The last line as the latest part reads it.
	for _, at := range reads {
		for _, c := range cues {
			ig.LastLineMs = max(ig.LastLineMs, at(c.EndMs))
		}
	}
	// Lines are looked for anywhere in the subtitle, not only within the
	// 10 minutes a sync can shift: one further off still has the right text.
	perWin := integMatches(cues, wins, counts)
	var heard, sub, segs, anchors, tailHeard int
	for i, w := range wins {
		if !counts[i] {
			continue
		}
		var a, b int64
		n, ns, first := 0, 0, true
		for _, s := range w.Tr.Segments {
			k := len(tokenList(s.Text))
			if k == 0 {
				continue
			}
			sa, sb := w.BaseMs+int64(s.Start*1000), w.BaseMs+int64(s.End*1000)
			if first || sa < a {
				a = sa
			}
			if first || sb > b {
				b = sb
			}
			first = false
			n += k
			if len(tokens(s.Text)) >= fitMinTokens {
				ns++
			}
		}
		if n < integMinHeard {
			continue
		}
		ig.Speech++
		// The window as the part that covers it best reads it.
		m := 0
		for _, at := range reads {
			k := 0
			for _, c := range cues {
				if at(c.EndMs) >= a-integMarginMs && at(c.StartMs) <= b+integMarginMs {
					k += len(tokenList(c.Text))
				}
			}
			m = max(m, k)
		}
		heard += n
		sub += m
		if float64(m) >= integCoverShare*float64(n) {
			segs += ns
			anchors += perWin[i]
			continue
		}
		ig.Uncovered++
		if a > ig.LastLineMs {
			ig.Tail++
			tailHeard += n
			if ig.tail == nil {
				ig.tail = map[int]int{}
			}
			ig.tail[i] = n
		}
	}
	ig.Heard = heard
	if heard > 0 {
		ig.Density = float64(sub) / float64(heard)
	}
	if segs > 0 {
		ig.Match = float64(anchors) / float64(segs)
	}
	if ig.Speech < integMinSpeech {
		return ig
	}
	ig.Judged = true
	ig.tailQuiet = slices.ContainsFunc(wins, func(w WindowText) bool {
		n := 0
		for _, s := range w.Tr.Segments {
			n += len(tokenList(s.Text))
		}
		return w.Err == nil && w.BaseMs > ig.LastLineMs && (n < integMinHeard || noSureSpeech(w))
	})
	if backed && (ig.Tail >= integTailWindows || ig.Tail == 1 && tailHeard >= integTailHeard && !ig.tailQuiet) {
		ig.Flags = append(ig.Flags, integEndsEarly)
	}
	if ig.Density < integSparse {
		ig.Flags = append(ig.Flags, integSparseTxt)
	}
	if ig.Speech-ig.Uncovered >= integMinCovered && ig.Match < integMatch && !backed {
		ig.Flags = append(ig.Flags, integNoMatch)
	}
	return ig
}

// fits is checkIntegrity, which makes sure before it says a subtitle ends
// early. Told a language, the server writes down a song in another one as
// words of the one it was told, and they count as speech after the last line.
// So the windows there are asked again without one, the one with the most
// words first, until two stay or all of them do: two more windows at most for
// a subtitle that really ends early. One alone doesn't end it while another is
// left, which may turn out to be music (tailQuiet). A window that gets no
// answer is no proof either way: the next one is asked, but after two of those
// no more, as the question may be what the server fails on. Without two that
// stay the subtitle isn't said to end early then. odd is an odd speed found
// before, or nil.
func (k *checker) fits(ctx context.Context, who string, v video, t media.Track, lang, subLang string, durMs int64, cues []Cue, wins []WindowText, odd *FitResult) (integrity, []WindowText, error) {
	judge := func(wins []WindowText) integrity {
		if odd != nil {
			return integrityAs(cues, subLang, wins, *odd)
		}
		return checkIntegrity(cues, subLang, wins)
	}
	ig, sure, lost := judge(wins), map[int]bool{}, map[int]bool{}
	for lang != "" && ig.has(integEndsEarly) {
		most := -1
		for i, n := range ig.tail {
			if !sure[i] && !lost[i] && (most < 0 || n > ig.tail[most] || n == ig.tail[most] && i < most) {
				most = i
			}
		}
		if len(sure) >= integTailWindows {
			break
		}
		if most < 0 || len(lost) >= integTailWindows {
			if len(lost) > 0 {
				ig = ig.without(integEndsEarly)
			}
			break
		}
		w, err := k.askOpen(ctx, who, v, t, wins[most], durMs)
		if err != nil {
			return ig, wins, err
		}
		if w.Err != nil || withoutWords(w, subLang, ig.fit.Timing == "words") {
			// It stays as it was heard. One without word timings would turn
			// the whole check to phrases.
			lost[most] = true
			continue
		}
		wins = slices.Clone(wins)
		wins[most], sure[most] = w, true
		if ig = judge(wins); ig.tail[most] == 0 {
			delete(sure, most)
		}
	}
	return ig, wins, nil
}
