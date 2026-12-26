package plugin

import (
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
			r := misfitRig(t, otherLanguage)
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
	const said = "matched lines (need 4); the title was made in Japanese and the video has that audio too, so the subtitle may follow that;"
	for _, tc := range []struct {
		made, kind string
		want       bool
	}{{"ja", "", true}, {"en", "", false}, {"ja", "fail", false}} {
		r := misfitRig(t, partlySaid)
		r.k.turnDown = true
		r.av.tracks, r.ft.made, r.ft.kind = append(r.av.tracks, jpn), tc.made, tc.kind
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
