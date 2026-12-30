package plugin

import (
	"fmt"
	"math"
	"math/rand"
	"strings"
	"testing"
)

// A chunk ends in the widest pause near its planned end.
func TestCutInPause(t *testing.T) {
	seg := func(from, to float64) Segment { return Segment{Start: from, End: to, Text: "Said."} }
	silent := 0.95
	for _, c := range []struct {
		name string
		segs []Segment
		want int64
	}{
		{"the widest pause", []Segment{seg(80, 85), seg(85.4, 89), seg(89.2, 91), seg(92, 100)}, 91_500},
		{"the nearest of two", []Segment{seg(80, 84), seg(85, 88), seg(89, 100)}, 88_500},
		{"a pause that reaches out of the stretch", []Segment{seg(70, 81), seg(85, 100)}, 84_000},
		{"no pause: between two segments", []Segment{seg(80, 92), seg(92, 100)}, 92_000},
		{"one segment over it all", []Segment{seg(80, 100)}, 90_000},
		{"nothing said after", []Segment{seg(80, 89)}, 93_000},
		{"nothing said at all", nil, 90_000},
		{"made up in silence", []Segment{seg(80, 85), {Start: 86, End: 96, Text: "Thanks.", NoSpeechProb: &silent}, seg(96, 100)}, 90_500},
		{"an end that runs on after the last word", []Segment{{Start: 80, End: 93, Text: "Said.", Words: []Word{{Start: 80, End: 84, Word: " Said."}}}, seg(93, 100)}, 88_500},
		{"two at once", []Segment{seg(80, 91), seg(82, 86), seg(91.5, 100)}, 91_250},
	} {
		if got := cutInPause(Transcript{Segments: c.segs}, 0, 90_000, 105_000); got != c.want {
			t.Errorf("%s: cut at %d, want %d", c.name, got, c.want)
		}
	}
	// Never past the end of the upload.
	if got := cutInPause(Transcript{Segments: []Segment{seg(80, 89)}}, 0, 90_000, 91_000); got != 90_000 {
		t.Errorf("cut at %d in an upload that ends at 91 s", got)
	}
}

// What a segment heard across a cut adds to the lines before it.
func TestRestOf(t *testing.T) {
	// say is one segment of words that take half a second each.
	say := func(from int64, text string, timed bool) tSeg {
		s := tSeg{StartMs: from, Text: text}
		at := from
		for _, w := range strings.Fields(text) {
			if timed {
				s.Words = append(s.Words, tWord{StartMs: at, EndMs: at + 450, Text: " " + w})
			}
			at += 500
		}
		s.EndMs = at - 50
		return s
	}
	for _, c := range []struct {
		name       string
		prev, next tSeg
		want       string
		start      int64 // of what is left; checked with word times only
	}{
		{"two sentences in one", say(10_000, "Where is he?", true), say(10_100, "Where is he? I don't know.", true), "I don't know.", 11_600},
		{"all of it heard before", say(10_000, "Where is he now?", true), say(10_500, "is he now?", true), "", 0},
		{"last word a little later", say(10_000, "past the lighthouse!", true), say(10_300, "past the lighthouse who rings there", true), "who rings there", 11_800},
		{"the same word twice", say(10_000, "Oh no.", true), say(10_000, "Oh no. No, wait.", true), "No, wait.", 11_000},
		{"last word heard otherwise", say(10_000, "I met Ann.", true), say(10_000, "I met Anne. She left.", true), "She left.", 11_500},
		{"only a dash left", say(10_000, "Where is he", true), say(10_000, "Where is he —", true), "", 0},
	} {
		for _, timed := range []bool{true, false} {
			prev, next := c.prev, c.next
			if !timed {
				prev.Words, next.Words = nil, nil
			}
			got := endOf([]tSeg{prev}).restOf(next)
			if got.Text != c.want {
				t.Errorf("%s (word times %v): %q left, want %q", c.name, timed, got.Text, c.want)
			}
			if timed && c.want != "" && (got.StartMs != c.start || got.EndMs != next.EndMs || len(got.Words) != len(strings.Fields(c.want))) {
				t.Errorf("%s: left %+v, want it from %d", c.name, got, c.start)
			}
		}
	}
	// Without word times a segment may end seconds late: its words say
	// where the lines before end.
	prev := tSeg{StartMs: 75_300, EndMs: 76_300, Text: "Down here, left?"}
	if got := endOf([]tSeg{prev}).restOf(tSeg{StartMs: 75_100, EndMs: 79_400, Text: "Down here. Left?"}); got.Text != "" {
		t.Errorf("%q said twice", got.Text)
	}
}

// However Whisper splits what it hears twice, every word is written once.
func TestCutKeepsEveryWord(t *testing.T) {
	type said struct {
		at, to int64
		text   string
	}
	const english = "no yes you the I come on what is it he she go now wait there right okay never told him her back again"
	for _, c := range []struct {
		name, vocab, space string
		timed              bool
	}{{"with word times", english, " ", true}, {"without", english, " ", false},
		{"without spaces or word times", "私 今日 行く 何 あなた 彼 家 見る ここ 待って そう だめ 名前 知ら ない 友達 時間 少し", "", false}} {
		timed, vocab := c.timed, strings.Fields(c.vocab)
		cuts, wrong := 0, 0
		for seed := int64(0); seed < 400; seed++ {
			r := rand.New(rand.NewSource(seed))
			var film []said
			for at := int64(500); at < 180_000; {
				d := int64(180 + r.Intn(300))
				film = append(film, said{at, at + d, vocab[r.Intn(len(vocab))]})
				at += d + int64(r.Intn(60))
				if r.Intn(7) == 0 {
					at += int64(200 + r.Intn(1500))
				}
			}
			// hear is one upload: segments of 2 to 14 words, split anew each time.
			hear := func(from, to int64) Transcript {
				var tr Transcript
				left := 0
				for _, w := range film {
					if w.at < from || w.to > to {
						continue
					}
					if left == 0 {
						tr.Segments, left = append(tr.Segments, Segment{Start: float64(w.at-from) / 1000}), 2+r.Intn(13)
					}
					s := &tr.Segments[len(tr.Segments)-1]
					off := int64(r.Intn(120) - 60)
					s.Text += c.space + w.text
					s.End = float64(w.to-from) / 1000
					if timed {
						s.Words = append(s.Words, Word{Start: float64(max(0, w.at+off-from)) / 1000, End: float64(w.to+off-from) / 1000, Word: " " + w.text})
					}
					left--
				}
				return tr
			}
			a, b := hear(0, 105_000), hear(75_000, 180_000)
			cut := cutInPause(a, 0, chunkMs, 105_000)
			first, _, _ := ownSegments(a, 0, 0, cut, nil, nil)
			second, _, _ := ownSegments(b, 75_000, cut, math.MaxInt64, first, nil)
			var got, want []string
			for _, s := range append(first, second...) {
				got = append(got, s.Text)
			}
			for _, w := range film {
				if w.to <= 180_000 {
					want = append(want, w.text)
				}
			}
			cuts++
			if g, w := strings.Join(got, c.space), strings.Join(want, c.space); g != w {
				if wrong++; timed {
					t.Errorf("film %d: %d letters written of %d said", seed, len(g), len(w))
				}
			}
		}
		// Without word times a word's place is only a guess.
		if t.Logf("%s: %d of %d cuts not word for word", c.name, wrong, cuts); wrong > cuts/20 {
			t.Errorf("%s: %d of %d cuts not word for word", c.name, wrong, cuts)
		}
	}
}

// joined makes Whisper hear lines i and i+1 as one segment in upload n.
func joined(n, i int, words bool) func(int, *Transcript) {
	return func(upload int, tr *Transcript) {
		if !words {
			tr.Words = false
			for k := range tr.Segments {
				tr.Segments[k].Words = nil
			}
		}
		for k := range tr.Segments {
			s := &tr.Segments[k]
			if upload == n && s.Text == fmt.Sprintf(" Line %d is said here.", i) {
				next := tr.Segments[k+1]
				s.Text, s.End, s.Words = s.Text+next.Text, next.End, append(s.Words, next.Words...)
				tr.Segments = append(tr.Segments[:k+1], tr.Segments[k+2:]...)
				return
			}
		}
	}
}

// A line isn't lost at a cut when Whisper joins it to the one before it the
// first or the second time it hears it.
func TestMakeKeepsLinesAtCuts(t *testing.T) {
	const dur = 180_000
	for i := 20; i <= 24; i++ {
		for _, up := range []int{1, 2} {
			for _, words := range []bool{true, false} {
				r := newMakeRig(t, dur)
				r.av.edit = joined(up, i, words)
				b, err := r.run()
				if err != nil {
					t.Fatal(err)
				}
				for n := 0; n < dur/speechEvery; n++ {
					if c := strings.Count(strings.ReplaceAll(string(b), "\n", " "), fmt.Sprintf("Line %d is", n)); c != 1 {
						t.Errorf("lines %d and %d joined in upload %d (word times %v): line %d is there %d times", i, i+1, up, words, n, c)
					}
				}
				if strings.Contains(r.log.String(), "in neither") {
					t.Errorf("log: %s", r.log)
				}
			}
		}
	}
}

// Words both chunks heard that neither one wrote are logged.
func TestLostWords(t *testing.T) {
	left := []tSeg{{StartMs: 92_000, EndMs: 94_000, Text: "Nobody told me"}, {StartMs: 95_000, EndMs: 96_000, Text: "about that."}}
	heard := []tSeg{{StartMs: 88_000, EndMs: 91_900, Text: "Something else here"}, {StartMs: 92_100, EndMs: 94_100, Text: "Nobody told me."}, {StartMs: 95_000, EndMs: 96_000, Text: "About that."}}
	for _, c := range []struct {
		kept []tSeg
		want int
	}{{heard[1:], 0}, {heard[2:], 3}, {nil, 5}} {
		if got := lostWords(left, heard, c.kept); got != c.want {
			t.Errorf("%d words lost with %v kept, want %d", got, c.kept, c.want)
		}
	}
	if got := lostWords(nil, heard, nil); got != 0 {
		t.Errorf("%d words lost, none were left", got)
	}
}

// A word alone in a pause can be put at either end of it. When the chunk
// before heard it after the cut and this one before it, it is this one's.
func TestLeftBehind(t *testing.T) {
	const cut = 90_000
	line := func(at float64, text string) Segment {
		s := Segment{Start: at, End: at, Text: text}
		for _, w := range strings.Fields(text) {
			s.End += 0.3
			s.Words = append(s.Words, Word{Start: s.End - 0.3, End: s.End, Word: " " + w})
		}
		return s
	}
	noise := line(88, "Rain.")
	noise.NoSpeechProb, noise.AvgLogprob = ptr(0.99), ptr(-3.0)
	for _, c := range []struct {
		name          string
		before, after []Segment // the chunk before, up to the cut and after it
		heard         []Segment
		want          string
	}{
		{"alone in the pause", []Segment{line(86, "a roof of straw.")}, []Segment{line(91, "Rain. He waits by the well.")},
			[]Segment{line(86, "a roof of straw."), line(88.4, "Rain."), line(91.4, "He waits by the well.")}, "Rain. | He waits by the well."},
		{"two of them", []Segment{line(84, "a roof of straw.")}, []Segment{line(91, "Rain. Wind. He waits by the well.")},
			[]Segment{line(86.5, "Rain."), line(88.4, "Wind."), line(91.4, "He waits by the well.")}, "Rain. | Wind. | He waits by the well."},
		{"in one line with the words before", []Segment{line(86, "a roof of straw.")}, []Segment{line(91, "Rain. He waits by the well.")},
			[]Segment{line(86.1, "a roof of straw. Rain."), line(91.4, "He waits by the well.")}, "Rain. | He waits by the well."},
		{"nothing said after it", []Segment{line(86, "a roof of straw.")}, []Segment{line(91, "Rain.")}, []Segment{line(88.4, "Rain.")}, "Rain."},
		{"said twice", []Segment{line(86, "a roof of straw.")}, []Segment{line(91, "Rain. Rain on the well.")},
			[]Segment{line(88.4, "Rain."), line(91.4, "Rain on the well.")}, "Rain. | Rain on the well."},
		{"the last word before the cut", []Segment{line(86, "It was the rain.")}, []Segment{line(91, "Rain on the well.")},
			[]Segment{line(86.4, "It was the rain."), line(91.4, "on the well.")}, "on the well."},
		{"the same word a while before", []Segment{line(78, "Rain.")}, []Segment{line(91, "Rain. He waits by the well.")},
			[]Segment{line(78, "Rain."), line(88.4, "Rain."), line(91.4, "He waits by the well.")}, "Rain. | He waits by the well."},
		{"both hear it after the cut", []Segment{line(86, "a roof of straw.")}, []Segment{line(91, "Rain on the well.")},
			[]Segment{line(88.4, "Rain."), line(91.4, "Rain on the well.")}, "Rain on the well."},
		{"only this one hears it", []Segment{line(86, "a roof of straw.")}, []Segment{line(91, "He waits by the well.")},
			[]Segment{line(88.4, "Rain."), line(91.4, "He waits by the well.")}, "He waits by the well."},
		{"too far apart", []Segment{line(80, "a roof of straw.")}, []Segment{line(91, "Rain. He waits by the well.")},
			[]Segment{line(85, "Rain."), line(91.4, "He waits by the well.")}, "He waits by the well."},
		{"not speech", []Segment{line(86, "a roof of straw.")}, []Segment{line(91, "Rain. He waits by the well.")},
			[]Segment{noise, line(91.4, "He waits by the well.")}, "He waits by the well."},
	} {
		for _, timed := range []bool{true, false} {
			segs := func(in []Segment) (out []tSeg, tr Transcript) {
				for _, s := range in {
					if !timed {
						s.Words = nil
					}
					out, tr.Segments = append(out, segAt(s, 0)), append(tr.Segments, s)
				}
				return out, tr
			}
			prev, _ := segs(c.before)
			left, _ := segs(c.after)
			_, tr := segs(c.heard)
			kept, _, _ := ownSegments(tr, 0, cut, math.MaxInt64, prev, left)
			var got []string
			for _, s := range kept {
				got = append(got, s.Text)
			}
			if g := strings.Join(got, " | "); g != c.want {
				t.Errorf("%s, word times %t: %q, want %q", c.name, timed, g, c.want)
			}
		}
	}
}

// Speech across a cut is kept once: by the chunk it starts in.
func TestOwnSegmentsEcho(t *testing.T) {
	start := int64(600_000)
	base := start - chunkPadMs
	sec := func(ms int64) float64 { return float64(ms-base) / 1000 }
	tr := Transcript{Segments: []Segment{
		{Start: sec(start - 3000), End: sec(start + 1000), Text: "before the cut"},        // the previous chunk's
		{Start: sec(start + 1000), End: sec(start + 4000), Text: "rest of the last line"}, // heard again
		{Start: sec(start + 5000), End: sec(start + 7000), Text: "new line"},
		{Start: sec(start + 8000), End: sec(start + 9000), Text: "   "},
		{Start: sec(start + 700_000), End: sec(start + 701_000), Text: "next chunk's"},
	}}
	kept, dropped, _ := ownSegments(tr, base, start, start+chunkMs, []tSeg{{StartMs: start - 3000, EndMs: start + 4000, Text: "before the cut, rest of the last line"}}, nil)
	if len(kept) != 1 || kept[0].Text != "new line" || kept[0].StartMs != start+5000 || dropped != 0 {
		t.Fatalf("kept %+v, dropped %d", kept, dropped)
	}
	// Past the overlap, a line starting inside the last one is kept: only
	// the cut makes echoes.
	tr = Transcript{Segments: []Segment{{Start: sec(start + 60_000), End: sec(start + 61_000), Text: "late"}}}
	if kept, _, _ := ownSegments(tr, base, start, start+chunkMs, []tSeg{{StartMs: start, EndMs: start + 70_000, Text: "long"}}, nil); len(kept) != 1 {
		t.Errorf("kept %+v", kept)
	}
	// The first chunk has nothing before it: speech right at the start is
	// kept.
	tr = Transcript{Segments: []Segment{{Start: 0, End: 2.5, Text: "first"}, {Start: 4, End: 6.5, Text: "second"}}}
	if kept, _, _ := ownSegments(tr, 0, 0, chunkMs, nil, nil); len(kept) != 2 {
		t.Errorf("start of the film: kept %+v", kept)
	}
}

// A lone thanks or "you" is dropped only where an upload or one of the
// engine's 30 s steps starts; the same words elsewhere, or with more words,
// are kept.
func TestOwnSegmentsEdgeFiller(t *testing.T) {
	if engineStepMs != 30_000 || edgeSlackMs != 250 {
		t.Fatal("edges are every 30 s, with 250 ms either side")
	}
	for _, c := range []struct {
		text string
		at   float64 // seconds into the upload
		drop bool
	}{
		{"you", 15.0, false},  // inside a step: said by someone
		{" you", 30.0, true},  // a 30 s mark
		{"You.", 0.0, true},   // the upload's start
		{"you", 60.25, true},  // 250 ms after a mark
		{"you", 59.75, true},  // 250 ms before one
		{"you", 60.26, false}, // just past
		{"you", 89.74, false}, // just before
		{"Thank you.", 90.1, true},
		{"Thank", 30.0, true},
		{"Thank you for watching!", 60.0, true},
		{"Thanks for watching.", 60.0, true},
		{"thank-you", 30.0, true},
		{"Thank you, Marta.", 30.0, false}, // more than the filler
		{"You're", 30.0, false},
		{"Thanks.", 30.0, false}, // not in the list
		{"Thank you.", 45.0, false},
	} {
		tr := Transcript{Segments: []Segment{{Start: c.at, End: c.at + 1, Text: c.text}}}
		// The upload starts at 75 s and owns from 90 s; the times above are
		// past its own start.
		kept, _, fillers := ownSegments(tr, 75_000-15_000, 75_000, 75_000+chunkMs*2, nil, nil)
		if c.at*1000+60_000 < 75_000 {
			kept, _, fillers = ownSegments(tr, 0, 0, chunkMs*2, nil, nil)
		}
		if got := len(kept) == 0; got != c.drop || len(fillers) != map[bool]int{true: 1}[c.drop] {
			t.Errorf("%q at %.2f s: kept %v, fillers %v, want dropped %v", c.text, c.at, kept, fillers, c.drop)
		}
	}
}
