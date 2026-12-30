package plugin

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"whisper-subtitles/internal/media"
)

// A subtitle that translates the original doesn't match a dub worded afresh.
// It is right for whoever watches the original, so its text never gets it
// turned down or scored low. One whose title was made in the language heard
// is still judged by what was heard.
func TestMisfitOtherVersion(t *testing.T) {
	jpn := engTrack()
	jpn.Number, jpn.Language, jpn.Default = 3, "jpn", false
	eng := engTrack()
	commentary := jpn
	commentary.Commentary = true
	for _, tc := range []struct {
		name, made string
		tracks     []media.Track
		want       string // in the reason; "" is turned down
	}{
		{"original beside the dub", "ja", []media.Track{eng, jpn}, "it doesn't follow the English audio that was heard; the title was made in Japanese and the video has that audio too"},
		{"only the dub", "ja", []media.Track{eng}, "the title was made in Japanese, so the subtitle may follow that version"},
		{"Cantonese", "cn", []media.Track{eng}, "the title was made in Cantonese"},
		{"original unknown, another audio", "", []media.Track{eng, jpn}, "the video also has audio in Japanese"},
		{"original unknown, only a commentary", "xx", []media.Track{eng, commentary}, ""},
		{"original unknown, one audio", "", []media.Track{eng}, ""},
		{"a dub beside the English original", "en", []media.Track{eng, jpn}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := misfitRig(t, func(c []Cue) []Cue { return otherLanguage(movedFrom(c, 0.5, 2000)) })
			r.k.turnDown = true
			r.av.tracks, r.ft.made = tc.tracks, tc.made
			out := &syncOutcome{}
			err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
			if !errors.Is(err, errRule) {
				t.Fatalf("got %v", err)
			}
			if r.av.calls != 12 || len(r.ft.syncs) != 0 {
				t.Errorf("%d uploads, want 12; synced %v", r.av.calls, r.ft.syncs)
			}
			s := scoreSync(out.Report)
			if tc.want == "" {
				if len(r.turnDowns()) != 1 || !out.TurnedDown || s.Score != 0 || s.Sure != "high" {
					t.Errorf("turned down %v, score %+v, want turned down and 0: %v", r.turnDowns(), s, err)
				}
				return
			}
			if n := len(r.turnDowns()); n != 0 || out.Misfit {
				t.Errorf("a subtitle for the original was judged by the dub (%d turned down): %v", n, err)
			}
			if !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "wrong language") {
				t.Errorf("reason %q, want %q in it", err, tc.want)
			}
			if !strings.Contains(err.Error(), "its timing couldn't be checked by the voice alone ("+voiceParts+")") {
				t.Errorf("reason %q doesn't say that its timing is unknown", err)
			}
			if s.Sure != "none" || !strings.Contains(s.Why, tc.want) {
				t.Errorf("score %+v, want none, with the reason", s)
			}
			if e := syncEntryFor(r.c, out, err, timeZero); e.Outcome != "left alone" {
				t.Errorf("status entry %+v", e)
			}
		})
	}
}

// Position tags are no words: a subtitle that opens every line with one is
// fixed as without them.
func TestCheckPositionTags(t *testing.T) {
	cues := film(5, filmMs)
	tagged := slices.Clone(cues)
	for i := range tagged {
		tagged[i].Text = `{\an8}` + tagged[i].Text
	}
	r := newRig(t, newFakeAV(cues, 1, 3000), tagged)
	if err := r.run(); err != nil {
		t.Fatal(err)
	}
	if f := r.syncBody(t); abs64(f.OffsetMS-3000) > 100 || len(f.Breaks) > 0 {
		t.Errorf("sent %s", f)
	}
}

// unchangedCues leaves a subtitle or a dub as it is.
func unchangedCues(cues []Cue) []Cue { return cues }

// sayingLines is what a dub says with every fifth line as the subtitle has it.
func sayingLines(dub, lines []Cue) []Cue {
	out := slices.Clone(dub)
	for i := range out {
		for _, l := range lines {
			if i%5 == 0 && abs64(l.StartMs-out[i].StartMs) <= 250 {
				out[i].Text = l.Text
			}
		}
	}
	return out
}

// sayingEarlier is a dub that says the lines in two minutes of its middle with
// the subtitle's words, ms before the rest of it.
func sayingEarlier(dub, lines []Cue, ms int64) []Cue {
	mid := lines[len(lines)/2].StartMs
	in := func(c Cue) bool { return c.StartMs >= mid && c.StartMs < mid+120_000 }
	out := slices.DeleteFunc(slices.Clone(dub), in)
	for _, l := range lines {
		if in(l) {
			l.StartMs, l.EndMs = l.StartMs-ms, l.EndMs-ms
			out = append(out, l)
		}
	}
	slices.SortStableFunc(out, func(a, b Cue) int { return cmp.Compare(a.StartMs, b.StartMs) })
	return out
}

// originalRig is a video whose English dub says other words at the lines'
// times, k*t+b, but for what dub makes of it, beside the Japanese original, whose voice is apart ms from it.
func originalRig(t *testing.T, sub, dub func([]Cue) []Cue, k, b, apart float64) *checkRig {
	t.Helper()
	cues := film(21, filmMs)
	r := newRig(t, newFakeAV(dub(saidAfresh(cues, 5)), k, b), sub(cues))
	jpn := engTrack()
	jpn.Number, jpn.Language, jpn.Default = 3, "jpn", false
	r.av.tracks, r.ft.made = append(r.av.tracks, jpn), "ja"
	r.av.heardOn = map[uint64]map[int64]Transcript{3: {}}
	for _, w := range hearWords(saidAfresh(cues, 8), filmMs, k, b+apart, "ja", 17) {
		r.av.heardOn[3][w.BaseMs] = w.Tr
	}
	r.c.Fetched, r.k.turnDown = true, true
	return r
}

// The timing of a subtitle that follows the original is checked by when
// somebody speaks in the dub, and moved only when the original agrees.
func TestOriginalByVoice(t *testing.T) {
	const ntsc = 24000.0 / 1001
	for _, tc := range []struct {
		name        string
		sub         func([]Cue) []Cue
		k, b, apart float64
		partly      bool // the dub says some of the lines as they are
		earlier     bool // and some in the middle at another time than the rest
		change      func(*checkRig)
		heard       int // pieces in all
		fix         *SyncFix
		want        string // in the reason, or in what the score says
	}{
		{name: "in step", sub: unchangedCues, k: 1, heard: 12, want: "; its lines are mostly in step with the voice, but a part of them can still be off"},
		{name: "a little off", sub: unchangedCues, k: 1, b: 700, heard: 12, want: "; its lines are about 0.7 s early against the voice, too little to fix this way"},
		{name: "early", sub: unchangedCues, k: 1, b: 2500, heard: 16, fix: &SyncFix{OffsetMS: 2500}, want: "; its lines were 2.5 s early against the voice in English and Japanese"},
		{name: "late", sub: unchangedCues, k: 1, b: -3000, heard: 16, fix: &SyncFix{OffsetMS: -3000}, want: " s late against the voice in English and Japanese"},
		{name: "another frame rate", sub: unchangedCues, k: ntsc / 25, b: 1500, heard: 16, fix: &SyncFix{OffsetMS: 1500, FromFPS: 23.976, ToFPS: 25}, want: "; its lines ran at another frame rate than the voice in English and Japanese (23.976 to 25 fps)"},
		{name: "some lines said as they are", sub: unchangedCues, partly: true, k: 1, b: 2500, heard: 20, fix: &SyncFix{OffsetMS: 2500}, want: "against the voice in English and Japanese"},
		{name: "some lines said elsewhere", sub: unchangedCues, earlier: true, k: 1, b: 2500, heard: 12, want: "; its lines are 2.5 s early against the voice in English, but the words that match put them elsewhere, so nothing was changed"},
		{name: "the original elsewhere", sub: unchangedCues, k: 1, b: 2500, apart: 2000, heard: 16, want: "; its lines are 2.5 s early against the voice in English but not in Japanese, so nothing was changed"},
		{name: "no original in the video", sub: unchangedCues, k: 1, b: 2500, heard: 12, change: func(r *checkRig) { r.av.tracks = r.av.tracks[:1] },
			want: "; its lines are 2.5 s early against the voice in English, and the video has no Japanese audio to make sure, so nothing was changed"},
		{name: "a break", sub: func(c []Cue) []Cue { return movedFrom(c, 0.5, 2000) }, k: 1, heard: 12, want: "; its timing couldn't be checked by the voice alone (" + voiceParts + ")"},
		{name: "another film's", sub: func([]Cue) []Cue { return film(99, filmMs) }, k: 1, heard: 12, want: "; its timing couldn't be checked by the voice alone ("},
		{name: "the video is short", sub: unchangedCues, k: 1, heard: 12, change: func(r *checkRig) { r.av.dur = media.ShortMs - 1 }, want: "; the video is too short to check its timing by the voice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dub := unchangedCues
			if tc.partly {
				dub = func(c []Cue) []Cue { return sayingLines(c, film(21, filmMs)) }
			}
			if tc.earlier {
				dub = func(c []Cue) []Cue { return sayingEarlier(c, film(21, filmMs), 2500) }
			}
			r := originalRig(t, tc.sub, dub, tc.k, tc.b, tc.apart)
			if tc.name == "the video is short" {
				r.av.hearAt = func(int64) Transcript { return r.av.heard[media.WindowStarts(filmMs)[3]] }
			}
			if tc.change != nil {
				tc.change(r)
			}
			out := &syncOutcome{}
			err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
			why := ""
			if tc.fix == nil {
				r.noSync(t)
				if !errors.Is(err, errRule) {
					t.Fatalf("got %v", err)
				}
				why = err.Error()
			} else {
				if err != nil {
					t.Fatal(err)
				}
				got := r.syncBody(t)
				if abs64(got.OffsetMS-tc.fix.OffsetMS) > 250 || got.FromFPS != tc.fix.FromFPS || got.ToFPS != tc.fix.ToFPS || len(got.Breaks) != 0 {
					t.Errorf("sent %+v, want about %+v", got, *tc.fix)
				}
				why = scoreSync(out.Report).Why
				if !out.Synced || out.Report.Fix == nil {
					t.Errorf("outcome %+v, report %+v", out, out.Report.Fix)
				}
			}
			if want := strings.TrimPrefix(tc.want, "; "); !strings.Contains(why, want) || !strings.Contains(why, "the title was made in Japanese") {
				t.Errorf("reason %q, want %q in it", why, want)
			}
			// The status page shows a note's first part, so that is the verdict.
			if tc.fix == nil && !strings.HasPrefix(strings.TrimPrefix(why, errRule.Error()+": "), strings.TrimPrefix(tc.want, "; ")) {
				t.Errorf("the note doesn't start with what the voice says: %q", why)
			}
			if r.av.calls != tc.heard {
				t.Errorf("%d pieces heard, want %d", r.av.calls, tc.heard)
			}
			// Its words were compared, so its report is one by words.
			if out.Report.ByVoice || out.Report.Timing != "words" {
				t.Errorf("by voice %t, timing %q", out.Report.ByVoice, out.Report.Timing)
			}
			if s := scoreSync(out.Report); s.Sure != "none" || len(r.turnDowns()) != 0 {
				t.Errorf("score %+v, turned down %v", s, r.turnDowns())
			}
			for i, l := range r.av.langs {
				if want := map[bool]string{true: "en", false: "ja"}[i < 12 || i < tc.heard-voiceOtherPieces]; l != want {
					t.Errorf("piece %d heard as %q, want %q", i+1, l, want)
				}
			}
		})
	}
}

// Nothing is moved on lost pieces, with Check only, or when the file changed.
func TestOriginalByVoiceNotSent(t *testing.T) {
	for name, tc := range map[string]struct {
		lost  int // the piece that is
		only  bool
		want  error
		calls int
	}{
		"the dub's first piece is lost":   {lost: 1, want: errCutOff, calls: 12},
		"a piece of the original is lost": {lost: 14, want: errCutOff, calls: 14},
		"check only":                      {only: true, calls: 16},
	} {
		r := originalRig(t, unchangedCues, unchangedCues, 1, 2500, 0)
		r.k.checkOnly = tc.only
		r.av.onCall = func(n int) error {
			if n == tc.lost {
				return errASRFailed
			}
			return nil
		}
		out := &syncOutcome{}
		err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
		r.noSync(t)
		if !errors.Is(err, tc.want) || r.av.calls != tc.calls || out.CheckOnly != tc.only {
			t.Errorf("%s: %v after %d pieces, check only %t", name, err, r.av.calls, out.CheckOnly)
		}
	}
	// The end is damaged in the file, so another try would hear no more.
	r := originalRig(t, unchangedCues, unchangedCues, 1, 2500, 0)
	r.av.onCall = func(n int) error {
		if n == 11 || n == 12 {
			return media.ErrCorrupt
		}
		return nil
	}
	err := r.k.check(context.Background(), r.c, r.loc)
	r.noSync(t)
	if want := "in English, but 2 of 12 windows couldn't be heard ("; !errors.Is(err, errRule) || !strings.Contains(err.Error(), want) || r.av.calls != 12 {
		t.Errorf("a damaged end: %v after %d pieces, want %q", err, r.av.calls, want)
	}
}

// partlySaid is cues with its first fifth as said and the rest in other
// words, as when a dub and the original's translation agree here and there.
func partlySaid(cues []Cue) []Cue {
	return append(slices.Clone(cues[:len(cues)/5]), otherLanguage(cues)[len(cues)/5:]...)
}

// One that matches just enough lines not to be another film's text is left
// alone for too few of them, and the reason still names the other version.
func TestTooFewOtherVersion(t *testing.T) {
	jpn := engTrack()
	jpn.Number, jpn.Language, jpn.Default = 3, "jpn", false
	const said = "matched lines (need 4); the title was made in Japanese and the video has that audio too, so the subtitle may follow that"
	for _, tc := range []struct {
		made, kind string
		want       bool
	}{{"ja", "", true}, {"en", "", false}, {"ja", "fail", false}} {
		r := misfitRig(t, partlySaid)
		r.k.turnDown = true
		r.av.tracks, r.ft.made, r.ft.kind = append(r.av.tracks, jpn), tc.made, tc.kind
		r.av.heardOn = map[uint64]map[int64]Transcript{3: {}} // no voice there, so no fix
		out := &syncOutcome{}
		err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
		if m := out.Report.Fit.Match; m < integMatch || m >= dubLowMatch {
			t.Fatalf("%.2f of the speech matches, so this doesn't show the case", m)
		}
		if tc.kind == "fail" { // tried again, or it would be scored by those few
			if errors.Is(err, errRule) || !stoppedByLimit(context.Background(), err) {
				t.Errorf("HolyArrs failing: %v, want another try", err)
			}
		} else if !errors.Is(err, errRule) || !strings.Contains(err.Error(), "matched lines (need 4)") || strings.Contains(err.Error(), said) != tc.want {
			t.Errorf("made in %q (%s): %v", tc.made, tc.kind, err)
		}
		if len(r.turnDowns())+len(r.ft.syncs) != 0 {
			t.Errorf("turned down %v, synced %v", r.turnDowns(), r.ft.syncs)
		}
		// Nor is it scored by the few lines that match.
		if s := scoreSync(out.Report); tc.want && (s.Sure != "none" || !strings.Contains(s.Why, "made in Japanese")) {
			t.Errorf("made in %q: score %+v", tc.made, s)
		}
	}
}

// HolyArrs failing at that moment costs a later try, not the subtitle.
func TestMisfitOriginalLanguageUnasked(t *testing.T) {
	r := misfitRig(t, otherLanguage)
	r.k.turnDown = true
	r.ft.kind = "fail"
	err := r.run()
	if len(r.turnDowns()) != 0 || errors.Is(err, errRule) || !stoppedByLimit(context.Background(), err) {
		t.Errorf("turned down %v, want another try: %v", r.turnDowns(), err)
	}
}

// A title HolyArrs no longer has isn't asked for again and again, and its
// subtitle isn't turned down for a language nobody could tell.
func TestMisfitTitleGone(t *testing.T) {
	r := misfitRig(t, otherLanguage)
	r.k.turnDown, r.ft.kind = true, "gone"
	err := r.run()
	if !errors.Is(err, errRule) || stoppedByLimit(context.Background(), err) || !strings.Contains(err.Error(), "HolyArrs can't say which language") {
		t.Errorf("want an end to it, got %v", err)
	}
	if n := len(r.turnDowns()); n != 0 {
		t.Errorf("%d turned down", n)
	}
}

func TestLanguageName(t *testing.T) {
	seen := map[string]string{}
	for n, c := range whisperLanguages {
		if o := seen[c]; o != "" {
			t.Errorf("%s and %s are both %s", n, o, c)
		}
		seen[c] = n
	}
	if a, b := languageName("ja"), languageName("tlh"); a != "Japanese" || b != "tlh" {
		t.Errorf("got %q and %q", a, b)
	}
	if c := languageCode("Mandarin"); c != "zh" {
		t.Errorf("Mandarin is %q", c)
	}
}
