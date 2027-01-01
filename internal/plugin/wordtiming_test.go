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
	withLead := func(tr Transcript, done float64) Transcript { tr.LeadDone = ptr(done); return tr }
	left := func(tr Transcript, sec float64) Transcript { tr.LeadLeft = ptr(sec); return tr }
	for _, c := range []struct {
		name string
		trs  []Transcript
		lead float64
		why  string
	}{
		{"DTW words on the grid", []Transcript{onGrid}, wordLeadSec, "dtw by grid 100%"},
		{"aligned words off it", []Transcript{offGrid}, alignLeadSec, "alignment by grid"},
		{"F12a: marker and off-grid words", []Transcript{f12a}, 0, "dtw by the server's word_lead_corrected_sec"},
		{"turbo's marker, its whole lead", []Transcript{onGrid, func() Transcript { a := onGrid; a.LeadDone = ptr(0.08); return a }()}, 0, "word_lead_corrected_sec"},
		{"the server's correction turned off", []Transcript{func() Transcript { a := onGrid; a.LeadDone = ptr(0.0); return a }()}, wordLeadSec, "word_lead_corrected_sec"},
		{"word_timing dtw, no marker", []Transcript{withKind(offGrid, "dtw", nil)}, wordLeadSec, "dtw by the server's word_timing"},
		{"word_timing dtw with the marker", []Transcript{withKind(f12a, "dtw", ptr(0.17))}, 0, "dtw by the server's word_timing"},
		{"word_timing dtw with turbo's marker", []Transcript{withKind(offGrid, "dtw", ptr(0.08))}, 0, "dtw by the server's word_timing"},
		{"word_timing dtw, correction turned off", []Transcript{withKind(offGrid, "dtw", ptr(0.0))}, wordLeadSec, "dtw by the server's word_timing"},
		{"what remains is added, on an own setting", []Transcript{left(withKind(offGrid, "dtw", ptr(0.05)), 0.12)}, 0.12, "dtw by the server's word_timing"},
		{"nothing remains, as medium's words aren't early", []Transcript{left(withKind(offGrid, "dtw", ptr(0.0)), 0)}, 0, "dtw by the server's word_timing"},
		{"what remains, without word_timing", []Transcript{left(withLead(onGrid, 0), 0.08)}, 0.08, "word_lead_corrected_sec"},
		{"what remains is all the server says", []Transcript{left(onGrid, 0.08)}, 0.08, "word_lead_remaining_sec (0.08 s still to add)"},
		{"nothing remains, and no more is said", []Transcript{offGrid, left(onGrid, 0)}, 0, "word_lead_remaining_sec"},
		{"word_timing dtw and only what remains", []Transcript{left(withKind(offGrid, "dtw", nil), 0.08)}, 0.08, "dtw by the server's word_timing"},
		{"mixed, what remains", []Transcript{left(withKind(offGrid, "mixed", ptr(0.0)), 0.08)}, 0.08, "dtw segments moved +0.08 s"},
		{"word_timing align beats the grid", []Transcript{withKind(onGrid, "align", nil)}, alignLeadSec, "align by the server's word_timing"},
		{"word_timing asr", []Transcript{withKind(onGrid, "asr", nil)}, 0, "asr by"},
		{"word_timing mixed", []Transcript{withKind(offGrid, "mixed", nil)}, wordLeadSec, "mixed by the server's word_timing"},
		{"answers without word_timing decide alone", []Transcript{withKind(onGrid, "mixed", nil), offGrid}, alignLeadSec, "alignment by grid"},
		{"a marked answer's grid doesn't count", []Transcript{withKind(offGrid, "asr", nil), onGrid}, wordLeadSec, "dtw by grid 100%"},
		{"WhisperX scores", []Transcript{scored}, alignLeadSec, "WhisperX's word scores"},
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
	// whisper.cpp-style token times on a 10 ms grid: about half fall on the
	// 20 ms grid, so they never read as alignment (moved earlier); they
	// read as DTW, by the grid or by default.
	tenMs := Transcript{Language: "en", Probability: 1, Duration: 120, Words: true}
	r := lcg(7)
	for k := 0; k < 6; k++ {
		s := Segment{Start: float64(10 * k), End: float64(10*k + 8), Text: "x"}
		at := float64(10 * k)
		for i := 0; i < 8; i++ {
			at += 0.01 * float64(10+int(r.next()%40))
			end := at + 0.01*float64(5+int(r.next()%30))
			s.Words = append(s.Words, Word{Start: math.Round(at*100) / 100, End: math.Round(end*100) / 100, Word: "w"})
			at = end
		}
		tenMs.Segments = append(tenMs.Segments, s)
	}
	if got := decideWordTiming([]Transcript{tenMs}); got.lead != wordLeadSec || strings.Contains(got.why, "alignment") {
		t.Errorf("10 ms token times: %+v; want DTW", got)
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
	if got := decideWordTiming(pool); got.lead != alignLeadSec || !strings.Contains(got.why, "alignment by grid") {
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

// An answer that names its word_timing is moved by that, whatever the
// check decided; a mixed one only in its dtw segments.
func TestMoveWordsByAnswer(t *testing.T) {
	seg := func(from float64, kind string) Segment {
		return Segment{Start: from, End: from + 2, Text: "x", WordTiming: kind,
			Words: []Word{{Start: from, End: from + 0.3, Word: "w"}, {Start: from + 0.5, End: from + 0.8, Word: "w"}}}
	}
	at := func(tr Transcript, i int) float64 { return tr.Segments[i].Words[0].Start }
	mixed := Transcript{Words: true, WordTiming: ptr("mixed"), Segments: []Segment{seg(1, "dtw"), seg(4, "asr"), seg(7, "")}}
	got := moveWords(mixed, 0)
	if !near(at(got, 0), 1+wordLeadSec) || !near(got.Segments[0].Words[1].End, 1.8+wordLeadSec) || at(got, 1) != 4 || at(got, 2) != 7 || got.Segments[0].Start != 1 {
		t.Errorf("mixed: %+v", got.Segments)
	}
	if at(mixed, 0) != 1 {
		t.Error("moveWords changed its argument")
	}
	done := mixed
	done.LeadDone = ptr(0.08)
	if got := moveWords(done, 0); at(got, 0) != 1 || at(got, 1) != 4 {
		t.Errorf("mixed with word_lead_corrected_sec: %+v", got.Segments)
	}
	// What the server says remains is added to the dtw segments, no more.
	for _, sec := range []float64{0, 0.09} {
		rest := done
		rest.LeadDone, rest.LeadLeft = ptr(0.0), ptr(sec)
		if got := moveWords(rest, wordLeadSec); !near(at(got, 0), 1+sec) || at(got, 1) != 4 || at(got, 2) != 7 {
			t.Errorf("mixed, %v s remain: %+v", sec, got.Segments)
		}
		rest.WordTiming = ptr("dtw")
		if got := moveWords(rest, wordLeadSec); !near(at(got, 0), 1+sec) || !near(at(got, 1), 4+sec) {
			t.Errorf("dtw, %v s remain: %+v", sec, got.Segments)
		}
	}
	// Each answer goes by its own marker, whatever the check decided: one
	// from a server before its update has none.
	before := Transcript{Words: true, WordTiming: ptr("dtw"), Segments: []Segment{seg(1, "")}}
	after := before
	after.LeadDone = ptr(0.08)
	for _, lead := range []float64{0, wordLeadSec} {
		if b, a := at(moveWords(before, lead), 0), at(moveWords(after, lead), 0); !near(b, 1+wordLeadSec) || a != 1 {
			t.Errorf("check lead %v: %v without the marker, %v with it", lead, b, a)
		}
	}
	// A mixed answer's align segments move earlier, never before 0.
	withAlign := Transcript{Words: true, WordTiming: ptr("mixed"), Segments: []Segment{seg(0.05, "align"), seg(4, "align"), seg(7, "dtw")}}
	got = moveWords(withAlign, 0)
	if w := got.Segments[0].Words[0]; w.Start != 0 || !near(w.End, 0.2) || !near(at(got, 1), 4+alignLeadSec) || !near(at(got, 2), 7+wordLeadSec) {
		t.Errorf("mixed with align: %+v", got.Segments)
	}
	plain := Transcript{Words: true, Segments: []Segment{seg(1, "")}}
	for _, c := range []struct {
		kind string
		lead float64 // the check's decision
		want float64
	}{
		{"asr", wordLeadSec, 1},
		{"align", wordLeadSec, 1 + alignLeadSec},
		{"dtw", 0, 1 + wordLeadSec},
		{"", 0.05, 1.05}, // no word_timing: the check's lead
	} {
		tr := plain
		if c.kind != "" {
			tr.WordTiming = ptr(c.kind)
		}
		if got := at(moveWords(tr, c.lead), 0); !near(got, c.want) {
			t.Errorf("word_timing %q, check lead %v: word at %v, want %v", c.kind, c.lead, got, c.want)
		}
	}
}

// A mixed answer from a check: only the companion's dtw segments move, so
// the sync reads as if every word were timed right.
func TestCheckMixedWordTiming(t *testing.T) {
	cues := film(11, filmMs)
	offset := func(kind string, split bool) (int64, string) {
		av := newFakeAV(cues, 1, 2500)
		for at, tr := range av.heard {
			tr.WordTiming = ptr(kind)
			segs := make([]Segment, len(tr.Segments))
			copy(segs, tr.Segments)
			for i := range segs {
				switch {
				case !split:
				case i%2 == 0:
					segs[i].WordTiming = "dtw"
				default:
					segs[i].WordTiming = "asr"
				}
			}
			tr.Segments = segs
			av.heard[at] = tr
		}
		r := newRig(t, av, cues)
		if err := r.run(); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		return r.syncBody(t).OffsetMS, r.log.String()
	}
	al, _ := offset("asr", false)
	dt, _ := offset("dtw", false)
	allDTW, log := offset("mixed", true)
	if d := dt - al; d < 150 || d > 190 {
		t.Fatalf("asr %d ms, dtw %d ms: want about 170 apart", al, dt)
	}
	// Half the segments moved 0.17 s: the fit lands between the two.
	if allDTW <= al || allDTW >= dt {
		t.Errorf("mixed, half dtw: %d ms; want between asr %d and dtw %d", allDTW, al, dt)
	}
	if !strings.Contains(log, "word timing: mixed by the server's word_timing: dtw segments moved +0.17 s, align ones -0.15 s, asr ones not at all\n") {
		t.Errorf("log:\n%s", log)
	}
}

// The check decides once from its windows, logs it, and reads every window
// that way, extra ones included: the same audio syncs 170 ms later as DTW
// than as asr, and 150 ms earlier as aligned.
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
	as, _ := offset("asr")
	al, alLog := offset("align")
	dt, dtLog := offset("dtw")
	if d := dt - as; d < 150 || d > 190 {
		t.Errorf("asr %d ms, dtw %d ms: %d apart, want about 170", as, dt, d)
	}
	if d := as - al; d < 130 || d > 170 {
		t.Errorf("align %d ms, asr %d ms: %d apart, want about 150", al, as, d)
	}
	if !strings.Contains(alLog, "word timing: align by the server's word_timing; word times moved -0.15 s") ||
		!strings.Contains(dtLog, "word timing: dtw by the server's word_timing; word times moved +0.17 s") ||
		strings.Count(dtLog, "word timing:") != 1 {
		t.Errorf("logs:\n%s\n%s", alLog, dtLog)
	}
}

// A turbo server that added its model's 0.08 s to the words: they are where
// the speech is, so the two limits count from there. Lines 0.6 s before the
// speech are left alone (0.65 s), ones 0.33 s after it are moved (0.3 s).
func TestCheckServerLead(t *testing.T) {
	cues := film(11, filmMs)
	for _, off := range []float64{600, -330} {
		av := newFakeAV(cues, 1, off)
		for at, tr := range av.heard {
			tr.WordTiming, tr.LeadDone = ptr("dtw"), ptr(0.08)
			av.heard[at] = tr
		}
		r := newRig(t, av, cues)
		err := r.run()
		if off > 0 {
			if err == nil || !strings.Contains(err.Error(), "already in sync") {
				t.Errorf("%+.0f ms: %v\n%s", off, err, r.log)
			}
			r.noSync(t)
			continue
		}
		if err != nil {
			t.Fatalf("%+.0f ms: %v\n%s", off, err, r.log)
		}
		if got := r.syncBody(t).OffsetMS; got < -350 || got > -310 {
			t.Errorf("%+.0f ms: moved %d ms", off, got)
		}
	}
}

// An episode on WhisperX: a correct subtitle whose aligned words read 0.33 s
// late was moved +330 ms before the correction. Read 0.15 s earlier it is
// within the 300 ms floor and left alone, whether the server says "align"
// or the words carry WhisperX's scores; a subtitle 0.6 s off is still
// fixed.
func TestCheckAlignLeanPitt(t *testing.T) {
	cues := film(11, filmMs)
	run := func(lateMs float64, how string) (*checkRig, error) {
		av := newFakeAV(cues, 1, lateMs)
		for at, tr := range av.heard {
			tr.WordTiming = nil
			segs := make([]Segment, len(tr.Segments))
			copy(segs, tr.Segments)
			for i := range segs {
				ws := make([]Word, len(segs[i].Words))
				copy(ws, segs[i].Words)
				for j := range ws {
					if how == "score" {
						ws[j].Score = ptr(0.9)
					}
				}
				segs[i].Words = ws
			}
			tr.Segments = segs
			if how == "align" {
				tr.WordTiming = ptr("align")
			}
			av.heard[at] = tr
		}
		r := newRig(t, av, cues)
		return r, r.run()
	}
	for _, how := range []string{"align", "score"} {
		r, err := run(330, how)
		r.noSync(t)
		if err == nil || !strings.Contains(err.Error(), "offset +180 ms): already in sync") || !strings.Contains(r.log.String(), "word times moved -0.15 s") {
			t.Errorf("%s: %v; log:\n%s", how, err, r.log)
		}
		// 0.6 s late, plus the lean: fixed to within the lean left over.
		r, err = run(930, how)
		if err != nil {
			t.Fatalf("%s, 0.93 s late: %v", how, err)
		}
		if off := r.syncBody(t).OffsetMS; off < 730 || off > 830 {
			t.Errorf("%s: 0.93 s late read %d ms; want about 780", how, off)
		}
	}
}
