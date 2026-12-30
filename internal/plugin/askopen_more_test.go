package plugin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"whisper-subtitles/internal/media"
)

// answerAV answers some pieces its own way: answer gets the piece's start and
// the language the server is told, and says no for a piece it leaves alone.
type answerAV struct {
	*fakeAV
	answer func(start int64, lang string) (tr Transcript, err error, ok bool)
}

func (a answerAV) Transcribe(ctx context.Context, path, lang string) (Transcript, error) {
	tr, err := a.fakeAV.Transcribe(ctx, path, lang)
	if err == nil {
		if own, err, ok := a.answer(a.last, lang); ok {
			return own, err
		}
	}
	return tr, err
}

// said is an answer with n words in one stretch a few seconds in.
func said(lang string, prob float64, n int, words bool) Transcript {
	s := Segment{Start: 10, End: 60}
	for i := range n {
		s.Text += otherVocab[i%len(otherVocab)] + " "
	}
	tr := Transcript{Language: lang, Probability: prob, Duration: 90, Segments: []Segment{s}, Words: words}
	if words {
		tr.WordTiming = ptr("asr")
	}
	return tr
}

// Lines a little early are left alone, also when the window at an end reads
// the other way: that window backs no shift for all the others.
func TestEarlyLinesStayWithAnOddEnd(t *testing.T) {
	cues := film(43, filmMs)
	for _, odd := range []int{0, 11} {
		wins := hearWords(cues, filmMs, 1, 600, "en", 43)
		wins[odd] = hearWords(cues, filmMs, 1, -450, "en", 43)[odd]
		if r := fitSubtitle(cues, "en", wins); r.Sync || !r.inSync {
			t.Errorf("window %d: %s", odd+1, r)
		}
	}
}

// The scene in another language again, where the shift changes by more than
// one piece holds: no piece has five of its lines at both shifts, but all of
// them together do.
func TestLongBreakInAnotherLanguage(t *testing.T) {
	for _, c := range []struct {
		prob  float64
		music int // the question that gets "la"
	}{{0.98, 0}, {1, 0}, {1, 2}} { // 1: a server that can't say how sure it is
		untold := 0
		cues, at := film(26, filmMs), media.WindowStarts(filmMs)
		from, to := at[5], at[6]
		cut := from + media.WindowMs + 60_000
		av := newFakeAV(nil, 1, 0)
		av.heard, av.hearAt = nil, func(start int64) Transcript {
			r := lcg(uint64(start) + 7)
			return hearWindow(cues, start, func(ms int64) (float64, bool) {
				if ms < cut {
					return float64(ms) + 2000, true
				}
				return float64(ms) + 122_000, true
			}, "en", &r, true).Tr
		}
		r := newRig(t, av, cues)
		french := otherLanguage(film(77, filmMs))
		r.k.asr = answerAV{av, func(start int64, lang string) (Transcript, error, bool) {
			if start <= from || start >= to {
				return Transcript{}, nil, false
			}
			x := lcg(uint64(start) + 3)
			tr := hearWindow(french, start, func(ms int64) (float64, bool) { return float64(ms), true }, "fr", &x, true).Tr
			tr.Probability = c.prob
			if lang != "" {
				tr.Language, tr.Probability = lang, 1
			} else if untold++; untold == c.music {
				tr.Language = "la"
			}
			return tr, nil, true
		}}
		err := r.run()
		r.noSync(t)
		if err == nil || !strings.Contains(err.Error(), "nobody was heard saying") {
			t.Errorf("%+v: %v, told %q\n%s", c, err, av.langs, r.log)
		}
	}
}

// The same scene, with what the video has more in the film's own language. A
// piece in there holds lines at both shifts, so it is asked first, and says
// nothing about the scene around it: the other pieces still have to be asked.
func TestLongBreakAddedPartInFilmsLanguage(t *testing.T) {
	for _, c := range []struct {
		first       int // the piece the scene comes after
		into, added int64
		prob        float64    // what the server says of any language it finds
		bits        [][2]int64 // more in the film's own language, within the scene
	}{
		{5, 100_000, 120_000, 0.98, nil}, {5, 60_000, 120_000, 0.98, nil}, {5, 60_000, 180_000, 0.98, nil}, {5, 100_000, 180_000, 0.98, nil},
		{4, 240_000, 240_000, 0.98, nil}, // the four pieces with the most lines lie in the added part
		// Two pieces have to name the scene's language: those with the most
		// lines are asked first, wherever the added part was heard.
		{5, 30_000, 210_000, 1, [][2]int64{{290_000, 300_000}, {460_000, 510_000}}},
		{5, 60_000, 110_000, 1, [][2]int64{{290_000, 350_000}, {100_000, 140_000}}},
		{5, 60_000, 180_000, 1, nil},
	} {
		cues, at := film(26, filmMs), media.WindowStarts(filmMs)
		from, to := at[c.first], at[6]
		cut := from + media.WindowMs + c.into
		added := func(ms int64) bool { return ms >= cut+2000 && ms < cut+2000+c.added }
		av := newFakeAV(nil, 1, 0)
		av.heard, av.hearAt = nil, func(start int64) Transcript {
			r := lcg(uint64(start) + 7)
			return hearWindow(cues, start, func(ms int64) (float64, bool) {
				if ms < cut {
					return float64(ms) + 2000, true
				}
				return float64(ms+c.added) + 2000, true
			}, "en", &r, true).Tr
		}
		r := newRig(t, av, cues)
		french, more := otherLanguage(film(77, filmMs)), film(78, filmMs)
		r.k.asr = answerAV{av, func(start int64, lang string) (Transcript, error, bool) {
			if start <= from || start >= to {
				return Transcript{}, nil, false
			}
			x, name := lcg(uint64(start)+3), "fr"
			bit := slices.ContainsFunc(c.bits, func(b [2]int64) bool {
				at := start - from - media.WindowMs
				return at >= b[0] && at < b[1]
			})
			if bit || added(start) { // the start of a piece names its language
				name = "en"
			}
			tr := hearWindow(french, start, func(ms int64) (float64, bool) { return float64(ms), !added(ms) }, cmp.Or(lang, name), &x, true).Tr
			own := hearWindow(more, start, func(ms int64) (float64, bool) { return float64(ms), added(ms) }, "en", &x, true).Tr
			tr.Segments = append(tr.Segments, own.Segments...)
			if tr.Probability = c.prob; lang != "" {
				tr.Probability = 1
			}
			slices.SortFunc(tr.Segments, func(a, b Segment) int { return cmp.Compare(a.Start, b.Start) })
			return tr, nil, true
		}}
		err := r.run()
		r.noSync(t)
		if err == nil || !strings.Contains(err.Error(), "nobody was heard saying") {
			t.Errorf("%+v: %v, told %q\n%s", c, err, av.langs, r.log)
		}
	}
}

// A shorter scene in another language where the shift changes, on a track
// without a language tag. The pieces sent there are told none, although the
// first ones agreed on one: told it, the server writes the scene down in it,
// and the break would go in there as a guess.
func TestBreakInShortSceneUntagged(t *testing.T) {
	for _, c := range []struct {
		seed                 uint64
		from, ms, cut, added int64 // the scene, the change in it, and what the video has more
		prob                 float64
	}{{125, 52_340, 130_516, 15_288, 5000, 0.98}, {158, 155_976, 174_795, 95_028, 5000, 1}} {
		cues, at := film(c.seed, filmMs), media.WindowStarts(filmMs)
		from := at[4] + media.WindowMs + c.from
		n := 0
		cues = slices.DeleteFunc(cues, func(q Cue) bool { // one line in four of the scene has no subtitle
			if q.StartMs < from-3000 || q.StartMs > from+c.ms {
				return false
			}
			n++
			return n%4 < 1
		})
		in := func(ms int64) bool { return ms >= from && ms < from+c.ms+c.added }
		av := newFakeAV(nil, 1, 0)
		av.tracks[0].Language = "und"
		av.heard, av.hearAt = nil, func(int64) Transcript { return Transcript{} }
		r, french := newRig(t, av, cues), otherLanguage(film(c.seed+400, filmMs))
		r.k.asr = answerAV{av, func(start int64, lang string) (Transcript, error, bool) {
			x, y := lcg(uint64(start)+7), lcg(uint64(start)+3)
			tr := hearWindow(cues, start, func(ms int64) (float64, bool) {
				if ms += 2000; ms >= from+c.cut+2000 {
					ms += c.added
				}
				return float64(ms), !in(ms)
			}, "en", &x, true).Tr
			fr := hearWindow(french, start, func(ms int64) (float64, bool) { return float64(ms), in(ms) }, "fr", &y, true).Tr
			if len(fr.Segments) > len(tr.Segments) {
				tr.Language = "fr"
			}
			tr.Probability = c.prob
			if lang != "" {
				tr.Language, tr.Probability = lang, 1
			}
			tr.Segments = append(tr.Segments, fr.Segments...)
			slices.SortFunc(tr.Segments, func(a, b Segment) int { return cmp.Compare(a.Start, b.Start) })
			return tr, nil, true
		}}
		err := r.run()
		r.noSync(t)
		if err == nil || !strings.Contains(err.Error(), "the shift still changes somewhere") && !strings.Contains(err.Error(), "no new place to listen") {
			t.Errorf("%+v: %v, told %q\n%s", c, err, av.langs, r.log)
		}
	}
}

// The lines of the scene all lie in one piece, and the server can't say how
// sure it is. A second piece still has to name the language again, though the
// subtitle has no line there.
func TestBreakNamedAgainWithoutLines(t *testing.T) {
	cues, at := film(26, filmMs), media.WindowStarts(filmMs)
	from, to := at[5], at[6]
	first, cut := from+3*60_000, from+3*60_000+20_000
	cues = slices.DeleteFunc(cues, func(c Cue) bool {
		return c.StartMs > from+media.WindowMs-10_000 && c.StartMs < first || c.StartMs > first+38_000 && c.StartMs < to
	})
	av := newFakeAV(nil, 1, 0)
	av.heard, av.hearAt = nil, func(start int64) Transcript {
		r := lcg(uint64(start) + 7)
		return hearWindow(cues, start, func(ms int64) (float64, bool) {
			if ms < cut {
				return float64(ms) + 2000, true
			}
			return float64(ms) + 6000, true
		}, "en", &r, true).Tr
	}
	r, french, untold := newRig(t, av, cues), otherLanguage(film(77, filmMs)), 0
	r.k.asr = answerAV{av, func(start int64, lang string) (Transcript, error, bool) {
		if start <= from || start >= to {
			return Transcript{}, nil, false
		}
		if lang == "" {
			untold++
		}
		x := lcg(uint64(start) + 3)
		tr := hearWindow(french, start, func(ms int64) (float64, bool) { return float64(ms), true }, cmp.Or(lang, "fr"), &x, true).Tr
		tr.Probability = 1
		return tr, nil, true
	}}
	err := r.run()
	r.noSync(t)
	if err == nil || !strings.Contains(err.Error(), "nobody was heard saying") || untold != 2 {
		t.Errorf("%v, %d pieces asked again\n%s", err, untold, r.log)
	}
}

// A server that can't say how sure it is calls noise a language with a
// probability of 1, and another one in each piece. That is no scene in
// another language: the fix is the same as from a server that isn't sure.
// Noise that gets a name a second time, next to the first or not, counts as
// such a scene, and the subtitle is left alone.
func TestBreakNoiseNamedForSure(t *testing.T) {
	cues, at := film(26, filmMs), media.WindowStarts(filmMs)
	from := at[5]
	var fix []string
	for _, c := range []struct {
		names []string
		prob  float64
		fixes int
	}{
		{[]string{"nn", "cy", "la", "mi"}, 0.3, 1},
		{[]string{"nn", "cy", "la", "mi"}, 1, 1},
		{[]string{"nn", "cy", "la", "nn"}, 1, 0},
	} {
		av := newFakeAV(nil, 1, 0)
		av.heard, av.hearAt = nil, func(start int64) Transcript {
			r := lcg(uint64(start) + 7)
			return hearWindow(cues, start, func(ms int64) (float64, bool) {
				if ms < from+media.WindowMs+60_000 {
					return float64(ms) + 2000, true
				}
				return float64(ms) + 6000, true
			}, "en", &r, true).Tr
		}
		r, untold := newRig(t, av, cues), 0
		r.k.asr = answerAV{av, func(start int64, lang string) (Transcript, error, bool) {
			if start <= from || start >= at[6] {
				return Transcript{}, nil, false
			}
			if lang != "" {
				return said(lang, 1, 25, true), nil, true
			}
			untold++
			return said(c.names[(untold-1)%len(c.names)], c.prob, 4, true), nil, true
		}}
		err := r.run()
		r.ft.mu.Lock()
		sent := r.ft.syncs
		r.ft.mu.Unlock()
		if len(sent) != c.fixes || untold != len(c.names) {
			t.Errorf("%+v: %d fixes sent, asked %d times without a language: %v\n%s", c, len(sent), untold, err, r.log)
		}
		if fix == nil {
			fix = sent
		} else if len(sent) > 0 && !slices.Equal(sent, fix) {
			t.Errorf("sent %v, and %v when sure", fix, sent)
		}
	}
}

// Whisper takes Croatian for Serbian and the like. A subtitle that ends early
// is still turned down then.
func TestEndsEarlyCloseLanguage(t *testing.T) {
	for _, c := range []struct {
		tag, sub, heard string
		prob            float64
	}{{"hrv", "hr", "sr", 0.95}, {"hrv", "hr", "bs", 0.95}, {"nor", "no", "nn", 0.95}, {"ind", "id", "ms", 0.95}, {"hin", "hi", "ur", 0.95},
		{"hrv", "hr", "hr", 0.55}, {"hrv", "hr", "bs", 0.5}} { // the rest of it went to the other two
		cues := film(26, filmMs)
		av := newFakeAV(cues, 1, 0)
		av.tracks[0].Language = c.tag
		r := newRig(t, av, cues[:len(cues)/2])
		r.ft.row.Language, r.c.Language = c.sub, c.sub
		r.k.asr = answerAV{av, func(start int64, lang string) (Transcript, error, bool) {
			tr := av.heard[start]
			tr.Language, tr.Probability = c.heard, c.prob
			if lang != "" {
				tr.Language, tr.Probability = lang, 1
			}
			return tr, nil, true
		}}
		r.k.turnDown, r.c.Fetched = true, true
		if err := r.run(); len(r.turnDowns()) != 1 {
			t.Errorf("%s heard as %s %.2f: not turned down: %v\n%s", c.sub, c.heard, c.prob, err, r.log)
		}
	}
}

// A song in the film's language in one of the last two pieces and music in the
// other, written down as words when a language is told: one piece isn't enough
// to turn the subtitle down, whichever of them has more words.
func TestEndsEarlySongAndMusic(t *testing.T) {
	cues, at := film(26, filmMs), media.WindowStarts(filmMs)
	for _, words := range [][2]int{{75, 70}, {70, 80}} {
		av := newFakeAV(cues, 1, 0)
		r := newRig(t, av, endingAt(cues, at[10]-20_000))
		r.k.asr = answerAV{av, func(start int64, lang string) (Transcript, error, bool) {
			switch {
			case start < at[10]:
				return Transcript{}, nil, false
			case start == at[10]:
				return said("en", 0.95, words[0], true), nil, true
			case lang != "":
				return said(lang, 1, words[1], true), nil, true
			}
			return said("nn", 0.4, 4, true), nil, true
		}}
		r.k.turnDown, r.c.Fetched = true, true
		if err := r.run(); len(r.turnDowns()) != 0 {
			t.Errorf("%d and %d words: turned down: %v\n%s", words[0], words[1], err, r.log)
		}
	}
}

// Whisper often names music Norwegian Nynorsk. Half sure of that, it says
// nothing about a Norwegian track, however close the two languages are.
func TestEndsEarlySongAndMusicNorwegian(t *testing.T) {
	cues, at := film(26, filmMs), media.WindowStarts(filmMs)
	av := newFakeAV(cues, 1, 0)
	av.tracks[0].Language = "nor"
	r := newRig(t, av, endingAt(cues, at[10]-20_000))
	r.ft.row.Language, r.c.Language = "no", "no"
	r.k.asr = answerAV{av, func(start int64, lang string) (Transcript, error, bool) {
		switch {
		case start < at[10]:
			tr := av.heard[start]
			tr.Language, tr.Probability = "no", 1
			return tr, nil, true
		case start == at[10]:
			return said("no", 0.95, 75, true), nil, true
		case lang != "":
			return said(lang, 1, 70, true), nil, true
		}
		return said("nn", 0.6, 70, true), nil, true
	}}
	r.k.turnDown, r.c.Fetched = true, true
	if err := r.run(); len(r.turnDowns()) != 0 {
		t.Errorf("turned down: %v\n%s", err, r.log)
	}
}

// A piece asked again that comes back without word timings, as from a server
// after a crash, doesn't turn the whole check to phrases.
func TestAskedAgainWithoutWords(t *testing.T) {
	cues, last := film(26, filmMs), media.WindowStarts(filmMs)[11]
	av := newFakeAV(cues, 1, 700)
	r := newRig(t, av, endingAt(cues, last-20_000))
	r.k.asr = answerAV{av, func(start int64, lang string) (Transcript, error, bool) {
		if start < last {
			return Transcript{}, nil, false
		}
		if lang != "" {
			return said(lang, 1, 70, true), nil, true
		}
		return said("en", 0.95, 15, false), nil, true
	}}
	r.k.turnDown, r.c.Fetched = true, true
	err := r.run()
	r.ft.mu.Lock()
	defer r.ft.mu.Unlock()
	if len(r.ft.syncs) != 1 || len(r.ft.turnDowns) != 0 {
		t.Errorf("%d fixes sent, turned down %v: %v\n%s", len(r.ft.syncs), r.ft.turnDowns, err, r.log)
	}
}

// A server that fails twice on the piece asked again has answered it once
// already, so nothing is lost and the check goes on.
func TestAskedAgainServerFails(t *testing.T) {
	cues, last := film(26, filmMs), media.WindowStarts(filmMs)[11]
	av := newFakeAV(cues, 1, 2500)
	r := newRig(t, av, endingAt(cues, last-20_000))
	r.k.asr = untoldAnswer{otherTongue{av, last - 1, last + 1, otherLanguage(film(77, filmMs))}, fmt.Errorf("%w: HTTP 500", errASRFailed)}
	r.k.turnDown, r.c.Fetched = true, true
	err := r.run()
	r.ft.mu.Lock()
	defer r.ft.mu.Unlock()
	if len(r.ft.syncs) != 1 || errors.Is(err, errCutOff) {
		t.Errorf("%d fixes sent: %v\n%s", len(r.ft.syncs), err, r.log)
	}
}

// Words nobody can place, all in the film's language: a few pieces are asked
// again, not every one there is.
func TestBreakAsksOnlyAFew(t *testing.T) {
	cues, at := film(26, filmMs), media.WindowStarts(filmMs)
	from, to := at[4], at[6]
	av := newFakeAV(nil, 1, 0)
	av.heard, av.hearAt = nil, func(start int64) Transcript {
		r := lcg(uint64(start) + 7)
		return hearWindow(cues, start, func(ms int64) (float64, bool) {
			if ms < from+media.WindowMs+60_000 {
				return float64(ms) + 2000, true
			}
			return float64(ms) + 4000, true
		}, "en", &r, true).Tr
	}
	r, other := newRig(t, av, cues), film(77, filmMs)
	r.k.asr = answerAV{av, func(start int64, lang string) (Transcript, error, bool) {
		if start <= from || start >= to {
			return Transcript{}, nil, false
		}
		x := lcg(uint64(start) + 3)
		return hearWindow(other, start, func(ms int64) (float64, bool) { return float64(ms), true }, "en", &x, true).Tr, nil, true
	}}
	err, untold := r.run(), 0
	for _, l := range av.langs {
		if l == "" {
			untold++
		}
	}
	if want := breakAskMax + breakAskOwn; untold != want {
		t.Errorf("%d pieces asked again, want %d: %v\n%s", untold, want, err, r.log)
	}
}

// One piece asked again that gets no answer doesn't end it: two others that
// stay are proof enough.
func TestEndsEarlyOneAnswerLost(t *testing.T) {
	cues, untold := film(26, filmMs), 0
	av := newFakeAV(cues, 1, 0)
	av.tracks[0].Language = "eng"
	r := newRig(t, av, cues[:len(cues)/2])
	r.k.asr = answerAV{av, func(start int64, lang string) (Transcript, error, bool) {
		if lang == "" {
			if untold++; untold == 2 {
				return Transcript{}, fmt.Errorf("%w: HTTP 400", ErrASR), true
			}
		}
		return Transcript{}, nil, false
	}}
	r.k.turnDown, r.c.Fetched = true, true
	if err := r.run(); len(r.turnDowns()) != 1 || untold != 3 {
		t.Errorf("turned down %v after %d questions: %v\n%s", r.turnDowns(), untold, err, r.log)
	}
}

// A server that fails on every such question is asked twice and no more: the
// question may be what it fails on.
func TestEndsEarlyNoAnswers(t *testing.T) {
	cues, untold := film(26, filmMs), 0
	av := newFakeAV(cues, 1, 0)
	av.tracks[0].Language = "eng"
	r := newRig(t, av, cues[:len(cues)/2])
	r.k.asr = answerAV{av, func(start int64, lang string) (Transcript, error, bool) {
		if lang == "" {
			untold++
			return Transcript{}, fmt.Errorf("%w: HTTP 400", ErrASR), true
		}
		return Transcript{}, nil, false
	}}
	r.k.turnDown, r.c.Fetched = true, true
	if err := r.run(); len(r.turnDowns()) != 0 || untold != integTailWindows {
		t.Errorf("turned down %v after %d questions: %v\n%s", r.turnDowns(), untold, err, r.log)
	}
}
