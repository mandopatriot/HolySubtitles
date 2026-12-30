package plugin

import (
	"context"
	"errors"
	"os"
	"strings"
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
