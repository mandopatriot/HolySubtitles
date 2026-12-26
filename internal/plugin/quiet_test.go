package plugin

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"whisper-subtitles/internal/media"
)

// quietFilm is a film with little speech: every line is said in one of
// scenes, in minutes of the video. at is where a line of the subtitle is
// said. The usual windows start about 7.5 minutes apart, from 3.8 minutes on.
func quietFilm(t *testing.T, seed uint64, at func(ms int64) (float64, bool), scenes ...[2]float64) *checkRig {
	t.Helper()
	var cues []Cue
	for _, c := range film(seed, filmMs) {
		v, _ := at(c.StartMs)
		for _, s := range scenes {
			if v >= s[0]*60_000 && v < s[1]*60_000 {
				cues = append(cues, c)
			}
		}
	}
	return breakRig(t, cues, at, true, seed)
}

var (
	// heardScenes are where four of the usual windows are.
	heardScenes = [][2]float64{{11, 13}, {33.5, 35.7}, {48.8, 50.8}, {79, 81}}
	// missedScenes are where none is.
	missedScenes = [][2]float64{{14, 17.9}, {21, 25}, {38.5, 40.9}}
	quietScenes  = append(append([][2]float64(nil), heardScenes...), missedScenes...)
)

func shiftBy(k, b float64) func(int64) (float64, bool) {
	return func(ms int64) (float64, bool) { return k*float64(ms) + b, true }
}

// Four usual windows agree, one too few (two for a frame-rate change): a few
// more are heard where the subtitle has lines, wherever it is shifted to, and
// the check stops at the one that makes enough.
func TestCheckQuietFilm(t *testing.T) {
	for _, c := range []struct {
		name     string
		k, b     float64
		from, to float64
		uploads  int
	}{
		{"late", 1, -2500, 0, 0, 13},
		{"minutes early", 1, 300_000, 0, 0, 13},
		{"another frame rate", 25 / (24000.0 / 1001), 800, 25, 23.976, 14},
	} {
		r := quietFilm(t, 91, shiftBy(c.k, c.b), quietScenes...)
		if err := r.run(); err != nil {
			t.Errorf("%s: %v\n%s", c.name, err, r.log)
			continue
		}
		if f := r.syncBody(t); math.Abs(float64(f.OffsetMS)-c.b) > 40 || f.FromFPS != c.from || f.ToFPS != c.to || len(f.Breaks) != 0 {
			t.Errorf("%s: sent %s", c.name, f)
		}
		if r.av.calls != c.uploads {
			t.Errorf("%s: %d uploads, want %d\n%s", c.name, r.av.calls, c.uploads, r.log)
		}
		r.noWindowFiles(t)
	}
}

// One usual window reads another shift, as a misheard one does, and the two
// windows heard around it make out nothing. Four of five agree: still one
// too few, and one more settles it.
func TestCheckQuietFilmOneOff(t *testing.T) {
	at := func(ms int64) (float64, bool) {
		if v := float64(ms) + 2500; v >= 56.4*60_000 && v < 58.3*60_000 {
			return v + 3000, true
		}
		return float64(ms) + 2500, true
	}
	r := quietFilm(t, 92, at, append([][2]float64{{56.4, 58.3}, missedScenes[0], missedScenes[1]}, heardScenes...)...)
	if err := r.run(); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	if f := r.syncBody(t); math.Abs(float64(f.OffsetMS)-2500) > 40 || len(f.Breaks) != 0 || r.av.calls != 15 {
		t.Errorf("sent %s after %d uploads, want +2500 ms after 15\n%s", f, r.av.calls, r.log)
	}
}

// One further window at another shift ends it, though it leaves four of five
// agreeing: that part of the film may need another fix. Nothing is sent.
func TestCheckQuietFilmContradicted(t *testing.T) {
	at := func(ms int64) (float64, bool) {
		v := float64(ms) + 2500
		if v >= 21*60_000 && v < 25*60_000 {
			v += 4000
		}
		return v, true
	}
	r := quietFilm(t, 93, at, append([][2]float64{missedScenes[1], missedScenes[2]}, heardScenes...)...)
	if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "only 4 of 5 usable windows agree") {
		t.Errorf("%v\n%s", err, r.log)
	}
	if r.noSync(t); r.av.calls != 13 {
		t.Errorf("%d uploads, want 13\n%s", r.av.calls, r.log)
	}
}

// Where Whisper makes out nothing in the lines, four more are heard at most.
func TestCheckQuietFilmMisheard(t *testing.T) {
	at := func(ms int64) (float64, bool) {
		v := float64(ms) + 2500
		for _, s := range missedScenes {
			if v >= s[0]*60_000 && v < s[1]*60_000 {
				return v, false
			}
		}
		return v, true
	}
	r := quietFilm(t, 94, at, quietScenes...)
	if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "only 4 of 4 usable windows agree") {
		t.Errorf("%v\n%s", err, r.log)
	}
	if r.noSync(t); r.av.calls != 16 {
		t.Errorf("%d uploads, want 16\n%s", r.av.calls, r.log)
	}
	for i, a := range r.av.extract {
		for _, b := range r.av.extract[:i] {
			if abs64(a.start-b.start) < media.WindowMs {
				t.Errorf("windows at %d and %d overlap", b.start, a.start)
			}
		}
	}
}

// Windows lost on the way are tried again later, with no more heard now.
func TestCheckQuietFilmLost(t *testing.T) {
	for _, lost := range []int{3, 13} { // a usual one, and the first further one
		r := quietFilm(t, 95, shiftBy(1, 2500), quietScenes...)
		r.av.onCall = func(n int) error {
			if n == lost {
				return fmt.Errorf("%w: reset", errASRLost)
			}
			return nil
		}
		if err := r.run(); !errors.Is(err, errCutOff) {
			t.Errorf("upload %d lost: %v\n%s", lost, err, r.log)
		}
		if r.noSync(t); r.av.calls != max(12, lost) {
			t.Errorf("upload %d lost: %d uploads", lost, r.av.calls)
		}
	}
}

// A further window back without word timings is lost too: were it counted,
// the whole subtitle would be timed by phrases.
func TestCheckQuietFilmWithoutWords(t *testing.T) {
	usual := map[int64]bool{}
	for _, st := range media.WindowStarts(filmMs) {
		usual[st] = true
	}
	r := quietFilm(t, 95, shiftBy(1, 2500), quietScenes...)
	hear := r.av.hearAt
	r.av.hearAt = func(st int64) Transcript {
		tr := hear(st)
		if !usual[st] {
			tr = noWords(tr)
		}
		return tr
	}
	if err := r.run(); !errors.Is(err, errCutOff) || errors.Is(err, errRule) {
		t.Errorf("%v\n%s", err, r.log)
	}
	if r.noSync(t); r.av.calls != 13 {
		t.Errorf("%d uploads, want 13\n%s", r.av.calls, r.log)
	}
}

// Where a further window goes, and when none does.
func TestQuietStart(t *testing.T) {
	wins := make([]WindowText, 12)
	for i, st := range media.WindowStarts(filmMs) {
		wins[i].BaseMs = st
	}
	nan := math.NaN()
	lines := func(everyMs int64, text string, minutes ...float64) (cues []Cue) {
		for i := 0; i < len(minutes); i += 2 {
			for ms := minutes[i] * 60_000; ms < minutes[i+1]*60_000; ms += float64(everyMs) {
				cues = append(cues, Cue{StartMs: int64(ms), EndMs: int64(ms) + 2000, Text: text})
			}
		}
		return cues
	}
	const said = "four words are said"
	// Windows 2, 5, 7 and 11 agree, 8 doesn't.
	agree := anchorsAt(nan, 0, nan, nan, 0, nan, 0, 9000, nan, nan, 0, nan)
	fit := FitResult{TooFew: true, Usable: 5, Inliers: 4, FitAfter: 0.8, anchors: agree}
	at := func(min float64) int64 { return int64(min*60_000) - saidSlackMs }
	for _, c := range []struct {
		name string
		cues []Cue
		r    func(*FitResult)
		want int64 // -1 for none
	}{
		{"the stretch with the most lines, not its fullest place", append(lines(3000, said, 41, 41.45), lines(5000, said, 60, 63, 66, 68)...), nil, at(60)},
		{"in it the place with the most lines", append(lines(8000, said, 59, 63), lines(4000, said, 66, 68)...), nil, at(66)},
		{"past a window that doesn't agree", lines(5000, said, 53, 55), nil, at(53)},
		{"before the first", lines(5000, said, 1, 3), nil, at(1)},
		{"up to the end of the last", lines(5000, said, 82, 84, 89, 95), nil, at(82)},
		{"clear of the windows heard", lines(5000, said, 55.3, 60), nil, at(58.13)},
		{"at the shift heard", lines(5000, said, 62, 64), func(r *FitResult) {
			r.OffsetMs, r.anchors = 300_000, anchorsAt(nan, 300_000, nan, nan, 300_000, nan, 300_000, nan, nan, nan, 300_000, nan)
		}, at(67)},
		{"after the frame-rate change", lines(5000, said, 60, 62), func(r *FitResult) { r.FromFPS, r.ToFPS = 25, 24 }, at(62.5)},
		{"too few lines everywhere", lines(12_000, said, 59, 63), nil, -1},
		{"too few words to match", lines(5000, "two words", 59, 63), nil, -1},
		{"no place clear of the windows", lines(5000, said, 11, 12.7), nil, -1},
		{"enough agree", lines(5000, said, 59, 63), func(r *FitResult) { r.TooFew = false }, -1},
		{"two agree", lines(5000, said, 59, 63), func(r *FitResult) { r.Usable, r.Inliers = 2, 2 }, -1},
		{"three of five agree", lines(5000, said, 59, 63), func(r *FitResult) { r.Inliers = 3 }, -1},
		{"most lines fit no shift", lines(5000, said, 59, 63), func(r *FitResult) { r.FitAfter = 0.59 }, -1},
		{"two parts", lines(5000, said, 59, 63), func(r *FitResult) { r.Segments = make([]fitSegment, 2) }, -1},
	} {
		r := fit
		if c.r != nil {
			c.r(&r)
		}
		st, ok := quietStart(r, c.cues, wins, media.WindowMs)
		if ok != (c.want >= 0) || ok && abs64(st-c.want) > 5000 {
			t.Errorf("%s: %d %v, want %d", c.name, st, ok, c.want)
		}
	}
}
