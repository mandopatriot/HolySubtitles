package plugin

import (
	"fmt"
	"math"
	"slices"
	"sort"

	"whisper-subtitles/internal/media"
)

// A fit score says, out of 100, how well a subtitle sits on the speech the
// plugin heard, after any sync: points are taken off for timing still off,
// lines over a second off, windows that disagree, lines unsure at a break, and
// what the integrity check found. HolyArrs's own score is a release match,
// which predicts the timing; this one measures it. How sure it is shows
// beside it and is never folded in: a film with little speech is not a bad
// subtitle, only one that can't be judged.
//
// The weights were tuned on the 42 titles of the word-timing evaluation
// (1,840 checks); docs/HOW-IT-WORKS.md#fit-score has the results.
// scoreVersion goes up whenever they change, so saved scores are worked
// out again.
const (
	// 2: unspacedLangs left alone (rescore). 3: no score from one or two
	// windows (scoreSomeMeasured). 4: false matches left out (falseMatch).
	// 5: no score for one that may follow the original (rescore).
	// 6: unspacedLangs with tags or a translation left alone too (rescore).
	// 7: no score by false matches alone, those that agree too (scoreSync).
	scoreVersion = 7
	// Sureness: windows heard in the language, and windows where lines
	// matched. Under scoreSomeWindows heard there is no score. Windows
	// that disagree lower the score, not the sureness: a subtitle for
	// another frame rate disagrees with itself, and that is sure.
	scoreSureWindows  = 8
	scoreSureMeasured = 6
	scoreSomeWindows  = 4
	// Under scoreSomeMeasured windows where lines matched there is no score
	// either: another episode that shares only a song matches it in one or
	// two. Right subtitles of the evaluation matched in 8 or more, but for a
	// film with next to no dialogue (5 lines in two). As many of them hold
	// fitMinAnchors lines: a few Japanese and Thai subtitles matched in five
	// windows by one or two lines each, some at one shift by chance.
	scoreSomeMeasured = 3
	// Windows that must agree for the timing to read as one shift.
	scoreAgreeShare = 0.75
	// Phrase starts were off by up to 0.5 s on their own: with phrase
	// timings a window's first 0.3 s off counts for nothing.
	scorePhraseNoiseMs = 300
	// Lines more than a second off: points per percent of lines, past a
	// share good subtitles reach anyway (lines a person timed to the
	// picture, not the speech). With word timings only.
	scoreLinesFree = 10
	scoreLinesPer  = 0.5
	scoreLinesMax  = 20
	// Windows that disagree with the rest, for their whole share.
	scoreWindowsMax = 20
	// Lines unsure at the worst break, each.
	scoreBreaksMax = 10
	// The integrity check: stops early or holds far too few lines.
	scoreFitFlag      = 40
	scoreUncovered    = 5 // each stretch of speech with no line, before the end
	scoreUncoveredMax = 20
	// In sync but for a part: at most this. That lists it (refreshBelow),
	// and turns nothing down (refreshActBelow), since most of it is right.
	scorePartOffMost = 60
	// Written from the audio: per hour of video, each kind at most
	// scoreReadMax. Short videos count as half an hour.
	scoreLowercase   = 2.0
	scoreRunOn       = 1.0
	scoreStretched   = 2.0
	scoreReadMax     = 15
	scoreDropout     = 2 // each 30 s with dialogue missing, with a reference, per hour
	scoreDropoutsMax = 20
	scoreMinChunks   = 4
)

// scoreTiming is the points off for a window still off by ms after the
// fix: none up to 0.15 s, then straight lines between these.
var scoreTiming = [][2]float64{{150, 0}, {300, 10}, {1000, 40}, {2000, 60}}

// fitScore is a subtitle's score with how sure it is and why it's low.
type fitScore struct {
	Score int `json:"score"`
	// Sure is "high", "medium" or "none" (no score: too little speech, or
	// the check stopped before it heard any).
	Sure    string      `json:"sure"`
	Why     string      `json:"why,omitempty"` // the part that took off most, or why there is none
	Parts   []scorePart `json:"parts,omitempty"`
	Version int         `json:"version"`
}

type scorePart struct {
	Part   string  `json:"part"`
	Points float64 `json:"points"` // to one decimal
	Why    string  `json:"why"`
	raw    float64 // the points as worked out, for the total
}

func part(name string, points float64, why string) scorePart {
	return scorePart{Part: name, Points: math.Round(points*10) / 10, Why: why, raw: points}
}

func timingPoints(ms float64) float64 {
	ms = math.Abs(ms)
	t := scoreTiming
	if ms <= t[0][0] {
		return 0
	}
	for i := 1; i < len(t); i++ {
		if ms <= t[i][0] {
			return t[i-1][1] + (ms-t[i-1][0])/(t[i][0]-t[i-1][0])*(t[i][1]-t[i-1][1])
		}
	}
	return t[len(t)-1][1]
}

// windowOff is how far a window counts as off. With word timings a window
// early by up to fitPreRollMs counts as early as fitMinShiftWordsMs, as the
// sync leaves those alone: people's subtitles often start before the
// speech.
func windowOff(ms int64, words bool) float64 {
	if !words {
		return float64(max(abs64(ms)-scorePhraseNoiseMs, 0))
	}
	if ms > fitMinShiftWordsMs {
		return float64(fitMinShiftWordsMs + max(ms-fitPreRollMs, 0))
	}
	return float64(ms)
}

func noScore(why string) *fitScore {
	return &fitScore{Sure: "none", Why: why, Version: scoreVersion}
}

// total adds up the parts and names the biggest.
func (s *fitScore) total() *fitScore {
	off := 0.0
	var top scorePart
	for _, p := range s.Parts {
		off += p.raw
		if p.raw > top.raw {
			top = p
		}
	}
	s.Score = int(math.Round(math.Max(0, math.Min(100, 100-off))))
	if top.raw >= 1 {
		s.Why = top.Why
	}
	return s
}

// rescore scores a report saved under other weights. Versions before 6 (up to
// 2.1.5) also judged good subtitles in unspacedLangs by whole phrases, the
// later ones only those with tags on each line or a translation under it, and
// scored them 0: those get no score until they are checked again. So does one
// that matched little of the speech before version 5 (up to 2.1.5): it may be
// a right one that follows the original, or was held against a commentary, and
// the report doesn't say. A score kept for it would have it turned down.
func rescore(rep *syncReport) *fitScore {
	old := rep.Score == nil || rep.Score.Version < 6
	if old && rep.Fit != nil && slices.Contains(rep.Fit.Flags, integNoMatch) && unspacedLangs[media.BaseLanguage(rep.Language)] {
		return noScore("written without spaces between words, so its lines couldn't be matched to the speech")
	}
	if (rep.Score == nil || rep.Score.Version < 5) && rep.Fit != nil && rep.Fit.Judged && rep.Fit.OtherVersion == "" && rep.Fit.Match < dubLowMatch {
		return noScore(fmt.Sprintf("only %.0f%% of the speech heard matched it. An earlier version of the plugin found that, and it could be wrong about one that follows the original. Check it again for a score", 100*rep.Fit.Match))
	}
	return scoreSync(rep)
}

// falseMatch says whether a window's lines are too few to say how far off it
// is: fewer than sync counts, and at another shift than the other windows, as
// when something said twice in a film is matched to the other place.
func falseMatch(w reportWindow) bool {
	return w.Anchors > 0 && w.Anchors < fitMinAnchors && !w.Agrees
}

// scoreSync scores a sync report.
func scoreSync(rep *syncReport) *fitScore {
	var measured []reportWindow
	lang := 0
	for _, w := range rep.Windows {
		if w.State == "measured" && !falseMatch(w) {
			measured = append(measured, w)
		}
		if w.State == "measured" || w.State == "no match" {
			lang++
		}
	}
	if rep.Confidence != nil {
		lang = max(lang, rep.Confidence.LangWindows)
	}
	fit := rep.Fit
	if fit != nil && fit.Judged && slices.Contains(fit.Flags, integNoMatch) {
		s := &fitScore{Sure: "medium", Why: "doesn't match the speech", Version: scoreVersion,
			Parts: []scorePart{part("fit", 100, "doesn't match the speech")}}
		if fit.Speech >= scoreSureWindows {
			s.Sure = "high"
		}
		return s
	}
	if fit != nil && fit.OtherVersion != "" {
		return noScore(fit.OtherVersion)
	}
	if rep.Forced {
		return noScore("a forced subtitle holds only some lines on purpose")
	}
	if lang < scoreSomeWindows || len(measured) == 0 {
		return noScore("too little speech heard to judge")
	}
	sound := 0
	for _, w := range measured {
		if w.Anchors == 0 || w.Anchors >= fitMinAnchors { // 0: not noted
			sound++
		}
	}
	if sound < scoreSomeMeasured {
		return noScore("too few of its lines were heard to judge")
	}
	s := &fitScore{Sure: "medium", Version: scoreVersion}
	words := rep.Timing == "words"
	// Timing: the mean of each window's points, so a part of the video far
	// off counts for its share.
	pts, worst := 0.0, measured[0]
	var errs []float64
	agree := 0
	for _, w := range measured {
		pts += timingPoints(windowOff(w.ErrMs, words))
		errs = append(errs, float64(w.ErrMs))
		if abs64(w.ErrMs) > abs64(worst.ErrMs) {
			worst = w
		}
		if w.Agrees {
			agree++
		}
	}
	pts /= float64(len(measured))
	mid := int64(math.Round(median(errs)))
	why := fmt.Sprintf("still %s off at %s", secsWord(worst.ErrMs), clockWord(worst.StartMs))
	// One shift off reads as one; parts off by different amounts name the
	// furthest.
	if float64(agree) >= scoreAgreeShare*float64(len(measured)) && math.Abs(windowOff(mid, words)) > fitMinShiftWordsMs {
		why = "about " + secsWord(mid) + earlyLate(mid)
	}
	s.Parts = append(s.Parts, part("timing", pts, why))
	if words && rep.LinesMeasured > 0 {
		share := 100 * float64(rep.LinesMeasured-rep.LinesIn1000) / float64(rep.LinesMeasured)
		p := math.Min(scoreLinesMax, scoreLinesPer*math.Max(0, share-scoreLinesFree))
		s.Parts = append(s.Parts, part("lines", p, fmt.Sprintf("%.0f%% of lines start over a second early or late", share)))
	}
	if n := len(measured) - agree; n > 0 {
		s.Parts = append(s.Parts, part("windows", scoreWindowsMax*float64(n)/float64(len(measured)),
			fmt.Sprintf("%d of %d windows disagree with the rest", n, len(measured))))
	}
	if rep.Unconfirmed > 0 {
		s.Parts = append(s.Parts, part("breaks", float64(min(rep.Unconfirmed, scoreBreaksMax)),
			count(rep.Unconfirmed, "line", "lines")+" unsure at a break"))
	}
	if fit != nil && fit.Judged {
		for _, f := range fit.Flags {
			if f == integEndsEarly || f == integSparseTxt {
				s.Parts = append(s.Parts, part("fit", scoreFitFlag, f))
			}
		}
		if n := fit.Uncovered - fit.Tail; n > 0 {
			s.Parts = append(s.Parts, part("fit", float64(min(scoreUncovered*n, scoreUncoveredMax)),
				count(n, "stretch", "stretches")+" of speech with no line"))
		}
	}
	if rep.PartOff {
		off := 0.0
		for _, p := range s.Parts {
			off += p.raw
		}
		if off < 100-scorePartOffMost {
			s.Parts = append(s.Parts, part("part", 100-scorePartOffMost-off, "only part of it is in sync"))
		}
	}
	// Places with one or two matched lines alone can agree by chance, and outvote
	// the sound ones.
	if lang >= scoreSureWindows && sound >= scoreSureMeasured {
		s.Sure = "high"
	}
	return s.total()
}

// scoreWrite scores a subtitle written from the audio: its timing is the
// speech's own, so only what a reader trips over counts.
func scoreWrite(rep *writeReport) *fitScore {
	if len(rep.Chunks) < scoreMinChunks {
		return noScore("too short to judge")
	}
	hours := math.Max(float64(rep.DurationMs), 1_800_000) / 3_600_000
	s := &fitScore{Sure: "high", Version: scoreVersion}
	for _, k := range []struct {
		kind, words string
		per         float64
	}{{"lowercase", "stream", scoreLowercase}, {"run-on", "line", scoreRunOn}, {"stretched", "word", scoreStretched}} {
		if n := rep.Counts[k.kind]; n > 0 {
			s.Parts = append(s.Parts, part(k.kind, math.Min(scoreReadMax, k.per*float64(n)/hours), count(n, k.words, k.words+"s")+readWhat[k.kind]))
		}
	}
	if rep.Ref != nil && len(rep.Ref.Dropouts) > 0 {
		n := len(rep.Ref.Dropouts)
		s.Parts = append(s.Parts, part("dropouts", math.Min(scoreDropoutsMax, scoreDropout*float64(n)/hours), "dialogue missing in "+count(n, "place", "places")))
	}
	return s.total()
}

// readWhat ends a written report's reason, after the count.
var readWhat = map[string]string{"lowercase": " with no capital or punctuation", "run-on": " run together", "stretched": " held over a silence"}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func secsWord(ms int64) string { return fmt.Sprintf("%.1f s", math.Abs(float64(ms))/1000) }

func earlyLate(ms int64) string {
	if ms > 0 {
		return " early"
	}
	return " late"
}

func clockWord(ms int64) string {
	s := ms / 1000
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// sortParts puts the parts that took off most first, for the report.
func (s *fitScore) sortParts() {
	sort.SliceStable(s.Parts, func(i, j int) bool { return s.Parts[i].Points > s.Parts[j].Points })
}
