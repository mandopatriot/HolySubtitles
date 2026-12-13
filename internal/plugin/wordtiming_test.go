package plugin

import (
	"math"
	"strings"
	"testing"
)

// answer builds one answer with n words starting at from, step apart, each
// lasting dur.
func answer(n int, from, step, dur float64) Transcript {
	s := Segment{Start: from, End: from + float64(n)*step + 1, Text: "x"}
	for i := 0; i < n; i++ {
		st := from + float64(i)*step
		s.Words = append(s.Words, Word{Start: st, End: st + dur, Word: "w"})
	}
	return Transcript{Language: "en", Probability: 1, Duration: 120, Segments: []Segment{s}, Words: true}
}

func ptr[T any](v T) *T { return &v }

func TestDecideWordTiming(t *testing.T) {
	onGrid := answer(30, 1.00, 0.36, 0.22)    // DTW: 1.00, 1.36, ... all on 20 ms
	offGrid := answer(30, 1.171, 0.337, 0.04) // WhisperX: 1.171, 1.508, ...
	// F12a: DTW words with 0.17 s added sit 10 ms off the grid.
	f12a := answer(30, 1.17, 0.36, 0.22)
	f12a.LeadDone = ptr(0.17)
	half := answer(30, 1.00, 0.36, 0.22)
	for i := range half.Segments[0].Words {
		if i%3 != 0 { // 1 in 3 words on the grid: about a third of times
			half.Segments[0].Words[i].Start += 0.007
			half.Segments[0].Words[i].End += 0.007
		}
	}
	// Parakeet: 80 ms steps from an offset that changes between segments
	// (as in testdata/whisper_parakeet_words.json); 54% of its times sit
	// on the 20 ms grid, which alone would read as DTW.
	parakeet := Transcript{Language: "en", Probability: 1, Duration: 120, Words: true}
	for k, off := range []float64{17.388, 19.296, 21.52, 24.4} {
		s := Segment{Start: off, End: off + 2, Text: "x"}
		for i := 0; i < 4; i++ {
			st := off + float64(i)*0.08*float64(2+k%2)
			s.Words = append(s.Words, Word{Start: st, End: st + 0.16, Word: "w"})
		}
		parakeet.Segments = append(parakeet.Segments, s)
	}
	fixture := func() Transcript {
		tr, err := parseTranscript(fixture(t, "whisper_parakeet_words.json"))
		if err != nil {
			t.Fatal(err)
		}
		return tr
	}()
	scored := answer(30, 1.00, 0.36, 0.22)
	scored.Segments[0].Words[4].Score = ptr(0.8)
	withKind := func(tr Transcript, kind string, done *float64) Transcript {
		tr.WordTiming, tr.LeadDone = ptr(kind), done
		return tr
	}
	for _, c := range []struct {
		name string
		trs  []Transcript
		lead float64
		why  string
	}{
		{"DTW words on the grid", []Transcript{onGrid}, wordLeadSec, "dtw by grid 100%"},
		{"aligned words off it", []Transcript{offGrid}, 0, "alignment by grid"},
		{"F12a: marker and off-grid words", []Transcript{f12a}, 0, "dtw by the server's word_lead_corrected_sec"},
		{"a partial marker", []Transcript{onGrid, func() Transcript { a := onGrid; a.LeadDone = ptr(0.1); return a }()}, wordLeadSec - 0.1, "word_lead_corrected_sec"},
		{"word_timing dtw, no marker", []Transcript{withKind(offGrid, "dtw", nil)}, wordLeadSec, "dtw by the server's word_timing"},
		{"word_timing dtw with the marker", []Transcript{withKind(f12a, "dtw", ptr(0.17))}, 0, "dtw by the server's word_timing"},
		{"word_timing align beats the grid", []Transcript{withKind(onGrid, "align", nil)}, 0, "align by the server's word_timing"},
		{"word_timing asr", []Transcript{withKind(onGrid, "asr", nil)}, 0, "asr by"},
		{"WhisperX scores", []Transcript{scored}, 0, "WhisperX's word scores"},
		{"Parakeet's 80 ms steps", []Transcript{parakeet}, 0, "asr by 80 ms steps"},
		{"a real Parakeet answer", []Transcript{fixture}, 0, "asr by 80 ms steps"},
		{"too few words: DTW", []Transcript{answer(5, 1.171, 0.337, 0.04)}, wordLeadSec, "too few"},
		{"unclear share: DTW", []Transcript{half}, wordLeadSec, "unclear"},
		{"a negative marker adds the full lead", []Transcript{func() Transcript { a := onGrid; a.LeadDone = ptr(-0.3); return a }()}, wordLeadSec, "word_lead_corrected_sec"},
		{"a large marker adds nothing", []Transcript{func() Transcript { a := onGrid; a.LeadDone = ptr(0.5); return a }()}, 0, "word_lead_corrected_sec"},
	} {
		got := decideWordTiming(c.trs)
		if math.Abs(got.lead-c.lead) > 1e-9 || !strings.Contains(got.why, c.why) {
			t.Errorf("%s: %+v; want lead %v and %q", c.name, got, c.lead, c.why)
		}
	}
	// The check's windows are pooled: five aligned windows of 3 words each
	// decide together (30 times), where one alone has too few.
	var pool []Transcript
	for i := 0; i < 5; i++ {
		pool = append(pool, answer(3, 1.171+float64(i)*10, 0.337, 0.04))
	}
	if got := decideWordTiming(pool[:1]); got.lead != wordLeadSec {
		t.Errorf("one small window: %+v; want DTW by default", got)
	}
	if got := decideWordTiming(pool); got.lead != 0 || !strings.Contains(got.why, "alignment by grid") {
		t.Errorf("five small windows pooled: %+v; want alignment", got)
	}
}

func TestMoveWords(t *testing.T) {
	tr := answer(3, 1, 0.5, 0.2)
	got := moveWords(tr, 0.17)
	if w := got.Segments[0].Words[0]; !near(w.Start, 1.17) || !near(w.End, 1.37) || got.Segments[0].Start != 1 {
		t.Errorf("moved %+v", got.Segments[0])
	}
	if tr.Segments[0].Words[0].Start != 1 {
		t.Error("moveWords changed its argument")
	}
}

// The check decides once from its windows, logs it, and reads every window
// that way, extra ones included: words marked aligned are not moved, so the
// same audio syncs 170 ms differently than as DTW.
func TestCheckWordTiming(t *testing.T) {
	cues := film(11, filmMs)
	offset := func(kind string) (int64, string) {
		av := newFakeAV(cues, 1, 2500)
		for at, tr := range av.heard {
			tr.WordTiming = ptr(kind)
			av.heard[at] = tr
		}
		r := newRig(t, av, cues)
		if err := r.run(); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		return r.syncBody(t).OffsetMS, r.log.String()
	}
	al, alLog := offset("align")
	dt, dtLog := offset("dtw")
	if d := dt - al; d < 150 || d > 190 {
		t.Errorf("align %d ms, dtw %d ms: %d apart, want about 170", al, dt, d)
	}
	if !strings.Contains(alLog, "word timing: align by the server's word_timing; word times moved +0.00 s") ||
		!strings.Contains(dtLog, "word timing: dtw by the server's word_timing; word times moved +0.17 s") ||
		strings.Count(dtLog, "word timing:") != 1 {
		t.Errorf("logs:\n%s\n%s", alLog, dtLog)
	}
}
