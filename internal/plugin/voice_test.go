package plugin

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
	"testing"
)

// saidAfresh is what a dub says at the lines' times: other words, every
// fifth line joined with the next, every eighth not said at all, and each
// start and end a little off.
func saidAfresh(cues []Cue, seed uint64) []Cue {
	r := lcg(seed)
	off := func(ms int64) int64 { return int64(r.next()%uint64(2*ms+1)) - ms }
	var out []Cue
	for i := 0; i < len(cues); i++ {
		c := cues[i]
		if i%5 == 4 && i+1 < len(cues) {
			i++
			c.EndMs = cues[i].EndMs
		}
		if i%8 == 7 {
			continue
		}
		c.StartMs, c.EndMs = max(0, c.StartMs+off(250)), c.EndMs+off(400)
		out = append(out, c)
	}
	return otherLanguage(out)
}

// The usual pieces of a video, heard where voice has its lines at k*t+b.
func voiced(voice []Cue, k, b float64) []WindowText {
	return hearWords(saidAfresh(voice, 5), filmMs, k, b, "en", 31)
}

func movedFrom(cues []Cue, at float64, ms int64) []Cue {
	return moved(cues, func(i int, t int64) int64 {
		if i >= int(at*float64(len(cues))) {
			return t + ms
		}
		return t
	})
}

func TestVoicePlace(t *testing.T) {
	cues := film(21, filmMs)
	for _, tc := range []struct {
		name string
		cues []Cue
		k, b float64
		sure bool
		ms   int64
		from float64
		to   float64
	}{
		{"in step", cues, 1, 0, true, 0, 0, 0},
		{"0.7 s late", cues, 1, -700, true, -700, 0, 0},
		{"2.5 s early", cues, 1, 2500, true, 2500, 0, 0},
		{"50 s early", cues, 1, 50_000, true, 50_000, 0, 0},
		{"past the search", cues, 1, 59_000, false, 0, 0, 0},
		{"23.976 to 25", cues, 24000.0 / 1001 / 25, 1500, true, 1500, 23.976, 25},
		{"25 to 24", cues, 25.0 / 24, -900, true, -900, 25, 24},
		{"another film", film(99, filmMs), 1, 0, false, 0, 0, 0},
		{"2 s apart from the middle on", movedFrom(cues, 0.5, 2000), 1, 0, false, 0, 0, 0},
		{"5 s apart in the last part", movedFrom(cues, 0.8, 5000), 1, 0, false, 0, 0, 0},
	} {
		p := placeByVoice(tc.cues, voiced(cues, tc.k, tc.b))
		if p.sure != tc.sure {
			t.Errorf("%s: sure %t (%s), want %t; %+v", tc.name, p.sure, p.why, tc.sure, p)
			continue
		}
		if tc.sure && (abs64(p.ms-tc.ms) > 250 || p.from != tc.from || p.to != tc.to) {
			t.Errorf("%s: %+d ms, %g to %g, want %+d ms, %g to %g", tc.name, p.ms, p.from, p.to, tc.ms, tc.from, tc.to)
		}
		if !tc.sure && p.why == "" {
			t.Errorf("%s: no reason", tc.name)
		}
	}
	// With few pieces, or hardly a voice in them, nothing is said.
	wins := voiced(cues, 1, 0)
	if p := placeByVoice(cues, wins[:voiceMinPieces-1]); p.sure {
		t.Errorf("sure with %d pieces", voiceMinPieces-1)
	}
	for i := range wins {
		wins[i].Tr.Segments = wins[i].Tr.Segments[:1]
	}
	if p := placeByVoice(cues, wins); p.sure {
		t.Error("sure with one phrase a piece")
	}
	// A lost piece doesn't count, and notes such as [music] are no lines.
	wins = voiced(cues, 1, 2500)
	wins[3].Err = errASRLost
	noted := append([]Cue{{StartMs: 0, EndMs: filmMs, Text: "[music playing]"}}, cues...)
	if p := placeByVoice(noted, wins); !p.sure || abs64(p.ms-2500) > 250 {
		t.Errorf("with a note over the whole film: %+v", p)
	}
}

// In an episode a break of a second looks much like 23.976 for 24 frames a
// second, whose fix would put lines a second off that were right.
func TestVoiceBreakOrRate(t *testing.T) {
	const dur = 48 * 60_000
	cues := film(3, dur)
	heard := func(k float64) []WindowText { return hearWords(saidAfresh(cues, 5), dur, k, 0, "en", 31) }
	if p := placeByVoice(movedFrom(cues, 0.5, 1000), heard(1)); p.sure || p.why != voiceParts {
		t.Errorf("a break: sure %t, %+d ms, %g to %g (%s)", p.sure, p.ms, p.from, p.to, p.why)
	}
	for _, r := range [][2]float64{{23.976, 24}, {24, 23.976}} {
		if p := placeByVoice(cues, heard(r[0]/r[1])); !p.sure || p.from != r[0] || p.to != r[1] || abs64(p.ms) > 250 {
			t.Errorf("%g to %g: sure %t, %+d ms, %g to %g (%s)", r[0], r[1], p.sure, p.ms, p.from, p.to, p.why)
		}
	}
}

// 23.976 and 24 for 25 frames a second are hardly apart in a short episode.
// One said halfway between them is given neither.
func TestVoiceTwoRates(t *testing.T) {
	const dur = 22 * 60_000
	cues := film(3, dur)
	for _, tc := range []struct {
		fps  float64
		sure bool
	}{{24000.0 / 1001, true}, {23.988, false}, {24, true}} {
		p := placeByVoice(cues, hearWords(saidAfresh(cues, 5), dur, tc.fps/25, 0, "en", 31))
		if p.sure != tc.sure || !p.sure && p.why != voiceTwoRates || p.sure && math.Abs(p.from-tc.fps) > 0.001 {
			t.Errorf("%.3f: sure %t, %+d ms, %g to %g (%s)", tc.fps, p.sure, p.ms, p.from, p.to, p.why)
		}
	}
}

// A place found without a whole part of the video vouches for nothing there.
func TestVoiceUnheardPart(t *testing.T) {
	refused := fmt.Errorf("%w: 413", ErrASR)
	for _, tc := range []struct {
		name string
		out  []int // pieces without an answer
		err  error
		want bool
	}{
		{"all heard", nil, nil, false},
		{"one in between", []int{5}, refused, false},
		{"the first", []int{0}, refused, true},
		{"the last", []int{11}, refused, true},
		{"two in a row", []int{5, 6}, refused, true},
		{"two apart", []int{3, 6}, refused, false},
		{"the audio ends before the last", []int{11}, errNoAudio, false},
	} {
		wins := voiced(film(21, filmMs), 1, 2500)
		for _, i := range tc.out {
			wins[i].Err = tc.err
		}
		if p := placeByVoice(film(21, filmMs), wins); !p.sure || p.unheardPart(wins) != tc.want {
			t.Errorf("%s: sure %t, unheard part %t, want %t", tc.name, p.sure, !tc.want, tc.want)
		}
	}
}

// Lines with a broken time, far past the end of the film, change nothing and
// cost nothing: 3,000 of them would keep the search busy for minutes.
func TestVoiceBrokenTimes(t *testing.T) {
	cues := film(21, filmMs)
	wins := voiced(cues, 1, 2500)
	want := placeByVoice(cues, wins)
	const hour = 3_600_000
	for range 3000 {
		cues = append(cues, Cue{StartMs: 2 * hour, EndMs: 999 * hour, Text: "The ferry leaves at noon."})
	}
	if got := placeByVoice(cues, wins); !got.sure || got.ms != want.ms {
		t.Errorf("%+v, want %+v", got, want)
	}
}

// Words sent without times aren't speech at the start of the piece, and a
// phrase with no other words counts by its own times.
func TestVoicePiecesUntimedWords(t *testing.T) {
	w := WindowText{BaseMs: 1000, Tr: Transcript{Duration: 90, Segments: []Segment{
		{Start: 5, End: 7, Text: "Is anyone there?", Words: []Word{{Word: " Is"}, {Word: " anyone"}, {Word: " there?"}}},
		{Start: 10, End: 13, Text: "Yes, over here.", Words: []Word{{Word: " Yes,"}, {Start: 11, End: 11.5, Word: " over"}, {Start: 11.5, End: 12, Word: " here."}}},
	}}}
	got := voicePieces([]WindowText{w})
	if want := []span{{5000, 7000}, {11000, 12000}}; len(got) != 1 || !slices.Equal(got[0].said, want) {
		t.Errorf("%+v, want %v", got, want)
	}
}

// Pieces of another track agree with the place found, or don't.
func TestVoiceAgrees(t *testing.T) {
	cues := film(21, filmMs)
	p := placeByVoice(cues, voiced(cues, 1, 2500))
	if len(p.bases) < voiceMinPieces {
		t.Fatalf("%+v", p)
	}
	for apart, want := range map[float64]bool{0: true, 240: true, 1500: false, -1500: false, 3000: false} {
		all := voiced(cues, 1, 2500+apart)
		few := []WindowText{all[1], all[4], all[7], all[10]}
		if got := voiceAgrees(cues, few, p); got != want {
			t.Errorf("tracks %+.0f ms apart: %t, want %t", apart, got, want)
		}
		if voiceAgrees(cues, few[:3], p) {
			t.Error("three pieces are enough")
		}
	}
	// The subtitle is right in the first fifth, and only one of the four hears that.
	all := voiced(cues, 1, 2500)
	if voiceAgrees(cues, []WindowText{voiced(cues, 1, 0)[1], all[4], all[7], all[10]}, p) {
		t.Error("a piece that is right as it is was outvoted")
	}
	// One of a song or a scene without lines fits nowhere, and so says nothing.
	for _, seed := range []uint64{107, 114, 143} {
		if !voiceAgrees(cues, []WindowText{voiced(film(seed, filmMs), 1, 0)[1], all[4], all[7], all[10]}, p) {
			t.Errorf("film %d: a piece that fits nowhere spoke against the fix", seed)
		}
	}
}

// What reaches past a piece's end isn't counted: the lines aren't there either.
func TestVoicePieceEnd(t *testing.T) {
	p := newVoice([]voicePiece{{ms: 90_000, said: []span{{1000, 60_000}, {89_900, 90_400}}}}, voiceStepMs).pieces[0]
	if p.nSaid != 591 || p.nStarts != 10 {
		t.Errorf("%g steps of speech and %g of its starts, want 591 and 10", p.nSaid, p.nStarts)
	}
}

// Lines whose words match speak against a place that isn't theirs.
func TestVoiceWordsElsewhere(t *testing.T) {
	const to25 = 24000.0 / 1001 / 25
	lines := func(window int, k, b float64, at ...float64) (out []anchor) {
		for i, s := range at {
			out = append(out, anchor{window: window, d: k*s + b - s, first: 10*window + i, last: 10*window + i, at: k*s + b})
		}
		return out
	}
	early, rate := voicePlace{sure: true, ms: 2500, k: 1}, voicePlace{sure: true, ms: 1500, k: to25, from: 23.976, to: 25}
	little, late := voicePlace{sure: true, ms: 1060, k: 1}, voicePlace{sure: true, ms: -1100, k: 1}
	thin := func(b ...float64) (out []anchor) { // two lines a piece
		for i, b := range b {
			out = append(out, lines(i, 1, b, 5e5*float64(i+1), 5e5*float64(i+1)+4000)...)
		}
		return out
	}
	for name, tc := range map[string]struct {
		p     voicePlace
		words []anchor
		want  bool
	}{
		"no words":                    {early, nil, false},
		"at the same place":           {early, lines(3, 1, 2300, 9e5, 9.1e5, 9.2e5), false},
		"right as they are":           {early, lines(3, 1, 0, 9e5, 9.1e5, 9.2e5), true},
		"two lines only":              {early, lines(3, 1, 0, 9e5, 9.1e5), false},
		"each somewhere else":         {early, slices.Concat(lines(3, 1, 0, 9e5), lines(3, 1, 9000, 9.1e5), lines(3, 1, -7000, 9.2e5)), false},
		"one piece of two":            {early, slices.Concat(lines(3, 1, 2500, 9e5, 9.1e5, 9.2e5), lines(7, 1, 0, 3e6, 3.01e6, 3.02e6)), true},
		"two lines a piece, right":    {early, thin(0, 100, -100, 50), true},
		"two lines a piece, there":    {early, thin(2500, 2400, 2700, 2300), false},
		"two lines a piece, anywhere": {early, thin(0, 9000, -30000, 2500), false},
		"0.4 s early, then 0.66 late": {little, lines(3, 1, 400, 9e5, 9.1e5, 9.2e5), true},
		"up a little before":          {little, lines(3, 1, 1300, 9e5, 9.1e5, 9.2e5), false},
		"0.8 s early once fixed":      {early, lines(3, 1, 3300, 9e5, 9.1e5, 9.2e5), false},
		"1.1 s early once fixed":      {early, lines(3, 1, 3600, 9e5, 9.1e5, 9.2e5), true},
		"0.8 s late once fixed":       {early, lines(3, 1, 1700, 9e5, 9.1e5, 9.2e5), true},
		"late, up early once fixed":   {late, lines(3, 1, -500, 9e5, 9.1e5, 9.2e5), false},
		"at the same frame rate":      {rate, lines(7, to25, 1500, 3e6, 3.03e6, 3.08e6), false},
		"right at their own rate":     {rate, lines(7, 1, 0, 3e6, 3.03e6, 3.08e6), true},
		"the rate without this shift": {rate, lines(7, to25, 0, 3e6, 3.03e6, 3.08e6), true},
	} {
		if got := tc.p.wordsElsewhere(tc.words); got != tc.want {
			t.Errorf("%s: %t, want %t", name, got, tc.want)
		}
	}
}

// TestVoiceMeasured compares placeByVoice with the study it was made from:
// WHISPER_SUBTITLES_VOICE_CASES has one case a line, as times only.
func TestVoiceMeasured(t *testing.T) {
	name := os.Getenv("WHISPER_SUBTITLES_VOICE_CASES")
	if name == "" {
		t.Skip("set WHISPER_SUBTITLES_VOICE_CASES")
	}
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 64<<20)
	n, same, breaks := map[string]int{}, map[string]int{}, map[string]int{}
	for sc.Scan() {
		var c struct {
			N     int                 `json:"n"`
			Kind  string              `json:"kind"`
			Var   string              `json:"var"`
			Wins  [][]json.RawMessage `json:"wins"`
			Lines [][2]float64        `json:"lines"`
			A     string              `json:"a"`
			Why   string              `json:"why"`
			Rate  string              `json:"rate"`
			Shift float64             `json:"shift"`
		}
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		var v []voicePiece
		for _, w := range c.Wins {
			var base, ms int64
			var said []span
			_, _, _ = json.Unmarshal(w[0], &base), json.Unmarshal(w[1], &ms), json.Unmarshal(w[2], &said)
			v = append(v, voicePiece{base: base, ms: ms, said: said})
		}
		lines := make([]span, len(c.Lines))
		for i, l := range c.Lines {
			lines[i] = span(l)
		}
		p := placeLines(lines, v)
		got, rate := "not sure", "none"
		switch {
		case p.why == voiceTooLittle:
			got = "no answer"
		case p.sure && p.from == 0 && abs64(p.ms) < voiceFixMinMs:
			got = "in step"
		case p.sure:
			got = "fix"
		}
		if p.from != 0 {
			rate = fmt.Sprintf("%gto%g", p.from, p.to)
		}
		n[c.Kind]++
		if got == c.A && (c.A == "not sure" || c.A == "no answer" || rate == c.Rate && math.Abs(float64(p.ms)-c.Shift) <= 20) {
			same[c.Kind]++
		} else if c.A == "fix" && (p.why == voiceTwoRates || p.why == voiceParts && math.Abs(p.k-1) < 0.002) {
			breaks[c.Kind]++ // or a frame rate and one nearly the same, which the study didn't tell apart
		} else if p.why == voiceTooLittle {
			breaks[c.Kind]++ // the study counted pieces with hardly any speech too
		} else if n[c.Kind]-same[c.Kind]-breaks[c.Kind] <= 5 {
			t.Errorf("case %d (%s, %s): %s %+d ms %s (%s), the study says %s %+.0f ms %s (%s)", c.N, c.Kind, c.Var, got, p.ms, rate, p.why, c.A, c.Shift, c.Rate, c.Why)
		}
	}
	for k := range n {
		t.Logf("%s: %d of %d as in the study, %d can't be told", k, same[k], n[k], breaks[k])
		if 4*breaks[k] > n[k] {
			t.Errorf("%s: too many that can't be told", k)
		}
	}
}
