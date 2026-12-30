package plugin

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"whisper-subtitles/internal/media"
)

// japaneseRig is an English subtitle for a video that only has Japanese
// audio, whose voice is at k*t+b of the lines. sub makes the subtitle.
func japaneseRig(t *testing.T, sub func([]Cue) []Cue, k, b float64) *checkRig {
	t.Helper()
	cues := film(21, filmMs)
	av := newFakeAV(nil, 1, 0)
	av.tracks[0].Language = "jpn"
	said := saidAfresh(cues, 5)
	av.heard = nil
	av.hearAt = func(start int64) Transcript {
		r := lcg(uint64(start) + 7)
		return hearWindow(said, start, func(ms int64) (float64, bool) { return k*float64(ms) + b, true }, "ja", &r, true).Tr
	}
	r := newRig(t, av, sub(cues))
	r.ft.made = "ja"
	r.c.Fetched, r.k.turnDown = true, true
	return r
}

// A subtitle in a language the video has no audio in is checked by when
// somebody speaks, and moved only when other places in the video agree.
func TestVoiceAlone(t *testing.T) {
	const ntsc = 24000.0 / 1001
	for _, tc := range []struct {
		name   string
		sub    func([]Cue) []Cue
		k, b   float64
		change func(*checkRig)
		heard  int
		told   string // the language Whisper is told, "" for none until four pieces agree
		fix    *SyncFix
		want   string
		lost   int    // pieces that never came back
		words  string // why none can be compared, "the video has no English audio" when empty
	}{
		{name: "in step", sub: unchangedCues, k: 1, heard: 12, told: "ja", want: "its lines are mostly in step with the voice, but a part of them can still be off"},
		{name: "a little off", sub: unchangedCues, k: 1, b: 700, heard: 12, told: "ja", want: "its lines are about 0.7 s early against the voice, too little to fix this way"},
		{name: "early", sub: unchangedCues, k: 1, b: 2500, heard: 16, told: "ja", fix: &SyncFix{OffsetMS: 2500}, want: "its lines were 2.5 s early against the voice in Japanese"},
		{name: "late", sub: unchangedCues, k: 1, b: -3000, heard: 16, told: "ja", fix: &SyncFix{OffsetMS: -3000}, want: "its lines were 3.0 s late against the voice in Japanese"},
		{name: "another frame rate", sub: unchangedCues, k: ntsc / 25, b: 1500, heard: 16, told: "ja", fix: &SyncFix{OffsetMS: 1500, FromFPS: 23.976, ToFPS: 25}, want: "its lines ran at another frame rate than the voice in Japanese (23.976 to 25 fps)"},
		{name: "a break", sub: func(c []Cue) []Cue { return movedFrom(c, 0.5, 2000) }, k: 1, heard: 12, told: "ja", want: "its timing couldn't be checked by the voice alone (" + voiceParts + ")"},
		{name: "another film's", sub: func([]Cue) []Cue { return film(99, filmMs) }, k: 1, heard: 12, told: "ja", want: "its timing couldn't be checked by the voice alone ("},
		{name: "other places don't agree", sub: unchangedCues, k: 1, b: 2500, heard: 16, told: "ja", want: "its lines are 2.5 s early against the voice in Japanese, but other places in the video don't agree, so nothing was changed",
			change: func(r *checkRig) {
				hear, off := r.av.hearAt, japaneseRig(t, unchangedCues, 1, 5500).av.hearAt
				r.av.hearAt = func(at int64) Transcript {
					if slices.Contains(media.WindowStarts(filmMs), at) {
						return hear(at)
					}
					return off(at)
				}
			}},
		{name: "a short video", sub: unchangedCues, k: 1, b: 2500, heard: 12, told: "ja", fix: &SyncFix{OffsetMS: 2500}, want: "its lines were 2.5 s early against the voice in Japanese",
			change: func(r *checkRig) { r.av.dur = voiceOtherMinMs - 1 }},
		{name: "no tag at all", sub: unchangedCues, k: 1, b: 2500, heard: 16, fix: &SyncFix{OffsetMS: 2500}, want: "its lines were 2.5 s early against the voice in Japanese",
			change: func(r *checkRig) { r.av.tracks[0].Language = "und" }},
		{name: "a second track without a tag", sub: unchangedCues, k: 1, b: 2500, heard: 16, fix: &SyncFix{OffsetMS: 2500}, want: "its lines were 2.5 s early against the voice in Japanese",
			change: func(r *checkRig) {
				second := r.av.tracks[0]
				second.Number, second.Language, second.Default = 3, "", false
				r.av.tracks[0].Language = "und"
				r.av.tracks = append(r.av.tracks, second)
			}, words: "the audio track that was heard is in Japanese and none is tagged English"},
		{name: "a piece is lost", sub: func([]Cue) []Cue { return film(99, filmMs) }, k: 1, heard: 12, told: "ja", want: "its timing couldn't be checked by the voice alone (" + voiceNoPlace + ", and 1 of 12 windows were lost)", lost: 1,
			change: func(r *checkRig) {
				r.av.onCall = func(n int) error {
					if n == 4 {
						return errASRFailed
					}
					return nil
				}
			}},
		{name: "a tag nobody knows", sub: unchangedCues, k: 1, heard: 12, want: "its lines are mostly in step with the voice",
			change: func(r *checkRig) { r.av.tracks[0].Language = "qaa" }},
		{name: "a title nobody knows", sub: unchangedCues, k: 1, heard: 12, told: "ja", want: "its lines are mostly in step with the voice",
			change: func(r *checkRig) { r.ft.made = "" }},
		{name: "Whisper doesn't know the subtitle's language", sub: unchangedCues, k: 1, heard: 12, told: "ja", want: "its lines are mostly in step with the voice",
			change: func(r *checkRig) { r.c.Language = "tlh" }, words: "Whisper doesn't know the subtitle's language (tlh)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := japaneseRig(t, tc.sub, tc.k, tc.b)
			if tc.change != nil {
				tc.change(r)
			}
			out := &syncOutcome{}
			err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
			if out.Report == nil || out.Report.Fit == nil {
				t.Fatalf("no report of it: %v", err)
			}
			why := scoreSync(out.Report).Why
			if tc.fix == nil {
				r.noSync(t)
				if !errors.Is(err, errRule) || !strings.Contains(err.Error(), why) {
					t.Errorf("got %v, the report says %q", err, why)
				}
			} else if err != nil {
				t.Fatal(err)
			} else if got := r.syncBody(t); abs64(got.OffsetMS-tc.fix.OffsetMS) > 250 || got.FromFPS != tc.fix.FromFPS || got.ToFPS != tc.fix.ToFPS || len(got.Breaks) != 0 || !out.Synced {
				t.Errorf("sent %+v, want about %+v", got, *tc.fix)
			}
			// The status page shows a note's first part, so that is the verdict.
			if !strings.HasPrefix(why, tc.want) || !strings.HasSuffix(why, "; "+cmp.Or(tc.words, "the video has no English audio")+", so the words can't be compared") {
				t.Errorf("reason %q, want %q first, and then %q", why, tc.want, tc.words)
			}
			if s := scoreSync(out.Report); s.Sure != "none" || len(r.turnDowns()) != 0 {
				t.Errorf("score %+v, turned down %v", s, r.turnDowns())
			}
			// The pieces heard before a fix are in the report too.
			if rep := out.Report; !rep.ByVoice || rep.Timing != "" || len(rep.Windows) != tc.heard || rep.HeardMs != int64(tc.heard-tc.lost)*media.WindowMs {
				t.Errorf("the report has %d pieces, %d ms heard, timing %q, by voice %t; want %d pieces", len(rep.Windows), rep.HeardMs, rep.Timing, rep.ByVoice, tc.heard)
			}
			open := 0
			if tc.told == "" {
				open = 4
			}
			if r.av.calls != tc.heard || !openFirst(r.av.langs, open, "ja") {
				t.Errorf("%d pieces heard as %q, want %d, the first %d as \"\"", r.av.calls, r.av.langs, tc.heard, open)
			}
		})
	}
}

// A title made in the subtitle's language whose only audio is tagged as
// another may have a wrong tag. Whisper then says what it hears, and when that
// is the subtitle's language its words are compared as usual.
func TestVoiceAloneWrongTag(t *testing.T) {
	cues := film(21, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 2500), cues)
	r.av.tracks[0].Language, r.ft.made = "fin", "en"
	if err := r.run(); err != nil {
		t.Fatal(err)
	}
	if f := r.syncBody(t); abs64(f.OffsetMS-2500) > 100 {
		t.Errorf("sent %+v, want 2500 ms", f)
	}
	if !openFirst(r.av.langs, 4, "en") || strings.Contains(r.log.String(), "voice") {
		t.Errorf("told %q, log %s", r.av.langs, r.log)
	}
}

// Nothing is uploaded for a subtitle the voice can say nothing about.
func TestVoiceAloneNotHeard(t *testing.T) {
	for name, change := range map[string]func(*checkRig){
		"forced":              func(r *checkRig) { r.c.Forced = true },
		"machine translation": func(r *checkRig) { r.c.Machine = true },
		"a short video":       func(r *checkRig) { r.av.dur = media.ShortMs - 1 },
		"only a commentary":   func(r *checkRig) { r.av.tracks[0].Commentary = true },
	} {
		r := japaneseRig(t, unchangedCues, 1, 2500)
		change(r)
		// The reason names the language the audio has.
		if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "jpn") || r.av.calls != 0 {
			t.Errorf("%s: %v after %d pieces", name, err, r.av.calls)
		}
		r.noSync(t)
	}
	r := japaneseRig(t, unchangedCues, 1, 2500)
	r.ft.kind = "fail"
	if err := r.run(); err == nil || errors.Is(err, errRule) || r.av.calls != 0 {
		t.Errorf("HolyArrs failing: %v after %d pieces", err, r.av.calls)
	}
}

// A lost piece costs a later try, not the check, and Check only sends nothing.
func TestVoiceAloneNotSent(t *testing.T) {
	for name, tc := range map[string]struct {
		lost  []int
		only  bool
		want  error
		calls int
	}{
		"the first piece is lost":          {lost: []int{1}, want: errCutOff, calls: 12},
		"the last piece is lost":           {lost: []int{12}, want: errCutOff, calls: 12},
		"two in a row are lost":            {lost: []int{6, 7}, want: errCutOff, calls: 12},
		"too few are left":                 {lost: []int{1, 2, 3, 4, 5, 6}, want: errCutOff, calls: 12},
		"a piece at another place is lost": {lost: []int{14}, want: errCutOff, calls: 14},
		"Whisper gives no answer at one":   {lost: []int{-13}, want: errASRTimeout, calls: 13},
		"check only":                       {only: true, calls: 16},
	} {
		r := japaneseRig(t, unchangedCues, 1, 2500)
		r.k.checkOnly = tc.only
		r.av.onCall = func(n int) error {
			switch {
			case slices.Contains(tc.lost, n):
				return errASRFailed
			case slices.Contains(tc.lost, -n):
				return errASRTimeout
			}
			return nil
		}
		out := &syncOutcome{}
		err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
		r.noSync(t)
		if !errors.Is(err, tc.want) || r.av.calls != tc.calls || out.CheckOnly != tc.only {
			t.Errorf("%s: %v after %d pieces, check only %t", name, err, r.av.calls, out.CheckOnly)
		}
		// Its report says how it was checked, also when that has to be done again.
		if rep := out.Report; rep == nil || !rep.ByVoice || len(rep.Windows) != tc.calls || !strings.Contains(scoreSync(rep).Why, "the words can't be compared") {
			t.Errorf("%s: report %+v", name, rep)
		}
	}
}

// One lost piece between others that were heard leaves no part unheard: it
// costs neither the fix nor a second hearing of all twelve.
func TestVoiceAloneOneLost(t *testing.T) {
	r := japaneseRig(t, unchangedCues, 1, 2500)
	r.av.onCall = func(n int) error {
		if n == 6 {
			return errASRFailed
		}
		return nil
	}
	if err := r.run(); err != nil || r.av.calls != 16 {
		t.Fatalf("%v after %d pieces, want 16", err, r.av.calls)
	}
	if f := r.syncBody(t); abs64(f.OffsetMS-2500) > 300 {
		t.Errorf("sent %+v, want 2500 ms", f)
	}
}

// A place where nobody speaks is passed over for one of the two to spare.
func TestVoiceAloneQuietPlace(t *testing.T) {
	r := japaneseRig(t, unchangedCues, 1, 2500)
	hear, quiet := r.av.hearAt, otherPlaces(filmMs)[1]
	r.av.hearAt = func(at int64) Transcript {
		if at == quiet {
			return Transcript{Language: "ja", Probability: 0.3, Duration: 90}
		}
		return hear(at)
	}
	if err := r.run(); err != nil || r.av.calls != 17 {
		t.Errorf("%v after %d pieces, want 17", err, r.av.calls)
	}
	r.syncBody(t)
}

// What was heard of a video is used again for its next subtitle, as long as
// the file and the track are the same and every piece had an answer.
func TestVoiceAloneHeardBefore(t *testing.T) {
	r := japaneseRig(t, unchangedCues, 1, 0)
	check := func(want int, what string) {
		t.Helper()
		before := r.av.calls
		if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "in step") && what != "a piece lost" {
			t.Errorf("%s: %v", what, err)
		}
		if n := r.av.calls - before; n != want {
			t.Errorf("%s: %d pieces heard, want %d", what, n, want)
		}
	}
	check(12, "the first")
	r.c.Language = "es"
	check(0, "the next")
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(r.loc.Video, later, later); err != nil {
		t.Fatal(err)
	}
	check(12, "the file changed")
	r.av.tracks[0].Number = 9
	check(12, "another track")
	age := func(d time.Duration) {
		t.Helper()
		kept := r.kept(t)
		if len(kept) == 0 {
			t.Fatal("nothing kept")
		}
		for _, p := range kept {
			if err := os.Chtimes(p, time.Time{}, time.Now().Add(-d)); err != nil {
				t.Fatal(err)
			}
		}
	}
	age(heardVideosFor - time.Hour)
	check(0, "most of a day later")
	age(heardVideosFor)
	check(12, "a day later")
	age(-time.Hour)
	check(12, "the clock put back")
	r.k.heard = heardVideos{r.data, r.k.heard.server} // as after a restart
	check(0, "a restart")
	r.k.heard.server = "http://another"
	check(12, "another server")
	r.ft.made = "es"
	check(12, "Whisper isn't told the language")
	check(0, "the next of those")
	for _, p := range r.kept(t) {
		if err := os.WriteFile(p, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check(12, "a damaged file")
	for _, p := range r.kept(t) {
		os.Remove(p)
	}
	r.av.onCall = func(n int) error {
		if n == r.av.calls && n%12 == 1 {
			return errors.New("413 refused")
		}
		return nil
	}
	check(12, "a piece lost")
	r.av.onCall = nil
	check(12, "after a piece lost")
}

// kept is the files of what was heard.
func (r *checkRig) kept(t *testing.T) (out []string) {
	t.Helper()
	ents, err := os.ReadDir(r.k.heard.dir())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		out = append(out, filepath.Join(r.k.heard.dir(), e.Name()))
	}
	return out
}

// The newest are kept, whole, with what their word times were moved by.
func TestHeardVideosKept(t *testing.T) {
	r := japaneseRig(t, unchangedCues, 1, 0)
	hs, bg := heardVideos{t.TempDir(), "http://user:secret@whisper"}, context.Background()
	keep := func(ctx context.Context, n int, wins []WindowText) {
		t.Helper()
		if err := hs.keep(ctx, r.loc.Video, videoState(r.loc.Video), media.Track{Number: uint64(n)}, "ja", "", wins); err != nil {
			t.Fatal(err)
		}
	}
	wins := voiced(film(21, filmMs), 1, 0)
	wins[3].cutMs = 45_000
	const n = heardVideosMax + 2
	for i := range n {
		wins[0].BaseMs = int64(i)
		keep(bg, i, wins)
		p := filepath.Join(hs.dir(), hs.name(r.loc.Video, videoState(r.loc.Video), media.Track{Number: uint64(i)}, "ja"))
		if err := os.Chtimes(p, time.Time{}, time.Now().Add(time.Duration(i-n)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	keep(bg, n, wins[:voiceMinPieces-1]) // too few: not kept
	keep(withWordLead(bg, 0.2), n-1, wins)
	ents, _ := os.ReadDir(hs.dir())
	if len(ents) != heardVideosMax {
		t.Errorf("%d kept, want %d", len(ents), heardVideosMax)
	}
	for i, want := range map[int]bool{0: false, 1: false, 2: true, n - 1: true, n: false} {
		ctx, got := hs.of(bg, r.loc.Video, videoState(r.loc.Video), media.Track{Number: uint64(i)}, "ja", "")
		if (got != nil) != want {
			t.Fatalf("video %d kept: %t, want %t", i, got != nil, want)
		}
		if lead, ok := wordLeadFrom(ctx); ok != (i == n-1) || ok && lead != 0.2 {
			t.Errorf("video %d: lead %v %v", i, lead, ok)
		}
		wins[0].BaseMs = int64(i)
		if want && !reflect.DeepEqual(got, wins) {
			t.Errorf("video %d came back changed", i)
		}
	}
	wins[0].Tr.Segments = append(slices.Clone(wins[0].Tr.Segments), Segment{Start: 1, End: 2, Text: strings.Repeat("a", heardMaxBytes)})
	if err := hs.keep(bg, r.loc.Video, videoState(r.loc.Video), media.Track{Number: 99}, "ja", "", wins); err == nil {
		t.Error("kept however much a server says")
	}
	hs.dataDir = filepath.Join(hs.dir(), ents[0].Name()) // no folder can be made in a file
	if err := hs.keep(bg, r.loc.Video, videoState(r.loc.Video), media.Track{Number: 1}, "ja", "", voiced(film(21, filmMs), 1, 0)); err == nil {
		t.Error("no error when nothing can be written")
	}
}

// What was heard to compare an English subtitle's words serves a Dutch one of
// the same film too, but only when it is of the track the voice check picks.
func TestVoiceAloneHeardForWords(t *testing.T) {
	for _, tc := range []struct {
		name string
		made string
		want int
	}{{"the same track", "en", 0}, {"the original is another track", "ja", 12}} {
		cues := film(21, filmMs)
		r := newRig(t, newFakeAV(cues, 1, 0), cues)
		jpn := engTrack()
		jpn.Number, jpn.Language, jpn.Default = 3, "jpn", false
		r.av.tracks, r.ft.made = append(r.av.tracks, jpn), tc.made
		if err := r.run(); !errors.Is(err, errRule) || r.av.calls < 12 {
			t.Fatalf("%s: the English one: %v after %d pieces", tc.name, err, r.av.calls)
		}
		before := r.av.calls
		r.c.Language = "nl"
		if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "in step with the voice") || r.av.calls-before != tc.want {
			t.Errorf("%s: %v after %d more pieces, want %d", tc.name, err, r.av.calls-before, tc.want)
		}
		r.noSync(t)
	}
}

// In a short video both halves of the pieces have to put it there.
func TestHalvesAgree(t *testing.T) {
	const ms = 22 * 60_000
	cues := film(35, ms)
	at := func(b float64) []WindowText { return hearWords(saidAfresh(cues, 5), ms, 1, b, "en", 31) }
	p := placeByVoice(cues, at(2500))
	if !p.sure || abs64(p.ms-2500) > 250 {
		t.Fatalf("%+v", p)
	}
	mixed := at(2500)
	for i, w := range at(6000) {
		if i%2 == 1 {
			mixed[i] = w
		}
	}
	none := hearWords(saidAfresh(film(99, ms), 5), ms, 1, 0, "en", 31)
	few := slices.Clone(none) // two pieces of each half
	copy(few[4:8], at(2500)[4:8])
	for name, tc := range map[string]struct {
		wins []WindowText
		want bool
	}{
		"both there": {at(2500), true}, "both elsewhere": {at(6000), false},
		"one half elsewhere": {mixed, false}, "another video": {none, false},
		"few pieces there": {few, false},
	} {
		if got := halvesAgree(cues, tc.wins, p); got != tc.want {
			t.Errorf("%s: %t, want %t", name, got, tc.want)
		}
	}
}

func TestOtherPlaces(t *testing.T) {
	for _, ms := range []int64{media.ShortMs, 45 * 60_000, filmMs, 3 * 3600_000} {
		usual, at := media.WindowStarts(ms), otherPlaces(ms)
		if len(at) != voiceOtherPieces+2 {
			t.Fatalf("%d ms: %v", ms, at)
		}
		for _, x := range at {
			if slices.Contains(usual, x) || x < usual[0] || x > usual[len(usual)-1] {
				t.Errorf("%d ms: %d is a usual one or outside: %v", ms, x, usual)
			}
			if ms >= 45*60_000 && slices.ContainsFunc(usual, func(u int64) bool { return abs64(x-u) < media.WindowMs }) {
				t.Errorf("%d ms: the piece at %d was heard in part: %v", ms, x, usual)
			}
		}
	}
}

// Eight pieces of a track without a tag are named Serbian and four Croatian. A
// Croatian subtitle has too few to be fixed by its words, so the voice places it.
func TestVoiceAloneCloseLanguage(t *testing.T) {
	r := japaneseRig(t, unchangedCues, 1, 2500)
	r.av.tracks[0].Language, r.ft.made = "und", "hr"
	hear, at := r.av.hearAt, media.WindowStarts(filmMs)
	r.av.hearAt = func(start int64) Transcript {
		tr := hear(start)
		if tr.Language = "sr"; slices.Index(at, start)%3 == 1 {
			tr.Language = "hr"
		}
		return tr
	}
	r.k.asr = tellingAV{r.av}
	r.c.Language = "hr"
	out, _ := r.checked(t)
	if !out.Synced || abs64(out.Fix.OffsetMS-2500) > 250 || !out.Report.ByVoice {
		t.Errorf("synced %v by %+v, by voice %v, want 2500 ms by the voice", out.Synced, out.Fix, out.Report.ByVoice)
	}
}
