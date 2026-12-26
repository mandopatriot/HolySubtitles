package plugin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"whisper-subtitles/internal/media"
)

// otherTongue is a film in English whose pieces that start after from and
// before to are in French. The server says so as long as it isn't told a
// language, and writes something English down when it is.
type otherTongue struct {
	*fakeAV
	from, to int64
	other    []Cue // what is said there
}

func (a otherTongue) Transcribe(ctx context.Context, path, lang string) (Transcript, error) {
	tr, err := a.fakeAV.Transcribe(ctx, path, lang)
	if err != nil || a.last <= a.from || a.last >= a.to {
		return tr, err
	}
	r := lcg(uint64(a.last) + 3)
	return hearWindow(a.other, a.last, func(ms int64) (float64, bool) { return float64(ms), true }, cmp.Or(lang, "fr"), &r, true).Tr, nil
}

// A film that ends with a song in French, which the English subtitle has no
// lines for. The song is no reason to turn the subtitle down.
func TestEndsInAnotherLanguage(t *testing.T) {
	for _, tag := range []string{"und", "eng"} {
		t.Run(tag, func(t *testing.T) {
			cues, last := film(26, filmMs), media.WindowStarts(filmMs)[11]
			av := newFakeAV(cues, 1, 0)
			av.tracks[0].Language = tag
			r := newRig(t, av, endingAt(cues, last-20_000))
			r.k.asr = otherTongue{av, last - 1, last + 1, otherLanguage(film(77, filmMs))}
			r.k.turnDown, r.c.Fetched = true, true
			out := &syncOutcome{}
			err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
			r.noSync(t)
			if len(r.turnDowns()) != 0 || out.Misfit || !errors.Is(err, errRule) {
				t.Errorf("turned down %v: %v (told %q)", r.turnDowns(), err, av.langs)
			}
		})
	}
}

// A film whose lines change their shift somewhere in a long scene in French. No
// piece hears where, so nothing is sent: a break put anywhere in the scene moves
// lines of it by the wrong shift.
func TestBreakInAnotherLanguage(t *testing.T) {
	for _, tag := range []string{"und", "eng"} {
		t.Run(tag, func(t *testing.T) { breakInAnotherLanguage(t, tag) })
	}
}

func breakInAnotherLanguage(t *testing.T, tag string) {
	cues, at := film(26, filmMs), media.WindowStarts(filmMs)
	from, to := at[5], at[6] // the scene fills what lies between these pieces
	cut := from + media.WindowMs + 60_000
	place := func(ms int64) (float64, bool) {
		if ms < cut {
			return float64(ms) + 2000, true
		}
		return float64(ms) + 6000, true
	}
	hear := func(start int64) Transcript {
		r := lcg(uint64(start) + 7)
		return hearWindow(cues, start, place, "en", &r, true).Tr
	}
	av := newFakeAV(nil, 1, 0)
	av.heard, av.hearAt = nil, hear
	av.tracks[0].Language = tag
	r := newRig(t, av, cues)
	r.k.asr = otherTongue{av, from, to, otherLanguage(film(77, filmMs))}
	err := r.run()
	r.ft.mu.Lock()
	defer r.ft.mu.Unlock()
	if len(r.ft.syncs) == 0 {
		if !errors.Is(err, errRule) {
			t.Errorf("left alone with %v", err)
		}
		return
	}
	var fix SyncFix
	if err := json.Unmarshal([]byte(r.ft.syncs[0]), &fix); err != nil {
		t.Fatal(err)
	}
	wrong := 0
	for _, c := range cues {
		if said, _ := place(c.StartMs); abs64(fixedAt(fix, c.StartMs)-int64(said)) >= fitTolMs {
			wrong++
		}
	}
	t.Errorf("sent %s, which puts %d lines a second or more off; %d pieces, told %q\n%s", fix, wrong, len(av.langs), av.langs, r.log)
}

// A subtitle that really ends early is still turned down, and that costs two
// windows more. A track without a tag is asked without a language anyway.
func TestEndsEarlyAskedAgain(t *testing.T) {
	for _, tag := range []string{"und", "eng"} {
		t.Run(tag, func(t *testing.T) {
			cues := film(26, filmMs)
			av := newFakeAV(cues, 1, 0)
			av.tracks[0].Language = tag
			r := newRig(t, av, cues[:len(cues)/2])
			r.k.turnDown, r.c.Fetched = true, true
			out := &syncOutcome{}
			err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
			if len(r.turnDowns()) != 1 || !out.Misfit {
				t.Errorf("not turned down: %v (told %q)", err, av.langs)
			}
			want := 12
			if tag == "eng" {
				want += 2
				if last := av.langs[len(av.langs)-1]; last != "" {
					t.Errorf("the last window was told %q, want nothing", last)
				}
			}
			if len(av.langs) != want {
				t.Errorf("%d windows, want %d", len(av.langs), want)
			}
		})
	}
}

// A window asked again that gets no answer decides nothing: the check is
// tried again later.
func TestEndsEarlyAskedAgainLost(t *testing.T) {
	cues := film(26, filmMs)
	av := newFakeAV(cues, 1, 0)
	av.tracks[0].Language = "eng"
	av.onCall = func(n int) error {
		if n > 12 {
			return errASRDown
		}
		return nil
	}
	r := newRig(t, av, cues[:len(cues)/2])
	r.k.turnDown, r.c.Fetched = true, true
	err := r.run()
	r.noSync(t)
	if len(r.turnDowns()) != 0 || !errors.Is(err, errCutOff) {
		t.Errorf("turned down %v: %v", r.turnDowns(), err)
	}
}

// untoldAnswer is an otherTongue whose answer to a piece it isn't told a
// language for is err, or without one the same as when it is told English.
type untoldAnswer struct {
	otherTongue
	err error
}

func (a untoldAnswer) Transcribe(ctx context.Context, path, lang string) (Transcript, error) {
	if lang == "" && a.err != nil {
		return Transcript{}, a.err
	}
	return a.otherTongue.Transcribe(ctx, path, cmp.Or(lang, "en"))
}

// A server that refuses the piece asked again says nothing about what is
// spoken there. A break is placed as if it hadn't been asked, and not left
// alone as in a scene nobody speaks in.
func TestBreakAskedAgainRefused(t *testing.T) {
	cues, at := film(26, filmMs), media.WindowStarts(filmMs)
	from, to := at[5], at[6]
	hear := func(start int64) Transcript {
		r := lcg(uint64(start) + 7)
		return hearWindow(cues, start, func(ms int64) (float64, bool) {
			if ms < from+media.WindowMs+60_000 {
				return float64(ms) + 2000, true
			}
			return float64(ms) + 6000, true
		}, "en", &r, true).Tr
	}
	var sent [2][]string
	for i, refused := range []error{nil, fmt.Errorf("%w: HTTP 400", ErrASR)} {
		av := newFakeAV(nil, 1, 0)
		av.heard, av.hearAt = nil, hear
		av.tracks[0].Language = "eng"
		r := newRig(t, av, cues)
		r.k.asr = untoldAnswer{otherTongue{av, from, to, otherLanguage(film(77, filmMs))}, refused}
		err := r.run()
		r.ft.mu.Lock()
		sent[i] = r.ft.syncs
		r.ft.mu.Unlock()
		if len(sent[i]) != 1 {
			t.Errorf("answer %v: %d fixes sent: %v", refused, len(sent[i]), err)
		}
	}
	if !slices.Equal(sent[0], sent[1]) {
		t.Errorf("sent %v, and %v when refused", sent[0], sent[1])
	}
}

// The same at the end of a film: the subtitle isn't turned down for a song
// nobody could name the language of, and a late one still gets its fix.
func TestEndsEarlyAskedAgainRefused(t *testing.T) {
	cues, last := film(26, filmMs), media.WindowStarts(filmMs)[11]
	av := newFakeAV(cues, 1, 2000)
	av.tracks[0].Language = "eng"
	r := newRig(t, av, endingAt(cues, last-20_000))
	r.k.asr = untoldAnswer{otherTongue{av, last - 1, last + 1, otherLanguage(film(77, filmMs))}, fmt.Errorf("%w: HTTP 400", ErrASR)}
	r.k.turnDown, r.c.Fetched = true, true
	err := r.run()
	r.ft.mu.Lock()
	n := len(r.ft.syncs)
	r.ft.mu.Unlock()
	if len(r.turnDowns()) != 0 || n != 1 {
		t.Errorf("turned down %v, %d fixes sent: %v", r.turnDowns(), n, err)
	}
}
