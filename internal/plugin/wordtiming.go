package plugin

import (
	"context"
	"fmt"
	"math"
)

// wordLeadSec is how early DTW word timings run. Whisper engines that time
// words by lining attention up with the audio (DTW: faster-whisper,
// openai-whisper, OpenVINO's INTEL-WHISPER) put every word about 0.17 s
// before it is spoken: measured at 0.15 to 0.2 s on Faster-Whisper and
// OpenVINO alike, against hand-timed subtitles. Words timed another way
// (WhisperX's wav2vec2 alignment, Parakeet's own timestamps) don't run
// early and are left as they are.
const wordLeadSec = 0.17

// Thresholds for telling DTW words from aligned ones when the server says
// neither (decideWordTiming).
const (
	// gridStepSec is Whisper's timestamp step: DTW word times fall on it.
	gridStepSec = 0.02
	// gridTolSec allows for float rounding of a time on the grid.
	gridTolSec = 0.001
	// gridMinTimes is how many word times (a word's start and end count
	// as two) a check needs before the grid decides; with fewer, words are
	// taken as DTW.
	gridMinTimes = 20
	// asrStepSec is Parakeet's timestamp step. Its word times move in whole
	// steps within a segment from an offset that changes between segments,
	// so the gaps between them are measured, not the times: at least asrStep
	// of the gaps (and asrMinGaps of them) on it means Parakeet. DTW gaps
	// land on it about a quarter of the time, WhisperX's less.
	asrStepSec = 0.08
	asrStep    = 0.9
	asrMinGaps = 20
	// At or above gridDTW of word times on the grid, the words are DTW; at
	// or below gridAlign, aligned; in between, DTW.
	gridDTW   = 0.5
	gridAlign = 0.15
)

// dtwLead is how far DTW words are moved: wordLeadSec, less what the
// server says it already added (word_lead_corrected_sec), never below 0.
func dtwLead(done *float64) float64 {
	if done == nil {
		return wordLeadSec
	}
	return wordLeadSec - min(max(*done, 0), wordLeadSec)
}

// wordTiming is how a check's word times are read: lead seconds are added
// to each, and why says how that was decided, for the log.
type wordTiming struct {
	lead float64
	why  string
	// sure is false when DTW was only assumed (too few word times, or an
	// unclear share): a make keeps looking at later chunks then.
	sure bool
}

// decideWordTiming decides, for all the answers of one check together, how
// their words were timed and so how far to move them:
//
//  1. word_timing, when every answer sends it: "dtw" adds wordLeadSec less
//     what word_lead_corrected_sec says was already added; "mixed" the
//     same, to its dtw segments only (moveWords); "asr" and "align" add
//     nothing. An unknown value is never kept (parseTranscript), so the
//     steps below decide. Answers that send it are left out of the steps
//     below when others don't.
//  2. word_lead_corrected_sec alone means DTW words (only DTW servers send
//     it): wordLeadSec less that. Its corrected times sit off the grid, so
//     this comes before the grid.
//  3. Otherwise the word times say. A word carrying WhisperX's score is
//     aligned. Parakeet's times move in 80 ms steps (asrStepSec), so gaps
//     between them mostly fall on it. DTW times fall on Whisper's 20 ms
//     grid, aligned ones don't. With fewer than gridMinTimes times, or a
//     share between gridAlign and gridDTW, DTW is assumed.
func decideWordTiming(trs []Transcript) wordTiming {
	dtw := func(done *float64, why string) wordTiming {
		return wordTiming{lead: dtwLead(done), why: why, sure: true}
	}
	// An answer naming its own word_timing is moved by that (moveWords), so
	// the decision is for the answers that don't: they are judged on their
	// own. Only when every answer names one does the first name decide,
	// for any later answer without one; there "mixed" counts as DTW, as
	// the server's API reads a missing word_timing.
	var unmarked []Transcript
	var first *string
	for _, tr := range trs {
		if tr.WordTiming == nil || *tr.WordTiming == "" {
			unmarked = append(unmarked, tr)
		} else if first == nil {
			first = tr.WordTiming
		}
	}
	if len(unmarked) > 0 {
		trs = unmarked
	}
	var done *float64
	for _, tr := range trs {
		if tr.LeadDone != nil && done == nil {
			done = tr.LeadDone
		}
	}
	if first != nil && len(unmarked) == 0 {
		switch *first {
		case "dtw":
			return dtw(done, "dtw by the server's word_timing")
		case "mixed":
			return dtw(done, "mixed by the server's word_timing (only its dtw segments move)")
		}
		return wordTiming{why: fmt.Sprintf("%s by the server's word_timing", *first), sure: true}
	}
	if done != nil {
		return dtw(done, fmt.Sprintf("dtw by the server's word_lead_corrected_sec (%.2f s already added)", *done))
	}
	onStep := func(t, step float64) bool { return math.Abs(t/step-math.Round(t/step))*step <= gridTolSec }
	on, n, scored := 0, 0, false
	stepped, gaps := 0, 0
	for _, tr := range trs {
		for _, s := range tr.Segments {
			prev := math.NaN()
			for _, w := range s.Words {
				scored = scored || w.Score != nil
				for _, t := range []float64{w.Start, w.End} {
					n++
					if onStep(t, gridStepSec) {
						on++
					}
					if g := t - prev; g > gridTolSec {
						gaps++
						if onStep(g, asrStepSec) {
							stepped++
						}
					}
					prev = t
				}
			}
		}
	}
	if scored {
		return wordTiming{why: "alignment by WhisperX's word scores", sure: true}
	}
	if gaps >= asrMinGaps && float64(stepped) >= asrStep*float64(gaps) {
		return wordTiming{why: fmt.Sprintf("asr by 80 ms steps (%.0f%% of gaps)", 100*float64(stepped)/float64(gaps)), sure: true}
	}
	if n < gridMinTimes {
		wt := dtw(nil, fmt.Sprintf("dtw by default (%d word times, too few to tell)", n))
		wt.sure = false
		return wt
	}
	share := float64(on) / float64(n)
	switch {
	case share <= gridAlign:
		return wordTiming{why: fmt.Sprintf("alignment by grid %.0f%%", 100*share), sure: true}
	case share >= gridDTW:
		return dtw(nil, fmt.Sprintf("dtw by grid %.0f%%", 100*share))
	}
	wt := dtw(nil, fmt.Sprintf("dtw by default (grid %.0f%%, unclear)", 100*share))
	wt.sure = false
	return wt
}

// moveWords returns tr with its word times moved later; segment times
// never move. An answer that names its own word_timing is moved by that:
// "dtw" by dtwLead, "asr" and "align" not at all, and "mixed" only in the
// segments marked "dtw" (a segment without a mark stays). A server can mix
// within one check (Parakeet hands some language runs to its Whisper
// companion), so each answer goes by its own. An answer without one is
// moved by lead, the check's decision.
func moveWords(tr Transcript, lead float64) Transcript {
	if !tr.Words {
		return tr
	}
	mixed := false
	if tr.WordTiming != nil {
		switch *tr.WordTiming {
		case "dtw":
			lead = dtwLead(tr.LeadDone)
		case "mixed":
			lead, mixed = dtwLead(tr.LeadDone), true
		default:
			lead = 0
		}
	}
	if lead == 0 {
		return tr
	}
	segs := make([]Segment, len(tr.Segments))
	for i, s := range tr.Segments {
		if mixed && s.WordTiming != "dtw" {
			segs[i] = s
			continue
		}
		ws := make([]Word, len(s.Words))
		for j, w := range s.Words {
			w.Start += lead
			w.End += lead
			ws[j] = w
		}
		s.Words = ws
		segs[i] = s
	}
	tr.Segments = segs
	return tr
}

type wordLeadKey struct{}

// withWordLead carries a check's decided word lead to the windows it hears
// later (extra windows, break probes), so they are read the same way.
func withWordLead(ctx context.Context, lead float64) context.Context {
	return context.WithValue(ctx, wordLeadKey{}, lead)
}

func wordLeadFrom(ctx context.Context) (float64, bool) {
	lead, ok := ctx.Value(wordLeadKey{}).(float64)
	return lead, ok
}
