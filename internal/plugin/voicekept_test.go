package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"whisper-subtitles/internal/media"
)

// Whisper names languages the plugin's own table lacks. A film in one of those
// is timed by the voice like any other.
func TestVoiceAloneAnyLanguage(t *testing.T) {
	for _, l := range []struct{ tag, code string }{{"jpn", "ja"}, {"guj", "gu"}, {"aze", "az"}, {"yor", "yo"}} {
		r := japaneseRig(t, unchangedCues, 1, 2500)
		r.av.tracks[0].Language, r.ft.made = l.tag, l.code
		hear := r.av.hearAt
		r.av.hearAt = func(at int64) Transcript {
			tr := hear(at)
			tr.Language = l.code
			return tr
		}
		if err := r.run(); err != nil {
			t.Errorf("%s: %v after %d pieces", l.tag, err, r.av.calls)
			continue
		}
		if f := r.syncBody(t); abs64(f.OffsetMS-2500) > 250 {
			t.Errorf("%s: sent %+v, want 2500 ms", l.tag, f)
		}
	}
}

// The same goes for an original in such a language beside the dub.
func TestOriginalByVoiceAnyLanguage(t *testing.T) {
	for _, l := range []struct{ tag, code string }{{"jpn", "ja"}, {"guj", "gu"}} {
		r := originalRig(t, unchangedCues, unchangedCues, 1, 2500, 0)
		r.av.tracks[1].Language, r.ft.made = l.tag, l.code
		out := &syncOutcome{}
		if err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc); err != nil {
			t.Errorf("%s: %v", l.tag, err)
			continue
		}
		if f := r.syncBody(t); abs64(f.OffsetMS-2500) > 250 {
			t.Errorf("%s: sent %+v, want 2500 ms", l.tag, f)
		}
	}
}

// A better copy takes the video's place, at the same path, while the old one is
// still being heard. What was heard is of the old copy, whose sound comes 3 s
// later, so it says nothing about a subtitle that is right for the new one.
func TestHeardVideoReplacedMeanwhile(t *testing.T) {
	late := func(c []Cue) []Cue { return movedFrom(c, 0, 3000) }
	for _, dur := range []int64{voiceOtherMinMs - 1, filmMs} {
		r := japaneseRig(t, late, 1, 3000)
		r.av.dur = dur
		r.av.onCall = func(n int) error {
			if n != 6 {
				return nil
			}
			return os.WriteFile(r.loc.Video, []byte("a better copy"), 0o644)
		}
		if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "in step") || r.av.calls != 12 {
			t.Fatalf("%d ms, the old copy: %v after %d pieces", dur, err, r.av.calls)
		}
		r.av.hearAt = japaneseRig(t, unchangedCues, 1, 0).av.hearAt
		writeSRT(t, r.loc.Sub, unchangedCues(film(21, filmMs)))
		r.c.Language = "es"
		err := r.run()
		r.noSync(t)
		if n := r.av.calls - 12; n != 12 || err == nil || !strings.Contains(err.Error(), "in step") {
			t.Errorf("%d ms, the new copy: %v after %d pieces of it, want 12 and in step", dur, err, n)
		}
	}
}

// The better copy comes while the last usual piece is heard. Nothing is synced or
// turned down by what the old copy says, and the check is tried again.
func TestVideoReplacedBeforeTheEnd(t *testing.T) {
	for name, sub := range map[string]func([]Cue) []Cue{"a sync": unchangedCues, "a turn-down": halfway} {
		r := misfitRig(t, sub)
		r.k.turnDown = true
		r.av.onCall = func(n int) error {
			if n != 12 {
				return nil
			}
			return os.WriteFile(r.loc.Video, []byte("a better copy"), 0o644)
		}
		out := &syncOutcome{}
		err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
		if !errors.Is(err, errCutOff) || !strings.Contains(err.Error(), "the video changed") || out.Synced || out.Misfit || len(r.turnDowns()) != 0 {
			t.Errorf("%s: %v, %+v", name, err, out)
		}
		r.noSync(t)
		r.av.onCall = nil
		if out, _ := r.checked(t); out.Synced == out.TurnedDown {
			t.Errorf("%s, tried again: %+v", name, out)
		}
	}
}

// Two of a check's pieces come back without word times, as after a crash of the
// server. For a subtitle in the language heard they count as lost, also when
// they were kept from the check of one in another language.
func TestHeardWithoutWordsKept(t *testing.T) {
	for _, first := range []string{"", "es"} {
		cues := film(21, filmMs)
		r := newRig(t, newFakeAV(cues, 1, -600), cues)
		r.av.tracks[0].Language = "qaa" // a tag nobody knows
		for _, i := range []int{4, 7} {
			at := media.WindowStarts(filmMs)[i]
			tr := r.av.heard[at]
			tr.Words, tr.WordTiming = false, nil
			tr.Segments = append([]Segment(nil), tr.Segments...)
			for j := range tr.Segments {
				tr.Segments[j].Words = nil
			}
			r.av.heard[at] = tr
		}
		if first != "" {
			r.c.Language = first
			if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "against the voice") {
				t.Fatalf("the first: %v", err)
			}
		}
		r.c.Language = "en"
		if err := r.run(); err != nil {
			t.Errorf("after one in %q: %v", first, err)
			continue
		}
		if f := r.syncBody(t); abs64(f.OffsetMS+600) > 100 {
			t.Errorf("after one in %q: sent %+v, want -600 ms", first, f)
		}
	}
}

// What was heard is kept for a day, also when nothing is checked after it.
func TestHeardGoneAfterADay(t *testing.T) {
	r := japaneseRig(t, unchangedCues, 1, 0)
	if err := r.run(); !errors.Is(err, errRule) {
		t.Fatal(err)
	}
	kept := r.kept(t)
	if len(kept) != 1 {
		t.Fatalf("%d files kept, want 1", len(kept))
	}
	if err := os.Chtimes(kept[0], time.Time{}, time.Now().Add(-3*heardVideosFor)); err != nil {
		t.Fatal(err)
	}
	_, parts := dataUsage(r.data)
	for _, p := range parts {
		if p.Name == "Heard in the last day" && p.Bytes != 0 {
			t.Errorf("the status page shows %d bytes heard in the last day, from three days ago", p.Bytes)
		}
	}
}

// A track so big that a piece is 60 s and not 90, on a server that doesn't say
// how much it heard. Nobody is taken to be silent in the 30 s nobody heard.
func TestVoiceAloneShortPieces(t *testing.T) {
	const ms = 60_000
	r := japaneseRig(t, unchangedCues, 1, 2500)
	r.av.tracks[0].BPS = uploadCapBytes * 8 * 1000 / ms
	hear := r.av.hearAt
	r.av.hearAt = func(at int64) Transcript {
		tr := hear(at)
		tr.Duration = 0
		for i, s := range tr.Segments {
			if s.End*1000 > ms {
				tr.Segments = tr.Segments[:i]
				break
			}
		}
		return tr
	}
	out := &syncOutcome{}
	if err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc); err != nil {
		t.Fatal(err)
	}
	if f := r.syncBody(t); abs64(f.OffsetMS-2500) > 250 {
		t.Errorf("sent %+v, want 2500 ms", f)
	}
	if n := int64(len(out.Report.Windows)); out.Report.HeardMs != n*ms {
		t.Errorf("the report says %d s were heard in %d pieces of 60 s", out.Report.HeardMs/1000, n)
	}
}

// Every language Whisper has is one a track's tag and an answer are read as.
// Cantonese is read as Chinese, as in HolyArrs.
func TestBaseLanguageOfWhisper(t *testing.T) {
	for name, code := range whisperLanguages {
		want := code
		if code == "yue" {
			want = "zh"
		}
		if got := media.BaseLanguage(code); got != want {
			t.Errorf("%s: %q is read as %q, want %q", name, code, got, want)
		}
	}
	if n := len(whisperLanguages); n != 100 {
		t.Errorf("%d languages, Whisper has 100", n)
	}
}

// A piece that names such a language speaks against telling the server another.
func TestAgreedLangAnyLanguage(t *testing.T) {
	said := []Segment{{Text: "Hello."}}
	in := func(l string) WindowText {
		return WindowText{Tr: Transcript{Language: l, Probability: 0.98, Segments: said}}
	}
	for _, other := range []string{"fr", "yo", "be", "haw", "ku"} {
		if got := agreedLang([]WindowText{in("en"), in(other), in("en"), in("en"), in("en")}); got != "" {
			t.Errorf("four pieces in English and one in %q: told %q, want nothing", other, got)
		}
	}
}

// checked is one check's outcome and the pieces it sent.
func (r *checkRig) checked(t *testing.T) (*syncOutcome, int) {
	t.Helper()
	out, before := &syncOutcome{}, r.av.calls
	if err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc); err != nil && !errors.Is(err, errRule) {
		t.Fatal(err)
	}
	return out, r.av.calls - before
}

// The next check of the words in a subtitle of the same video, or a sync after
// a look, goes by the pieces heard for the one before, and ends as it does when
// the video is heard. The same check made again hears it anew.
func TestHeardForWords(t *testing.T) {
	cues := film(21, filmMs)
	for name, tag := range map[string]string{"a tagged track": "eng", "one without a tag": ""} {
		rig := func(off float64) *checkRig {
			r := newRig(t, newFakeAV(cues, 1, off), cues)
			r.av.tracks[0].Language = tag
			return r
		}
		fresh, usual := rig(-600).checked(t)
		if !fresh.Synced || usual != 12 || fresh.kept {
			t.Fatalf("%s, heard: synced %v after %d pieces", name, fresh.Synced, usual)
		}
		r := rig(-600)
		r.k.checkOnly = true
		for _, again := range []string{"the first look", "the same look again"} {
			if out, n := r.checked(t); n != 12 || out.kept || !out.CheckOnly {
				t.Errorf("%s, %s: %d pieces, want 12", name, again, n)
			}
		}
		r.k.checkOnly = false
		out, n := r.checked(t)
		if n != 0 || !out.kept || !out.Synced || !reflect.DeepEqual(out.Fix, fresh.Fix) || !reflect.DeepEqual(out.Report, asKept(fresh.Report)) {
			t.Errorf("%s, the sync after it: %d pieces, %+v, want none and %+v", name, n, out.Fix, fresh.Fix)
		}

		// Another subtitle of the video, then the first one again.
		r = rig(0)
		r.checked(t)
		was, err := os.ReadFile(r.loc.Sub)
		if err != nil {
			t.Fatal(err)
		}
		writeSRT(t, r.loc.Sub, movedFrom(cues, 0, 1500))
		if out, n := r.checked(t); n != 0 || !out.Synced || abs64(out.Fix.OffsetMS+1500) > 100 {
			t.Errorf("%s, another subtitle: %d pieces, synced %v by %+v", name, n, out.Synced, out.Fix)
		}
		if err := os.WriteFile(r.loc.Sub, was, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, n := r.checked(t); n != 12 {
			t.Errorf("%s, the first subtitle again: %d pieces, want 12", name, n)
		}
	}
}

// asKept is rep as a check by kept pieces has it.
func asKept(rep *syncReport) *syncReport {
	r := *rep
	r.Kept = true
	return &r
}

// The refresh list doesn't turn a subtitle down by a report of kept pieces, and
// asks for another check. That one has to hear the video, also when several
// subtitles of it are checked in turn, and when the only track has another
// language's tag than what is said in it.
func TestHeardAgainAfterKept(t *testing.T) {
	for _, tag := range []string{"eng", "", "jpn"} {
		r := newRig(t, newFakeAV(film(5, filmMs), 1, 0), film(21, filmMs))
		r.av.tracks[0].Language, r.c.Fetched = tag, true
		round := func() (kept []bool) {
			for ms := range int64(3) { // three subtitles of the video, none of what is said in it
				writeSRT(t, r.loc.Sub, movedFrom(film(21, filmMs), 0, 40*ms))
				out, n := r.checked(t)
				if out.Report == nil || out.Report.Kept != (n == 0) || out.Misfit != (tag != "jpn") || out.TurnedDown {
					t.Fatalf("tag %q: %d pieces, %+v", tag, n, out)
				}
				kept = append(kept, out.Report.Kept)
			}
			return kept
		}
		if kept := round(); !slices.Equal(kept, []bool{false, true, true}) {
			t.Errorf("tag %q, at first: by kept ones %v", tag, kept)
		}
		again := round()
		if tag == "jpn" { // the first was only heard for its voice so far
			again = round()
		}
		if slices.Contains(again, true) {
			t.Errorf("tag %q, checked again: by kept ones %v", tag, again)
		}
	}
}

// A subtitle checked by kept pieces with Check only on is asked to be checked
// again. That one hears the video, also once Check only is off, and the other
// way round. A sync that a look found goes by them.
func TestHeardAgainAfterCheckOnly(t *testing.T) {
	for _, look := range []bool{true, false} {
		r := newRig(t, newFakeAV(film(5, filmMs), 1, 0), film(21, filmMs))
		r.c.Fetched, r.k.checkOnly = true, look
		for i, want := range []bool{false, true, false} {
			if i < 2 { // two subtitles of the video, then the second one again
				writeSRT(t, r.loc.Sub, movedFrom(film(21, filmMs), 0, int64(40*i)))
			} else {
				r.k.checkOnly = !look
			}
			if out, n := r.checked(t); out.Report.Kept != want || !out.Misfit || n > 0 == want {
				t.Errorf("Check only %v, check %d: %d pieces, kept %v", look, i+1, n, out.Report.Kept)
			}
		}
	}
	cues := film(21, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 0), cues)
	r.k.checkOnly = true
	r.checked(t)
	writeSRT(t, r.loc.Sub, movedFrom(cues, 0, 1500))
	if out, n := r.checked(t); n != 0 || !out.CheckOnly {
		t.Errorf("the look: %d pieces, %+v", n, out)
	}
	r.k.checkOnly = false
	if out, n := r.checked(t); n != 0 || !out.Synced {
		t.Errorf("the sync after it: %d pieces, synced %v", n, out.Synced)
	}
}

// A check by kept pieces that was cut off goes by them again.
func TestHeardKeptAfterCutOff(t *testing.T) {
	cues := film(21, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 0), cues)
	r.k.checkOnly = true
	r.checked(t)
	writeSRT(t, r.loc.Sub, movedFrom(cues, 0.5, 4000)) // a break needs further pieces
	r.av.onCall = func(int) error { return errASRLost }
	if err := r.run(); !errors.Is(err, errCutOff) {
		t.Fatalf("cut off: %v", err)
	}
	r.av.onCall = nil
	if out, n := r.checked(t); !out.kept || n >= 12 || !out.CheckOnly {
		t.Errorf("the next try: %d pieces, %+v", n, out)
	}
	if out, _ := r.checked(t); out.kept {
		t.Error("checked again after it ended: by kept ones")
	}
}

// The server heard another film's words, as with a broken model, and a look
// kept them. No subtitle is turned down by them, or said to be: the video is heard
// for it first, and what that hears decides. Nothing does while the server is
// away, and the next try doesn't go by the kept ones either.
func TestHeardNeverTurnsDown(t *testing.T) {
	for _, c := range []struct {
		name              string
		still, look, away bool // still heard so; Check only; the server is away at first
	}{{name: "heard right by now"}, {name: "a look, heard right by now", look: true}, {name: "still heard so", still: true}, {name: "a look, still heard so", still: true, look: true}, {name: "the server away, then heard right", away: true}} {
		r := misfitRig(t, unchangedCues)
		r.k.turnDown = true
		right := r.av.heard
		r.av.heard = newFakeAV(film(5, filmMs), 1, 2500).heard
		r.k.checkOnly = true
		if out, _ := r.checked(t); !out.WouldTurnDown || out.kept {
			t.Fatalf("%s: the first: %+v", c.name, out)
		}
		if !c.still {
			r.av.heard = right
		}
		writeSRT(t, r.loc.Sub, movedFrom(film(21, filmMs), 0, 40)) // the next one HolyArrs fetched
		r.k.checkOnly = c.look
		if c.away {
			r.av.onCall = func(int) error { return errASRLost }
			out, before := &syncOutcome{}, r.av.calls
			if err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc); !errors.Is(err, errCutOff) || r.av.calls == before || out.Misfit || out.WouldTurnDown || len(r.turnDowns()) != 0 {
				t.Errorf("%s: %v after %d pieces, %+v", c.name, err, r.av.calls-before, out)
			}
			r.av.onCall = nil
		}
		out, n := r.checked(t)
		if n < 12 || out.kept || out.Misfit != c.still {
			t.Errorf("%s: %d pieces, by kept ones %v, misfit %v", c.name, n, out.kept, out.Misfit)
		}
		if down := len(r.turnDowns()); down != map[bool]int{true: 1}[c.still && !c.look] || out.WouldTurnDown != (c.still && c.look) || out.Synced != (!c.still && !c.look) {
			t.Errorf("%s: turned down %d times, %+v", c.name, down, out)
		}
	}
}

// A use doesn't make the kept pieces younger.
func TestHeardStaysADay(t *testing.T) {
	r := newRig(t, newFakeAV(film(21, filmMs), 1, 0), film(21, filmMs))
	r.k.checkOnly = true
	r.checked(t)
	at := time.Now().Add(time.Hour - heardVideosFor)
	for _, p := range r.kept(t) {
		if err := os.Chtimes(p, time.Time{}, at); err != nil {
			t.Fatal(err)
		}
	}
	r.k.checkOnly = false
	if _, n := r.checked(t); n != 0 {
		t.Fatalf("%d pieces, want none", n)
	}
	for _, p := range r.kept(t) {
		if fi, err := os.Stat(p); err != nil || fi.ModTime().Sub(at).Abs() > time.Second {
			t.Errorf("used an hour before its end, it is from %v: %v", fi.ModTime(), err)
		}
	}
}

// A piece where the track has no audio is that for the next check too, not one
// where nothing was said.
func TestHeardNoAudioKept(t *testing.T) {
	cues := film(39, filmMs)
	rig := func() *checkRig {
		r := newRig(t, newFakeAV(cues, 1, 2500), cues)
		r.k.open = func(string) (video, io.Closer, error) {
			return endsEarly{r.av, media.WindowStarts(filmMs)[9]}, io.NopCloser(nil), nil
		}
		return r
	}
	fresh, _ := rig().checked(t)
	r := rig()
	r.k.checkOnly = true
	r.checked(t)
	r.k.checkOnly = false
	if out, n := r.checked(t); n != 0 || !reflect.DeepEqual(out.Report, asKept(fresh.Report)) {
		t.Errorf("%d pieces; the report is\n%+v, want\n%+v", n, out.Report, fresh.Report)
	}
}

// Both that note a use and that keep a hearing wait for each other: what one read
// must not be written over the other's note.
func TestHeardNotesWait(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Film.mkv")
	touch(t, path)
	hs, track, state := heardVideos{t.TempDir(), "http://whisper"}, media.Track{Number: 1}, videoState(path)
	wins := voiced(film(5, filmMs), 1, 0)
	ctx := context.Background()
	if err := hs.keep(ctx, path, state, track, "en", "", wins); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func() error{
		"keep": func() error { return hs.keep(ctx, path, state, track, "en", "a", wins) },
		"used": func() error { return hs.used(path, state, track, "en", "b") },
	} {
		done := make(chan error, 1)
		heardMu.Lock()
		go func() { done <- f() }()
		select {
		case <-done:
			heardMu.Unlock()
			t.Errorf("%s didn't wait", name)
			continue
		case <-time.After(300 * time.Millisecond):
		}
		heardMu.Unlock()
		if err := <-done; err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, kept := hs.of(ctx, path, state, track, "en", "a"); kept != nil {
		t.Error("the first use is lost")
	}
	if _, kept := hs.of(ctx, path, state, track, "en", "b"); kept != nil {
		t.Error("the second use is lost")
	}
	if _, kept := hs.of(ctx, path, state, track, "en", "c"); kept == nil {
		t.Error("nothing is kept")
	}
}

// Checks of one video that end at the same moment all leave their note.
func TestHeardNotesTogether(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Film.mkv")
	touch(t, path)
	hs, track, state := heardVideos{dir, "http://whisper"}, media.Track{Number: 1}, videoState(path)
	name := hs.name(path, state, track, "en")
	if err := os.MkdirAll(hs.dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(hs.dir(), name, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	const checks = 40
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range checks {
		wg.Go(func() {
			<-start
			if err := hs.used(path, state, track, "en", fmt.Sprint(i)); err != nil {
				t.Error(err)
			}
		})
	}
	close(start)
	wg.Wait()
	var h heardVideo
	b, err := os.ReadFile(filepath.Join(hs.dir(), name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &h); err != nil || len(h.Used) != checks {
		t.Errorf("%d of %d checks noted, %v", len(h.Used), checks, err)
	}
}
