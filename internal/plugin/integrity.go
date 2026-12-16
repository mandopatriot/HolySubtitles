package plugin

import (
	"fmt"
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
	// or one that heard at least integTailHeard words.
	integTailWindows = 2
	integTailHeard   = 60
	// Too sparse: the subtitle's words are under this share of the words
	// heard over all speech windows (one line in 25 read 0.04 to 0.07; one
	// line in 3, which is not flagged, 0.30 to 0.46).
	integSparse = 0.25
	// Doesn't match the speech: with at least integMinCovered covered
	// windows, under this share of their segments anchor to a line (fit's
	// own matching), and fit found no shift. Good subtitles matched 0.40 to
	// 0.82; another film's or language's text 0.00 to 0.01.
	integMinCovered = 3
	integMatch      = 0.10
	// integSearchMs is how far from a segment its line is looked for:
	// further than any video runs.
	integSearchMs = 48 * 3_600_000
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
			why = append(why, fmt.Sprintf("it doesn't match the speech: %.0f%% of what was heard in %d windows matches one of its lines (wrong language, film or episode)",
				100*ig.Match, ig.Speech-ig.Uncovered))
		}
	}
	return "doesn't fit the speech: " + strings.Join(why, "; ")
}

// fitReading is where fit puts a subtitle time in the video, and whether
// agreeing windows back it; unbacked, a time is read as it is.
func fitReading(fit FitResult) (at func(ms int64) int64, backed bool) {
	if fit.LangWindows < fitMinLangWindows || fit.TooFew {
		return func(ms int64) int64 { return ms }, false
	}
	return func(ms int64) int64 { return fit.scale(ms) + fit.OffsetMs }, true
}

// checkIntegrity reads the subtitle as fit reads it (its shift and frame
// rate applied, so a subtitle that only needs a sync looks normal) against
// what each speech window heard. fit fills in a shift and frame rate even
// when it refuses them; they are used only when enough windows agreed on
// them (not TooFew), and otherwise the subtitle is read as it is and not
// judged for ending early, since a frame rate it needs but fit couldn't
// confirm moves its last lines by minutes.
func checkIntegrity(cues []Cue, subLang string, wins []WindowText) integrity {
	var ig integrity
	fit := fitSubtitle(cues, subLang, wins)
	at, backed := fitReading(fit)
	want := media.BaseLanguage(subLang)
	counts := make([]bool, len(wins))
	for i, w := range wins {
		counts[i] = w.Err == nil && want != "" && media.BaseLanguage(w.Tr.Language) == want && w.Tr.Probability >= fitLangProbMin
	}
	for _, c := range cues {
		ig.LastLineMs = max(ig.LastLineMs, at(c.EndMs))
	}
	perWin := make([]int, len(wins))
	// Lines are looked for anywhere in the subtitle, not only within the
	// 10 minutes a sync can shift: one further off still has the right text.
	for _, a := range anchorsWithin(candidates(cues), wins, counts, 1, false, integSearchMs) {
		perWin[a.window]++
	}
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
		m := 0
		for _, c := range cues {
			if at(c.EndMs) >= a-integMarginMs && at(c.StartMs) <= b+integMarginMs {
				m += len(tokenList(c.Text))
			}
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
	if backed && (ig.Tail >= integTailWindows || ig.Tail == 1 && tailHeard >= integTailHeard) {
		ig.Flags = append(ig.Flags, integEndsEarly)
	}
	if ig.Density < integSparse {
		ig.Flags = append(ig.Flags, integSparseTxt)
	}
	if ig.Speech-ig.Uncovered >= integMinCovered && ig.Match < integMatch && !fit.Sync {
		ig.Flags = append(ig.Flags, integNoMatch)
	}
	return ig
}
