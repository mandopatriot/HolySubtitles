package plugin

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"whisper-subtitles/internal/media"
)

// shortRig checks film(5) as the subtitle of a video of lengthMs, its lines
// said at place.
func shortRig(t *testing.T, lengthMs int64, place func(int64) (float64, bool)) *checkRig {
	t.Helper()
	cues := film(5, lengthMs)
	av := cutAV(cues, place, true, 5)
	av.dur = lengthMs
	return newRig(t, av, cues)
}

// A short video is heard as a longer one is: a subtitle 4 s late all along
// is fixed, and one that is right again near its end is fixed up to there, or
// left alone in a video too short for a part of its own. All 3 minutes of credits left out, a 4:30 video was heard in its
// first 90 s only, twelve times.
func TestCheckShortVideo(t *testing.T) {
	for _, c := range []struct{ dur, change int64 }{{270_000, 200_000}, {450_000, 345_000}, {media.ShortMs - 1000, 800_000}} {
		late := func(ms int64) (float64, bool) { return float64(ms) - 4000, true }
		r := shortRig(t, c.dur, late)
		if err := r.run(); err != nil {
			t.Errorf("%d s video, 4 s late: %v", c.dur/1000, err)
		} else if f := r.syncBody(t); len(f.Breaks) > 0 || abs64(f.OffsetMS+4000) > 40 {
			t.Errorf("%d s video, 4 s late: sent %s", c.dur/1000, f)
		}
		r = shortRig(t, c.dur, func(ms int64) (float64, bool) {
			if ms < c.change {
				return late(ms)
			}
			return float64(ms), true
		})
		err := r.run()
		if c.dur < 450_000 {
			if !errors.Is(err, errRule) {
				t.Errorf("%d s video, right from %d s on: %v", c.dur/1000, c.change/1000, err)
			}
			r.noSync(t)
			continue
		}
		if err != nil {
			t.Fatalf("%d s video, right from %d s on: %v", c.dur/1000, c.change/1000, err)
		}
		f, first := r.syncBody(t), slices.IndexFunc(r.cues, func(cu Cue) bool { return cu.StartMs >= c.change })
		if len(f.Breaks) != 1 || abs64(f.OffsetMS+4000) > 40 || f.Breaks[0].FromMS != r.cues[first].StartMs || abs64(f.Breaks[0].OffsetMS) > 40 {
			t.Errorf("%d s video, right from line %d on: sent %s", c.dur/1000, first, f)
		}
	}
}

// When nothing is heard in the last third, nobody can say that the timing
// holds there. Under 4:12 there are never enough pieces.
func TestCheckShortVideoUnheard(t *testing.T) {
	r := shortRig(t, 450_000, func(ms int64) (float64, bool) { return float64(ms) - 4000, ms < 295_000 })
	if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "too little of this short video was heard") {
		t.Errorf("quiet from 295 s on: %v", err)
	}
	r.noSync(t)
	r = shortRig(t, 240_000, func(ms int64) (float64, bool) { return float64(ms) - 4000, true })
	if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "the video is too short to check") {
		t.Errorf("4 minutes: %v", err)
	}
	r.noSync(t)
	if r.av.calls != 4 {
		t.Errorf("4 minutes: %d uploads, want 4", r.av.calls)
	}
}

// Windows that overlap hear the same lines twice; each counts once.
func TestAnchorsSharedLines(t *testing.T) {
	const dur = 285_000
	cues := film(60, dur)
	wins := plainWindows(cues, dur, asSaid)
	for _, words := range []bool{true, false} {
		seen, per := map[int]int{}, make([]int, len(wins))
		for _, a := range anchorsFor(candidates(cues), wins, trues(len(wins)), 1, words) {
			if w, ok := seen[a.first]; ok {
				t.Errorf("words %v: line %d counts in windows %d and %d", words, a.first, w+1, a.window+1)
			}
			seen[a.first] = a.window
			per[a.window]++
		}
		for w, n := range per {
			if n < fitMinAnchors {
				t.Errorf("words %v: window %d has %d lines of its own", words, w+1, n)
			}
		}
	}
}

// Another episode of the same show: only the opening song is the same, 28 s
// of a 4:45 video that several pieces hear. It makes one piece that agrees,
// not five. The right subtitle is in sync.
func TestFitOnlyTheSongMatches(t *testing.T) {
	const dur = 285_000
	video := film(60, dur)
	song := func(c Cue) bool { return c.StartMs >= 14_000 && c.StartMs < 42_000 }
	var sub []Cue
	for _, c := range film(61, dur) {
		if c.StartMs < 14_000 {
			sub = append(sub, c)
		}
	}
	for _, c := range video {
		if song(c) {
			sub = append(sub, c)
		}
	}
	for _, c := range film(61, dur) {
		if c.StartMs >= 42_000 {
			sub = append(sub, c)
		}
	}
	wins := plainWindows(video, dur, asSaid)
	if r := fitSubtitle(sub, "en", wins); !r.TooFew || r.Usable != 1 {
		t.Errorf("another episode's: %s", r)
	}
	if r := fitSubtitle(video, "en", wins); !strings.Contains(r.Reason, "already in sync") {
		t.Errorf("the right one: %s", r)
	}
}
