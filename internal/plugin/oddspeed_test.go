package plugin

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"whisper-subtitles/internal/media"
)

// rateFilm is a film of 100 minutes with a line every 5 s, and what so many
// pieces of it hear. move gives a line's written start for its real one, both in s.
func rateFilm(pieces int, move func(float64) float64) (cues []Cue, wins []WindowText) {
	word := func(i, j int) string { return "w" + strings.Repeat(string(rune('a'+j)), 2) + fmt.Sprint(i*7+j) }
	for i := range 1100 {
		var ws []string
		for j := range 5 {
			ws = append(ws, word(i, j))
		}
		at := int64(math.Round(1000 * move(float64(20+5*i))))
		cues = append(cues, Cue{StartMs: at, EndMs: at + 2000, Text: strings.Join(ws, " ")})
	}
	for p := range pieces {
		from := (5400.0 - 90) * (2*float64(p) + 1) / (2 * float64(pieces))
		s := Segment{Start: 0, End: 90}
		for i := range 1100 {
			if t := float64(20 + 5*i); t >= from && t+2 < from+90 {
				for j := range 5 {
					s.Words = append(s.Words, Word{Word: " " + word(i, j), Start: t + .3*float64(j) - float64(int64(from*1000))/1000, End: t + .3*float64(j) + .2 - float64(int64(from*1000))/1000})
				}
			}
		}
		wins = append(wins, WindowText{BaseMs: int64(from * 1000), Tr: Transcript{Language: "en", Probability: 1, Words: true, Segments: []Segment{s}}})
	}
	return cues, wins
}

func TestOddSpeedRule(t *testing.T) {
	stairs := func(n int, step float64) func(float64) float64 {
		return func(x float64) float64 { return x + step*math.Floor(x/5520*float64(n+1)) }
	}
	for _, c := range []struct {
		name string
		move func(float64) float64
		want string // the reason, "" for a rate
	}{
		{"9.6 % and 8 s", func(x float64) float64 { return 1.096*x + 8 }, ""},
		{"7 % the other way", func(x float64) float64 { return .93*x + 4 }, ""},
		{"as it is", func(x float64) float64 { return x }, "none"},
		{"one shift", func(x float64) float64 { return x + 5 }, "none"},
		{"2 %", func(x float64) float64 { return 1.02 * x }, "none"},
		{"24 to 25", func(x float64) float64 { return x * 25 / 24 }, "a usual frame rate"},
		{"4 cuts of 2 minutes", stairs(4, 120), "x"},
		{"30 cuts of 16 s", stairs(30, 16), "x"},
	} {
		cues, wins := rateFilm(12, c.move)
		f := rateLook(cues, wins, "en")
		why, _ := f.why()
		if c.want == "x" && why == "" || c.want != "x" && why != c.want {
			t.Errorf("%s: %q, want %q (%s)", c.name, why, c.want, f)
			continue
		}
		if c.want != "" {
			continue
		}
		fix, no := f.fix(cues)
		if no != "" {
			t.Errorf("%s: %s", c.name, no)
		}
		for i, x := range cues {
			got := float64(x.StartMs)*fix.FromFPS/fix.ToFPS + float64(fix.OffsetMS)
			if off := math.Abs(got - float64(1000*(20+5*i))); off > 50 {
				t.Fatalf("%s: line %d ends %.0f ms off (%s)", c.name, i, off, fix)
			}
		}
	}
}

// One piece that hears its lines elsewhere is a no, with three places too.
func TestOddSpeedOnePieceDisagrees(t *testing.T) {
	for places, want := range map[int]string{2: "", 3: "a piece disagrees"} {
		cues, wins := rateFilm(12, func(x float64) float64 { return 1.096*x + 8 })
		s := &wins[5].Tr.Segments[0]
		s.Words = s.Words[:5*places] // five words a line
		for i := range s.Words {
			s.Words[i].Start += 40
			s.Words[i].End += 40
		}
		f := rateLook(cues, wins, "en")
		if why, _ := f.why(); why != want {
			t.Errorf("%d places: %q, want %q (%s)", places, why, want, f)
		}
		// It may be one all the same, so the no leaves the mark.
		if r := newRig(t, newFakeAV(nil, 1, 0), film(3, filmMs)); want != "" {
			o := &syncOutcome{}
			if _, res, _, _, err := r.k.oddSpeed(withOutcome(context.Background(), o), r.c, r.av, engTrack(), "en", media.WindowMs, cues, wins); err != nil || res != nil || o.maybeSpeed != speedMaybe || r.av.calls != 0 {
				t.Errorf("%v, %v, marked %q after %d further pieces", err, res, o.maybeSpeed, r.av.calls)
			}
		}
	}
}

// A right subtitle, or one that needs a shift, is asked nothing for this.
func TestOddSpeedAsksNothingWithout(t *testing.T) {
	for _, off := range []float64{0, 2500} {
		cues := film(23, filmMs)
		r := newRig(t, newFakeAV(cues, 1, off), cues)
		wins, err := r.k.listen(context.Background(), "film", r.av, engTrack(), "en", "en", media.WindowMs)
		if err != nil {
			t.Fatal(err)
		}
		_, res, _, all, err := r.k.oddSpeed(context.Background(), r.c, r.av, engTrack(), "en", media.WindowMs, cues, wins)
		if err != nil || res != nil || len(all) != 12 || r.av.calls != 12 || r.log.String() != "" {
			t.Errorf("%+v ms: %v, %v, %d pieces, log %q", off, err, res, r.av.calls, r.log)
		}
	}
}

func TestOddSpeedFurtherPieces(t *testing.T) {
	cues, wins := rateFilm(12, func(x float64) float64 { return 1.096 * x })
	some := []WindowText{wins[1], wins[2], wins[4]} // nothing after minute 40
	f := rateLook(cues, some, "en")
	why, few := f.why()
	if why != "too few pieces" || !few {
		t.Fatalf("%q %v, want too few pieces that more could settle (%s)", why, few, f)
	}
	st := rateStarts(f, some, 90_000, 6_000_000)
	if len(st) != rateAskMax {
		t.Fatalf("%d places, want %d", len(st), rateAskMax)
	}
	if st[0] < 2_600_000 {
		t.Errorf("the end is missing, but the first place is at %d ms", st[0])
	}
	for i, a := range st {
		if a < 0 || a+90_000 > 6_000_000 {
			t.Errorf("place %d is outside the film", a)
		}
		for _, w := range some {
			if abs64(w.BaseMs-a) < 90_000 {
				t.Errorf("place %d lies on a piece heard at %d", a, w.BaseMs)
			}
		}
		for _, b := range st[i+1:] {
			if abs64(a-b) < 90_000 {
				t.Errorf("places %d and %d lie on each other", a, b)
			}
		}
	}
	if _, few := rateLook(cues[:0], some, "en").why(); few {
		t.Error("asks for more with nothing to go by")
	}
	right, _ := rateFilm(12, func(x float64) float64 { return x })
	if _, few := rateLook(right, some, "en").why(); few {
		t.Error("asks for more for a subtitle that's right")
	}
}

// speedRig is a film whose subtitle runs at written = speed*heard + 4 s.
// silent says at which of the usual places nobody is heard; a further piece
// hears what is said there.
func speedRig(t *testing.T, speed float64, silent func(i int) bool) *checkRig {
	cues := film(61, filmMs)
	place := func(ms int64) (float64, bool) { return (float64(ms) - 4000) / speed, true }
	av := newFakeAV(nil, 1, 0)
	usual := map[int64]int{}
	for i, at := range media.WindowStarts(filmMs) {
		usual[at] = i
	}
	av.heard, av.hearAt = nil, func(start int64) Transcript {
		if i, ok := usual[start]; ok && silent(i) {
			return Transcript{Language: "en", Probability: .98, Duration: 90, Words: true, WordTiming: ptr("asr")}
		}
		r := lcg(uint64(start) + 9)
		return hearWindow(cues, start, place, "en", &r, true).Tr
	}
	return newRig(t, av, cues)
}

func never(int) bool { return false }

// inPlace fails unless fix puts every line within 0.3 s of where it is said.
func inPlace(t *testing.T, r *checkRig, speed float64, fix SyncFix) {
	t.Helper()
	for i, c := range r.cues {
		got, want := float64(fixedAt(fix, c.StartMs)), (float64(c.StartMs)-4000)/speed
		if math.Abs(got-want) > 300 {
			t.Fatalf("line %d ends %.0f ms off (%s)", i, got-want, fix)
		}
	}
}

func TestOddSpeedPutRight(t *testing.T) {
	for _, c := range []struct {
		speed float64
		says  string
	}{{1.096, "ran 9.6 % too slowly"}, {.93, "ran 7.0 % too fast"}} {
		for _, only := range []bool{false, true} {
			r := speedRig(t, c.speed, never)
			r.k.checkOnly = only
			before, err := os.ReadFile(r.loc.Sub)
			if err != nil {
				t.Fatal(err)
			}
			out := &syncOutcome{}
			if err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc); err != nil {
				t.Fatalf("%s: %v\n%s", c.says, err, r.log)
			}
			want := "synced"
			if only {
				want = "would sync"
				r.noSync(t)
				if after, err := os.ReadFile(r.loc.Sub); err != nil || string(after) != string(before) {
					t.Errorf("%s: check only changed the file (%v)", c.says, err)
				}
			} else if sent := r.syncBody(t); sent.String() != out.Fix.String() {
				t.Errorf("%s: sent %s, noted %s", c.says, sent, out.Fix)
			}
			inPlace(t, r, c.speed, out.Fix)
			if r.av.calls != 12 {
				t.Errorf("%s: %d pieces, want the usual 12", c.says, r.av.calls)
			}
			if !strings.Contains(r.log.String(), c.says) {
				t.Errorf("the log doesn't say %q:\n%s", c.says, r.log)
			}
			if got := speedWords(out.Fix); got != c.says {
				t.Errorf("%q, want %q", got, c.says)
			}
			if e := syncEntryFor(r.c, out, nil, time.Now()); e.Outcome != want || e.FromFPS != 100 || e.ToFPS != out.Fix.ToFPS {
				t.Errorf("%s: %+v", c.says, e)
			}
			rep := out.Report
			if rep == nil || rep.Fix == nil || rep.Confidence == nil || rep.Timing != "words" {
				t.Fatalf("%s: report %+v", c.says, rep)
			}
			if s := rep.Confidence; s.LangWindows != 12 || s.Usable < 6 || s.Inliers < 5 || s.NeedInliers != rateAfter || s.NeedShare != rateMost || s.NeedFitAfter != rateOn || s.FitAfter < rateOn || s.SpreadMs > 500 {
				t.Errorf("%s: %+v", c.says, s)
			}
			if rep.LinesMeasured < 50 || rep.LinesIn300*10 < rep.LinesMeasured*9 {
				t.Errorf("%s: %d of %d lines within 0.3 s", c.says, rep.LinesIn300, rep.LinesMeasured)
			}
		}
	}
}

// Four of the usual pieces hear enough: six more are asked, once.
func TestOddSpeedAsksOnce(t *testing.T) {
	some := func(i int) bool { return i%3 != 1 }
	r := speedRig(t, 1.096, some)
	o := &syncOutcome{}
	if err := r.k.check(withOutcome(context.Background(), o), r.c, r.loc); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	if n := len(o.Report.Windows); n != 12+rateAskMax {
		t.Errorf("%d pieces in the report, want all %d", n, 12+rateAskMax)
	}
	inPlace(t, r, 1.096, r.syncBody(t))
	if r.av.calls != 12+rateAskMax {
		t.Errorf("%d pieces, want 12 and %d", r.av.calls, rateAskMax)
	}
	if n := strings.Count(r.log.String(), "maybe an odd speed"); n != 1 {
		t.Errorf("asked %d times\n%s", n, r.log)
	}
}

// A subtitle that also ends early is no use at the right speed either: it is
// reported, or turned down, as one that only needs a shift is. A hole is no
// reason for that, there as here.
func TestOddSpeedOnPartOfTheFilm(t *testing.T) {
	for _, c := range []struct {
		name string
		keep func(at float64) bool // at is the share of the film
		sent bool
	}{
		{"whole", func(float64) bool { return true }, true},
		{"the first half", func(at float64) bool { return at < .5 }, false},
		{"the first 60 %", func(at float64) bool { return at < .6 }, false},
		{"a hole of 20 %", func(at float64) bool { return at < .4 || at > .6 }, true},
	} {
		for _, speed := range []float64{1, 1.096} { // 1: with a shift alone, as it was before
			for _, down := range []bool{false, true} {
				r := speedRig(t, speed, never)
				last := float64(r.cues[len(r.cues)-1].StartMs)
				var part []Cue
				for _, x := range r.cues {
					if c.keep(float64(x.StartMs) / last) {
						part = append(part, x)
					}
				}
				writeSRT(t, r.loc.Sub, part)
				r.c.Fetched, r.k.turnDown = true, down
				o := &syncOutcome{}
				err := r.k.check(withOutcome(context.Background(), o), r.c, r.loc)
				if o.Synced != c.sent || o.Misfit == c.sent || (err == nil) != c.sent || (len(r.ft.turnDowns) > 0) != (down && !c.sent) {
					t.Errorf("%s at %g, turning down %v: synced %v, misfit %v, %d turned down, %v", c.name, speed, down, o.Synced, o.Misfit, len(r.ft.turnDowns), err)
				}
				rep := o.Report
				if rep == nil || rep.Fit == nil {
					t.Fatalf("%s at %g: report %+v", c.name, speed, rep)
				}
				if !c.sent && (!strings.Contains(err.Error(), "ends early") || rep.Fix != nil) {
					t.Errorf("%s at %g: %v, fix %v", c.name, speed, err, rep.Fix)
				}
				if c.name == "a hole of 20 %" && rep.Fit.Uncovered == 0 {
					t.Errorf("%s at %g: the report has no stretch without lines", c.name, speed)
				}
			}
		}
	}
}

// A further piece without an answer is missing: it doesn't speak for the
// speed, and it doesn't end the check.
func TestOddSpeedPiecesLost(t *testing.T) {
	for _, c := range []struct {
		name  string
		err   error
		lost  func(n int) bool // of the further pieces, from 1
		calls int              // pieces asked for the speed
		sent  bool
	}{
		{"the server fails on one", errASRFailed, func(n int) bool { return n == 2 }, 6, true},
		{"the server fails on all", errASRFailed, func(int) bool { return true }, 6, false},
		{"no answer in time from the first on", errASRTimeout, func(int) bool { return true }, 1, false},
		{"no answer in time for the last", errASRTimeout, func(n int) bool { return n == 6 }, 6, true},
	} {
		r := speedRig(t, 1.096, func(i int) bool { return i%3 != 1 })
		r.av.onCall = func(n int) error {
			if n > 12 && n <= 12+rateAskMax && c.lost(n-12) {
				return fmt.Errorf("piece %d: %w", n, c.err)
			}
			return nil
		}
		wins, err := r.k.listen(context.Background(), "film", r.av, engTrack(), "en", "en", media.WindowMs)
		if err != nil {
			t.Fatal(err)
		}
		fix, res, why, all, err := r.k.oddSpeed(context.Background(), r.c, r.av, engTrack(), "en", media.WindowMs, r.cues, wins)
		if err != nil {
			t.Errorf("%s: the check ends: %v", c.name, err)
			continue
		}
		if got := r.av.calls - 12; got != c.calls {
			t.Errorf("%s: %d further pieces, want %d", c.name, got, c.calls)
		}
		if (res != nil) != c.sent {
			t.Errorf("%s: speed found %v, want %v (%s)\n%s", c.name, res != nil, c.sent, why, r.log)
		}
		if c.sent {
			inPlace(t, r, 1.096, fix)
			if len(all) != 18 {
				t.Errorf("%s: %d pieces, want 18", c.name, len(all))
			}
		} else if len(all) != 12 || fix.String() != (SyncFix{}).String() {
			t.Errorf("%s: %d pieces and %s, want the check to go on as before", c.name, len(all), fix)
		}
	}
}

// A speed the check couldn't settle leaves a mark, and with it nothing turns the
// subtitle down, though it is minutes off by sure word times. Whether it ends early
// isn't judged then, as its last line can't be placed (integrityAs).
func TestOddSpeedNotSettled(t *testing.T) {
	some, half := func(i int) bool { return i%3 != 1 }, func(at float64) bool { return at < .6 }
	for _, c := range []struct {
		name string
		err  error // of the further pieces
		keep func(at float64) bool
		mark string
	}{
		{"no answer in time", errASRTimeout, nil, speedUnheard},
		{"the server fails on them", errASRFailed, nil, speedUnheard},
		{"nothing is there", errNoAudio, nil, speedMaybe},
		{"no answer in time, and it ends early", errASRTimeout, half, speedUnheard},
	} {
		r := speedRig(t, 1.096, some)
		if c.keep != nil {
			last := float64(r.cues[len(r.cues)-1].StartMs)
			r.cues = slices.DeleteFunc(r.cues, func(x Cue) bool { return !c.keep(float64(x.StartMs) / last) })
			writeSRT(t, r.loc.Sub, r.cues)
		}
		r.c.Fetched, r.k.turnDown = true, true
		r.k.queue.first, r.k.queue.max = time.Millisecond, time.Millisecond // the rest after no answer
		r.av.onCall = func(n int) error {
			// After one that took too long no other is asked for the speed, and
			// what comes then is asked by the rest of the check.
			if n == 13 || n > 13 && n <= 12+rateAskMax && !errors.Is(c.err, errASRTimeout) {
				return fmt.Errorf("piece %d: %w", n, c.err)
			}
			return nil
		}
		o := &syncOutcome{}
		err := r.k.check(withOutcome(context.Background(), o), r.c, r.loc)
		r.noSync(t)
		if !errors.Is(err, errRule) || o.Report == nil || o.Report.MaybeSpeed != c.mark || o.Misfit || len(r.turnDowns()) != 0 {
			t.Errorf("%s: %v, %d turned down, report %+v\n%s", c.name, err, len(r.turnDowns()), o.Report, r.log)
		}
	}
}

// One whose words mostly don't match is turned down, but not with that mark.
func TestOddSpeedMisfit(t *testing.T) {
	for mark, downs := range map[string]int{"": 1, speedMaybe: 0, speedUnheard: 0} {
		r := misfitRig(t, func(c []Cue) []Cue { return c })
		r.k.turnDown = true
		_, sum, err := readSub(r.loc.Sub)
		if err != nil {
			t.Fatal(err)
		}
		out := &syncOutcome{maybeSpeed: mark}
		err = r.k.misfit(withOutcome(context.Background(), out), r.c, r.loc, sum, integrity{Judged: true, Flags: []string{integNoMatch}})
		if !errors.Is(err, errRule) || !out.Misfit || out.TurnedDown != (downs == 1) || len(r.turnDowns()) != downs {
			t.Errorf("marked %q: %v, %+v, %d turned down", mark, err, out, len(r.turnDowns()))
		}
		if strings.Contains(err.Error(), "may run at another speed") != (mark != "") {
			t.Errorf("marked %q: %v", mark, err)
		}
	}
}

// The check ends when its job does, also between the further pieces.
func TestOddSpeedStopped(t *testing.T) {
	r := speedRig(t, 1.096, func(i int) bool { return i%3 != 1 })
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	r.av.onCall = func(n int) error {
		if n == 14 {
			stop()
		}
		return nil
	}
	err := r.k.check(ctx, r.c, r.loc)
	r.noSync(t)
	if !errors.Is(err, context.Canceled) || r.av.calls != 14 {
		t.Errorf("%v after %d pieces", err, r.av.calls)
	}
}

// Where nothing is ever put right, a speed isn't either. A track tagged as
// another language is only compared by its voice.
func TestOddSpeedNotFor(t *testing.T) {
	for name, set := range map[string]func(*checkRig){
		"machine": func(r *checkRig) { r.c.Machine = true },
		"forced":  func(r *checkRig) { r.c.Forced = true },
		"tagged":  func(r *checkRig) { r.av.tracks[0].Language = "fre" },
	} {
		r := speedRig(t, 1.096, never)
		set(r)
		o := &syncOutcome{}
		_ = r.k.check(withOutcome(context.Background(), o), r.c, r.loc)
		r.noSync(t)
		if want := map[string]string{"tagged": speedMaybe}[name]; o.maybeSpeed != want {
			t.Errorf("%s: marked %q, want %q", name, o.maybeSpeed, want)
		}
		if strings.Contains(r.log.String(), "too slowly") {
			t.Errorf("%s: %s", name, r.log)
		}
	}
}

func TestSpeedWords(t *testing.T) {
	for _, c := range []struct {
		from, to float64
		want     string
	}{{100, 109.6, "ran 9.6 % too slowly"}, {100, 88, "ran 12.0 % too fast"}, {25, 23.976, ""}, {0, 0, ""}} {
		if got := speedWords(SyncFix{FromFPS: c.from, ToFPS: c.to}); got != c.want {
			t.Errorf("%g to %g: %q, want %q", c.from, c.to, got, c.want)
		}
	}
	for _, r := range fpsRates {
		if r.label == oddFromFPS {
			t.Error("a usual frame rate looks like an odd speed")
		}
	}
}

// Each limit of the rule, just kept and just broken.
func TestOddSpeedLimits(t *testing.T) {
	good := func() *rateFacts {
		f := &rateFacts{q: 1.0401, near: .0016, places: 20, on: 16, flat: 5, usual: 5, big: 7, good: 7, inside: 1.29, off: .5, first: .3, last: .3}
		f.steps = make([]rateStep, 5)
		return f
	}
	if why, few := good().why(); why != "" || few {
		t.Fatalf("all limits kept: %q", why)
	}
	for _, c := range []struct {
		set  func(f *rateFacts)
		want string
		few  bool
	}{
		{func(f *rateFacts) { f.q = 1.0399 }, "none", false},
		{func(f *rateFacts) { f.q = .9601 }, "none", false},
		{func(f *rateFacts) { f.near = .0015 }, "a usual frame rate", false},
		{func(f *rateFacts) { f.on = 15 }, "too few on the line", false},
		{func(f *rateFacts) { f.flat = 6 }, "another way holds as much", false},
		{func(f *rateFacts) { f.usual = 6 }, "another way holds as much", false},
		{func(f *rateFacts) { f.good = 6 }, "a piece disagrees", false},
		{func(f *rateFacts) { f.big, f.good = 1, 1 }, "too few pieces", false},
		{func(f *rateFacts) { f.inside = 1.31 }, "no slope inside the pieces", false},
		{func(f *rateFacts) { f.inside = .69 }, "no slope inside the pieces", false},
		{func(f *rateFacts) { f.off = .51 }, "off afterwards", false},
		{func(f *rateFacts) { f.off, f.steps = 9, nil }, "too few pieces afterwards", true},
		{func(f *rateFacts) { f.places, f.on, f.flat, f.usual = 11, 11, 3, 3 }, "too few places", true},
		{func(f *rateFacts) { f.big, f.good = 5, 5 }, "too few pieces", true},
		{func(f *rateFacts) { f.steps = f.steps[:4] }, "too few pieces afterwards", true},
		{func(f *rateFacts) { f.big, f.good = 8, 8 }, "too few in step afterwards", true},
		{func(f *rateFacts) { f.first = .31 }, "start or end not heard", true},
		{func(f *rateFacts) { f.last = .31 }, "start or end not heard", true},
	} {
		f := good()
		c.set(f)
		if why, few := f.why(); why != c.want || few != c.few {
			t.Errorf("%q, more pieces %v, want %q, %v (%s)", why, few, c.want, c.few, f)
		}
		if maybe := !slices.Contains([]string{"none", "a usual frame rate", "too few on the line"}, c.want); f.maybe() != maybe {
			t.Errorf("%s: maybe a speed %v, want %v (%s)", c.want, f.maybe(), maybe, f)
		}
	}
}

// What HolyArrs would refuse isn't sent.
func TestOddSpeedNotSent(t *testing.T) {
	for _, c := range []struct {
		s     float64 // written = 1.1*heard + s
		lines []float64
		want  string
	}{
		{0, []float64{100, 200}, ""},
		{661, []float64{800, 900}, "over HolyArrs's limit"},
		{-661, []float64{100, 200}, "over HolyArrs's limit"},
		{50, []float64{1, 2, 3, 100}, "it would move 3 lines before the start"},
	} {
		f := &rateFacts{q: 1.1, s: c.s}
		for _, x := range c.lines {
			f.fixed = append(f.fixed, (x-c.s)/1.1)
		}
		if _, no := f.fix(nil); c.want == "" && no != "" || !strings.Contains(no, c.want) {
			t.Errorf("%+v: %q", c, no)
		}
	}
}

// What a place is: a line's first words, said once in the whole subtitle, in a
// piece in its language that has an answer.
func TestOddSpeedPlaces(t *testing.T) {
	cues := []Cue{{StartMs: 1000, Text: "One two three four five"}, {StartMs: 5000, Text: "Six seven eight nine"}, {StartMs: 9000, Text: "(DOOR SLAMS) Six seven eight ten"},
		{StartMs: 20000, Text: "So it goes again"}, {StartMs: 40000, Text: "So it goes again"}}
	said := func(lang string, err error, words ...string) WindowText {
		s := Segment{}
		for i, w := range words {
			s.Words = append(s.Words, Word{Word: " " + w, Start: float64(i)})
		}
		return WindowText{BaseMs: 100_000, Err: err, Tr: Transcript{Language: lang, Probability: .98, Words: true, Segments: []Segment{s}}}
	}
	for _, c := range []struct {
		name string
		w    WindowText
		want string
	}{
		{"a line", said("en", nil, "One,", "two", "three", "four", "five."), "0 at 100"},
		{"with a sound before it", said("en", nil, "six", "seven", "eight", "ten"), "2 at 100"},
		{"not from its start", said("en", nil, "two", "three", "four", "five"), ""},
		{"a line said twice", said("en", nil, "so", "it", "goes", "again"), ""},
		{"another language", said("fr", nil, "one", "two", "three", "four"), ""},
		{"no answer", said("en", ErrASR, "one", "two", "three", "four"), ""},
	} {
		said := rateHeard([]WindowText{c.w}, "en")
		seq, grams := rateLines(cues, said)
		got := ""
		rateMatch(said[0], seq, grams, func(cue int, at float64) { got += fmt.Sprintf("%d at %g", cue, at) })
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
