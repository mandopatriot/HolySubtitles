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
// OpenVINO alike, against hand-timed subtitles. That is large-v3; the turbo
// model runs about 0.08 s early, which only the server can tell (dtwLead).
// Parakeet's own timestamps don't run early and are left as they are.
const wordLeadSec = 0.17

// maxLeadLeft is the most a server's word_lead_remaining_sec can mean: no
// model's words run a second early.
const maxLeadLeft = 1.0

// alignLeadSec is how aligned word times are moved: WhisperX's wav2vec2
// alignment puts words late. On 10 subtitles (stock whisper-asr-webservice,
// large-v3) it read a median 0.16 s later than corrected Faster-Whisper,
// 7 of them 0.13 to 0.19 s; Portuguese 0.09 s, Korean and one quiet film
// about 0.3 s. 0.15 s sits a little under the median, so the low end stays
// near zero. Diarized words a server marks word_timing "align" were not
// measured and are assumed to lean the same way.
const alignLeadSec = -0.15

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

// dtwLead is how far DTW words are moved. How early they run depends on the
// model, and a server that sends word_lead_corrected_sec has added its own
// model's lead already (Whisper Pro ASR: 0.17 s for large-v3, 0.08 s for
// turbo), so nothing is left to add. 0 is its correction turned off: those
// words, like ones with no marker, are as early as the model put them. A
// server that also says how early its words still run
// (word_lead_remaining_sec) knows best: exactly that is added, and at 0
// nothing, also for a model whose words aren't early.
func dtwLead(tr Transcript) float64 {
	if tr.LeadLeft != nil {
		return *tr.LeadLeft
	}
	if tr.LeadDone != nil && *tr.LeadDone > 0 {
		return 0
	}
	return wordLeadSec
}

// wordTiming is how a check's word times are read: lead seconds are added
// to each, and why says how that was decided, for the log.
type wordTiming struct {
	lead float64
	why  string
	// perSegment is set for a mixed answer: its segments move by their own
	// marks, as why says, and lead serves only answers without a mark.
	perSegment bool
	// sure is false when DTW was only assumed (too few word times, or an
	// unclear share): a make keeps looking at later chunks then.
	sure bool
}

// decideWordTiming decides, for all the answers of one check together, how
// their words were timed and so how far to move them:
//
//  1. word_timing, when every answer sends it: "dtw" adds what
//     word_lead_remaining_sec says, else wordLeadSec, or nothing when
//     word_lead_corrected_sec says the server added its model's lead
//     (dtwLead); "mixed" the same, to its dtw segments only (moveWords);
//     "align" adds alignLeadSec (moves words earlier); "asr" adds nothing. An unknown
//     value is never kept (parseTranscript), so the steps below decide.
//     Answers that send it are left out of the steps below when others
//     don't.
//  2. word_lead_remaining_sec or word_lead_corrected_sec alone means DTW
//     words (only DTW servers send them), moved by dtwLead. Corrected
//     times sit off the grid, so this comes before the grid.
//  3. Otherwise the word times say. A word carrying WhisperX's score is
//     aligned. Parakeet's times move in 80 ms steps (asrStepSec), so gaps
//     between them mostly fall on it. DTW times fall on Whisper's 20 ms
//     grid, aligned ones don't. With fewer than gridMinTimes times, or a
//     share between gridAlign and gridDTW, DTW is assumed.
func decideWordTiming(trs []Transcript) wordTiming {
	dtw := func(tr Transcript, why string) wordTiming {
		return wordTiming{lead: dtwLead(tr), why: why, sure: true}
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
	var done Transcript // the first answer that says what became of the lead
	for _, tr := range trs {
		if tr.LeadDone != nil || tr.LeadLeft != nil {
			done = tr
			break
		}
	}
	if first != nil && len(unmarked) == 0 {
		switch *first {
		case "dtw":
			return dtw(done, "dtw by the server's word_timing")
		case "mixed":
			wt := dtw(done, fmt.Sprintf("mixed by the server's word_timing: dtw segments moved %+.2f s, align ones %+.2f s, asr ones not at all", dtwLead(done), alignLeadSec))
			wt.perSegment = true
			return wt
		case "align":
			return wordTiming{lead: alignLeadSec, why: "align by the server's word_timing", sure: true}
		}
		return wordTiming{why: fmt.Sprintf("%s by the server's word_timing", *first), sure: true}
	}
	if done.LeadDone == nil && done.LeadLeft != nil {
		return dtw(done, fmt.Sprintf("dtw by the server's word_lead_remaining_sec (%.2f s still to add)", *done.LeadLeft))
	}
	if done.LeadDone != nil {
		return dtw(done, fmt.Sprintf("dtw by the server's word_lead_corrected_sec (%.2f s already added)", *done.LeadDone))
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
		return wordTiming{lead: alignLeadSec, why: "alignment by WhisperX's word scores", sure: true}
	}
	if gaps >= asrMinGaps && float64(stepped) >= asrStep*float64(gaps) {
		return wordTiming{why: fmt.Sprintf("asr by 80 ms steps (%.0f%% of gaps)", 100*float64(stepped)/float64(gaps)), sure: true}
	}
	if n < gridMinTimes {
		wt := dtw(Transcript{}, fmt.Sprintf("dtw by default (%d word times, too few to tell)", n))
		wt.sure = false
		return wt
	}
	share := float64(on) / float64(n)
	switch {
	case share <= gridAlign:
		return wordTiming{lead: alignLeadSec, why: fmt.Sprintf("alignment by grid %.0f%%", 100*share), sure: true}
	case share >= gridDTW:
		return dtw(Transcript{}, fmt.Sprintf("dtw by grid %.0f%%", 100*share))
	}
	wt := dtw(Transcript{}, fmt.Sprintf("dtw by default (grid %.0f%%, unclear)", 100*share))
	wt.sure = false
	return wt
}

// moveWords returns tr with its word times moved (later for DTW, earlier
// for alignment, never before 0); segment times never move. An answer that
// names its own word_timing is moved by that: "dtw" by dtwLead, "align" by
// alignLeadSec, "asr" not at all, and "mixed" segment by segment by each
// one's own mark (a segment without one stays). A server can mix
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
			lead = dtwLead(tr)
		case "align":
			lead = alignLeadSec
		case "mixed":
			mixed = true
		default:
			lead = 0
		}
	}
	if lead == 0 && !mixed {
		return tr
	}
	segs := make([]Segment, len(tr.Segments))
	for i, s := range tr.Segments {
		l := lead
		if mixed {
			switch s.WordTiming {
			case "dtw":
				l = dtwLead(tr)
			case "align":
				l = alignLeadSec
			default:
				l = 0
			}
		}
		if l == 0 {
			segs[i] = s
			continue
		}
		ws := make([]Word, len(s.Words))
		for j, w := range s.Words {
			w.Start = max(0, w.Start+l)
			w.End = max(w.Start, w.End+l)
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
