package plugin

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"testing"

	"whisper-subtitles/internal/media"
)

func TestReadCues(t *testing.T) {
	srt := "\xEF\xBB\xBF1\r\n00:00:01,500 --> 00:00:03,000\r\n<i>Hello there</i>\r\nsecond line\r\n\r\n2\n00:01:02.25 --> 00:01:04,000 X1:10\nNext\n\nbroken --> line\n"
	c, err := readCues([]byte(srt), "srt")
	if err != nil || len(c) != 2 || c[0].StartMs != 1500 || c[0].EndMs != 3000 || c[0].Text != "<i>Hello there</i> second line" || c[1].StartMs != 62250 {
		t.Errorf("srt: %+v, %v", c, err)
	}
	vtt := "WEBVTT\n\n01:02.500 --> 01:04.000 align:start\nShort hours\n"
	if c, err := readCues([]byte(vtt), "vtt"); err != nil || len(c) != 1 || c[0].StartMs != 62500 {
		t.Errorf("vtt: %+v, %v", c, err)
	}
	ass := "[Script Info]\nTitle: x\n\n[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n" +
		"Dialogue: 0,0:00:05.10,0:00:07.00,Default,,0,0,0,,{\\i1}Hi, you{\\i0}\\Nthere\nComment: 0,0:00:09.00,0:00:10.00,Default,,0,0,0,,not shown\n"
	if c, err := readCues([]byte(ass), "ass"); err != nil || len(c) != 1 || c[0].StartMs != 5100 || c[0].Text != "Hi, you there" {
		t.Errorf("ass: %+v, %v", c, err)
	}
	for _, bad := range []string{
		"[Events]\nFormat: Layer, Text\nDialogue: 0,hello\n", // no Start or End
		"[Events]\nFormat: Layer, Style, Name, Text\nDialogue: 0,0:00:01.00,0:00:02.00,hello\n",
		"[Events]\nFormat: Layer, Start, End, Text\nDialogue: 0,0:00:01.00,999999999999:00:00.00,hello\n",
		"[Events]\nFormat: Layer, Start, End, Text\nDialogue: 0,0:00:01.00,0:00:nan,hello\n",
	} {
		if c, err := readCues([]byte(bad), "ass"); err == nil {
			t.Errorf("%q read as %+v", bad, c)
		}
	}
	if _, err := readCues([]byte("nothing timed"), "srt"); err == nil {
		t.Error("a file without cues must be refused")
	}
	if _, err := readCues(make([]byte, maxSubBytes+1), "srt"); err == nil {
		t.Error("a file over 5 MB must be refused")
	}
	if _, err := readCues([]byte("x"), "sub"); err == nil {
		t.Error(".sub must be refused")
	}
}

// A drawing in an .ass file is written with letters and numbers too. They are
// no words, and a line that is nothing else is none.
func TestReadCuesDrawings(t *testing.T) {
	const head = "[Events]\nFormat: Start, End, Text\n"
	for _, c := range []struct{ text, want string }{
		{`{\pos(10,20)\p1}m 0 0 l 100 0 100 50 0 50{\p0}`, "gone"},
		{`{\p4\c&HFFFFFF&}m 0 0 b 5 5 6 6 7 7`, "gone"},
		{`{\p1}m 0 0 l 100 0{\p0}Closed\Ntoday`, "Closed today"},
		{`Closed {\p1}m 0 0 l{\bord0} 100 0{\p0}today`, "Closed today"},
		{`{\p1}{\p0}Closed today`, "Closed today"},
		{`{\p0\pbo20\pos(1,1)}Closed today`, "Closed today"}, // no drawing
		{`{\pos(10,20)}`, ""}, // empty, as before
	} {
		got, err := readCues([]byte(head+"Dialogue: 0:00:01.00,0:00:02.00,"+c.text+"\nDialogue: 0:00:03.00,0:00:04.00,Next\n"), "ass")
		if err != nil || got[len(got)-1].Text != "Next" {
			t.Fatalf("%s: %+v, %v", c.text, got, err)
		}
		if gone := len(got) == 1; gone != (c.want == "gone") || !gone && got[0].Text != c.want {
			t.Errorf("%s read as %+v, want %q", c.text, got, c.want)
		}
	}
}

// HTML codes are read as what they stand for, in every format.
func TestReadCuesHTML(t *testing.T) {
	for _, c := range []struct{ format, file, want string }{
		{"srt", "1\n00:00:01,000 --> 00:00:02,000\n&lrm;(창)\n&lrm;어찌 되었느냐?\n", "\u200e(창) \u200e어찌 되었느냐?"},
		{"vtt", "WEBVTT\n\n00:01.000 --> 00:02.000\nRock &amp; roll&nbsp;&#39;til dawn\n", "Rock & roll\u00a0'til dawn"},
		{"ass", "[Events]\nFormat: Start, End, Text\nDialogue: 0:00:01.00,0:00:02.00,&lt;i&gt;Hi&lt;/i&gt;, AT&T\n", "<i>Hi</i>, AT&T"},
	} {
		if got, err := readCues([]byte(c.file), c.format); err != nil || len(got) != 1 || got[0].Text != c.want {
			t.Errorf("%s: %+v, %v; want %q", c.format, got, err, c.want)
		}
	}
}

// A subtitle that opens every line with "&lrm;" is synced as one without.
func TestFitHTMLCodes(t *testing.T) {
	cues := film(1, filmMs)
	var srt strings.Builder
	for i, c := range cues {
		fmt.Fprintf(&srt, "%d\n%s --> %s\n&lrm;%s\n\n", i+1, srtStamp(c.StartMs), srtStamp(c.EndMs), c.Text)
	}
	coded, err := readCues([]byte(srt.String()), "srt")
	if err != nil || len(coded) != len(cues) {
		t.Fatalf("%d cues, %v; want %d", len(coded), err, len(cues))
	}
	wins := hearWords(cues, filmMs, 1, 2000, "en", 7)
	want, got := fitSubtitle(cues, "en", wins), fitSubtitle(coded, "en", wins)
	if !want.Sync || !got.Sync || got.OffsetMs != want.OffsetMs || got.Anchors != want.Anchors {
		t.Errorf("with codes: %s\nwithout: %s", got, want)
	}
}

func TestTokens(t *testing.T) {
	got := tokens("JOHN: [MUSIC PLAYING] I'm <i>going</i> home, (SIGHS) now ♪ -MARY ANN: Okay.")
	want := []string{"i'm", "going", "home", "now", "okay"}
	if len(got) != len(want) {
		t.Errorf("tokens = %v, want %v", got, want)
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("tokens lacks %q: %v", w, got)
		}
	}
}

// lcg is a tiny deterministic random source for the synthetic films.
type lcg uint64

func (l *lcg) next() uint64 {
	*l = *l*6364136223846793005 + 1442695040888963407
	return uint64(*l >> 33)
}
func (l *lcg) float() float64 { return float64(l.next()%1_000_000) / 1_000_000 }

var vocab = strings.Fields(`time people year way day man thing woman life child world school state family student group country problem hand part place case week company system program question work government number night point home water room mother area money story fact month lot right study book eye job word business issue side kind head house service friend father power hour game line end member law car city community name president team minute idea kid body information back parent face others level office door health person art war history party result change morning reason research girl guy moment air teacher force education foot boy age policy process music market sense nation plan college interest death experience effect class control care field development role effort rate heart drug show leader light voice wife police mind price report decision son view relationship town road arm difference value building action model season society tax director position player record paper space ground form event official matter center couple site project activity star table need court oil situation cost industry figure street image phone data picture practice piece land product doctor wall patient worker news test movie north love support technology step baby computer type attention film tree source organization hair window evidence population`)

// film makes cues every 3 to 5 s with unique text for lengthMs.
func film(seed uint64, lengthMs int64) []Cue {
	r := lcg(seed)
	var cues []Cue
	for ms := int64(2000); ms < lengthMs; ms += 3000 + int64(r.next()%2000) {
		n := 4 + int(r.next()%5)
		var w []string
		for range n {
			w = append(w, vocab[r.next()%uint64(len(vocab))])
		}
		cues = append(cues, Cue{StartMs: ms, EndMs: ms + 2500, Text: strings.Join(w, " ")})
	}
	return cues
}

// hear makes the plugin's windows (media.WindowStarts) for speech placed at
// k*cue + b, with phrase timings only: segment starts are rounded to whole
// seconds and moved by up to ±0.6 s; one segment in five merges two cues,
// one in six is misheard (two words changed), and some are fillers ("you").
func hear(cues []Cue, lengthMs int64, k, b float64, lang string, seed uint64) []WindowText {
	return hearAs(cues, lengthMs, k, b, lang, seed, false)
}

// hearWords is hear with word timings: the segments are as rough, but each
// word is timed within ±30 ms of the speech, 300 ms apart.
func hearWords(cues []Cue, lengthMs int64, k, b float64, lang string, seed uint64) []WindowText {
	return hearAs(cues, lengthMs, k, b, lang, seed, true)
}

func hearAs(cues []Cue, lengthMs int64, k, b float64, lang string, seed uint64, words bool) []WindowText {
	r := lcg(seed)
	at := func(ms int64) (float64, bool) { return k*float64(ms) + b, true }
	var wins []WindowText
	for _, base := range media.WindowStarts(lengthMs) {
		wins = append(wins, hearWindow(cues, base, at, lang, &r, words))
	}
	return wins
}

// hearWindow is one window from base: cue i is said at place(its start), in
// video ms, or not at all when place says no (a line of a scene the video
// lacks).
func hearWindow(cues []Cue, base int64, place func(ms int64) (float64, bool), lang string, r *lcg, words bool) WindowText {
	w := WindowText{BaseMs: base, Tr: Transcript{Language: lang, Probability: 0.98, Duration: 90, Words: words}}
	if words {
		// The words are placed exactly where they are said, so they are
		// marked as timed by the model itself ("asr"), which nothing moves.
		// Unmarked, their off-grid times would read as WhisperX alignment
		// and move alignLeadSec earlier.
		w.Tr.WordTiming = ptr("asr")
	}
	for ci := 0; ci < len(cues); ci++ {
		v, ok := place(cues[ci].StartMs)
		if !ok {
			continue
		}
		at := v - float64(base)
		if at < 0 || at >= 90000 {
			continue
		}
		text := cues[ci].Text
		type spoken struct {
			word string
			at   float64 // seconds into the window
		}
		var said []spoken
		say := func(c Cue) {
			cv, _ := place(c.StartMs)
			t0 := (cv - float64(base)) / 1000
			for j, f := range strings.Fields(c.Text) {
				said = append(said, spoken{f, t0 + 0.3*float64(j) + r.float()*0.06 - 0.03})
			}
		}
		say(cues[ci])
		if r.next()%5 == 0 && ci+1 < len(cues) {
			// Only lines said back to back are heard as one segment.
			if nv, ok := place(cues[ci+1].StartMs); ok && nv >= v && nv-v < 6000 {
				text += " " + cues[ci+1].Text
				ci++
				say(cues[ci])
			}
		}
		if r.next()%6 == 0 {
			f := strings.Fields(text)
			f[0], f[len(f)-1] = "squirrel", "mumble"
			text = strings.Join(f, " ")
			said[0].word, said[len(said)-1].word = "squirrel", "mumble"
		}
		start := math.Round(at/1000) + (r.float()*1.2 - 0.6)
		seg := Segment{Start: max(0, start), End: start + 2, Text: text}
		if words {
			for _, sp := range said {
				seg.Words = append(seg.Words, Word{Start: max(0, sp.at), End: max(0, sp.at) + 0.25, Word: " " + sp.word})
			}
		}
		w.Tr.Segments = append(w.Tr.Segments, seg)
		if r.next()%7 == 0 {
			filler := Segment{Start: start + 2, End: start + 3, Text: "you"}
			if words {
				filler.Words = []Word{{Start: start + 2, End: start + 2.2, Word: " you"}}
			}
			w.Tr.Segments = append(w.Tr.Segments, filler)
		}
	}
	return w
}

const filmMs = 100 * 60_000

// applyFix is HolyArrs's subtext Fix.apply, for checking a result.
func applyFix(ms int64, r FitResult) int64 {
	if r.FromFPS != 0 {
		ms = int64(float64(ms)*r.FromFPS/r.ToFPS + 0.5)
	}
	return max(ms+r.OffsetMs, 0)
}

// Combining marks stay in their word, and marks alone are none.
func TestTokensKeepMarks(t *testing.T) {
	for in, want := range map[string][]string{
		"मुझे प्यार हुआ, क्या?": {"मुझे", "प्यार", "हुआ", "क्या"}, // with conjuncts
		"كَتَبَ الرسالة":        {"كَتَبَ", "الرسالة"},
		"cafe\u0301 noir":       {"café", "noir"}, // the accent in its letter
		"❤\ufe0f love you":      {"love", "you"},
		"rock 'n' roll":         {"rock", "n", "roll"},
		"俺はOK、帰る":               {"俺は", "ok", "帰る"},
		"ラーメン 食べ":               {"ラーメ", "メン", "食べ"}, // ー goes with its character
		"うん ２０人":                {"うん", "20", "人"},
		"＜俺は帰る＞ ２０！":            {"俺は", "は帰", "帰る", "20"}, // narration, no tag
	} {
		if got := tokenList(in); !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if sh, j := overlap(tokens("तुम कहाँ जा रहे हो"), tokens("मैं तुमसे प्यार करता हूँ")); sh != 0 || j != 0 {
		t.Errorf("two unlike Hindi lines share %d words (%.2f)", sh, j)
	}
}

// A line without spaces is found by its characters among words of any length.
func TestLeadWordUnspaced(t *testing.T) {
	words := []Word{{Word: "でも"}, {Word: "俺"}, {Word: "は"}, {Word: "もう家"}, {Word: "に"}, {Word: "帰る"}}
	lead := candidates([]Cue{{Text: "俺はもう家に帰るよ"}})[0].lead
	if w, ok := leadWord(words, lead); !ok || w.Word != "俺" || len(lead) != fitLeadChars {
		t.Errorf("lead %q found at %q, %t", lead, w.Word, ok)
	}
	if w, ok := leadWord(words, []string{"は", "も", "の"}); ok {
		t.Errorf("two characters in a row are not enough, found %q", w.Word)
	}
}

// Many subtitles write don’t with a typographic apostrophe; Whisper writes
// don't.
func TestAnchorTypographicApostrophe(t *testing.T) {
	c := []Cue{{StartMs: 5000, EndMs: 7000, Text: "I don’t know what you’re talking about"}}
	if !matches(c, 0, "I don't know what you're talking about") {
		t.Errorf("no match: %q against %q", tokenList(c[0].Text), tokenList("I don't know what you're talking about"))
	}
}

func TestUnspaced(t *testing.T) {
	for _, c := range []struct {
		lang, text string
		want       bool
	}{
		{"ja", "俺はもう家に帰るよ", true}, {"zh-TW", "我要回家了 OK", true}, {"th", "ฉันจะกลับบ้านแล้ว", true},
		{"ko", "나는 이제 집에 갈게", false}, {"en", "俺はもう家に帰るよ", false}, {"ja", "I am going home now", false}, {"ja", "...", false},
		// Tags are no text, and one line of two is enough.
		{"ja", `<font color="#ffff00">俺はもう</font>`, true}, {"ja", `{\an8}{\fad(200,200)}俺は`, true}, {"ja", `<font color="#ffff00">Go home</font>`, false},
		{"zh", "我要回家了\nI am going home now, don't worry", true}, {"zh", "I am going home now, don't worry\n<i>我要回家了</i>", true},
		{"zh", "我&nbsp;&nbsp;要", true}, {"ja", "I am going home now, 俺", false},
		{"ja", "東京|I am going home now|See you there", false}, // a sign among English lines
		{"ja", "スーパーマーー Go", true}, {"ja", "ｶﾞｰ go", true}, {"zh", `我要回家了\NI am going home now, don't worry`, true},
	} {
		if got := unspaced(readText(t, "srt", strings.Split(c.text, "|")...), c.lang); got != c.want {
			t.Errorf("%s %q: %t, want %t", c.lang, c.text, got, c.want)
		}
	}
	const home, en = `{\an8\fnArial Unicode MS}我要回家了`, `{\fs12}I am going home now, don't worry`
	for _, c := range []struct {
		name string
		text []string
		want bool
	}{
		{"both in one event", []string{home + `\N` + en, en + `\n` + home}, true},
		{"an event each, at one time", []string{home, "=" + en, home, "=" + en}, true},
		{"English, with a sign or two", []string{en, en, "=" + home, en, en}, false},
	} {
		if got := unspaced(readText(t, "ass", c.text...), "zh"); got != c.want {
			t.Errorf("ass, %s: %t, want %t", c.name, got, c.want)
		}
	}
	// Many short events of something else among the lines: most letters say it.
	zh, latin := []Cue{}, []Cue{}
	for i := range int64(350) {
		zh = append(zh, readText(t, "ass", "我要回家了，你不用担心我")[0])
		zh[i].StartMs = i * 10_000
	}
	for i := range int64(500) {
		latin = append(latin, readText(t, "ass", "ka")[0])
		latin[i].StartMs = i*7_000 + 3_000
	}
	if !unspaced(slices.Concat(zh, latin), "zh") {
		t.Error("350 Chinese lines and 500 of \"ka\" don't count as Chinese")
	}
	// A song's signs, each an event, in an English one marked as Chinese; and
	// a real pair with long English lines.
	song, pair := []Cue{}, []Cue{}
	for i := range int64(400) {
		c := readText(t, "ass", "我要")[0]
		c.StartMs = i * 9_000
		song = append(song, c)
		if i < 350 {
			c = readText(t, "ass", en)[0]
			c.StartMs = i*11_000 + 4_000
			song = append(song, c)
		}
		c = readText(t, "ass", `她昨天晚上没有回家，我们都很担心\NShe didn't come home last night and all of us were terribly worried about her`)[0]
		c.StartMs = i * 9_000
		pair = append(pair, c)
	}
	if unspaced(song, "zh") || !unspaced(pair, "zh") {
		t.Errorf("English with a song's signs: %t; a pair: %t", unspaced(song, "zh"), unspaced(pair, "zh"))
	}
	// Its translation a few ms later is no line of its own.
	near := readText(t, "ass", home, "="+en, home, "="+en)
	near[1].StartMs += 40
	near[3].StartMs -= fitSameStartMs
	if !unspaced(near, "zh") {
		t.Error("a translation 40 ms later counts as a line of its own")
	}
	if near[1].StartMs, near[3].StartMs = near[1].StartMs+500, near[3].StartMs-500; unspaced(near, "zh") {
		t.Error("lines half a second apart count as one")
	}
	// A few Japanese signs in an English subtitle marked as Japanese.
	signs := []string{"I am going home now", "駅", "Don't worry about me", "I will be fine", "出口\nExit", "See you there"}
	if unspaced(readText(t, "srt", signs...), "ja") {
		t.Error("an English subtitle with Japanese signs counts as Japanese")
	}
}

// readText is a subtitle with these texts, 2 s apart; "=" before one puts it
// at the time of the one before.
func readText(t *testing.T, format string, texts ...string) []Cue {
	t.Helper()
	var b strings.Builder
	if format == "ass" {
		b.WriteString("[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n")
	}
	at := 0
	for i, s := range texts {
		s, same := strings.CutPrefix(s, "=")
		if !same {
			at += 2
		}
		if format == "ass" {
			fmt.Fprintf(&b, "Dialogue: 0,0:00:%02d.00,0:00:%02d.00,Default,,0,0,0,,%s\n", at, at+1, s)
		} else {
			fmt.Fprintf(&b, "%d\n00:00:%02d,000 --> 00:00:%02d,000\n%s\n\n", i+1, at, at+1, s)
		}
	}
	cues, err := readCues([]byte(b.String()), format)
	if err != nil || len(cues) != len(texts) {
		t.Fatalf("%d cues of %d: %v", len(cues), len(texts), err)
	}
	return cues
}

// subgen's phrases (Transcript.Subgen in every window that counts) take
// the 500 ms minimum, and like word timings leave lines up to 650 ms early
// alone; one window from elsewhere keeps the 1000 ms one.
func TestFitSubgenMinimum(t *testing.T) {
	cues := film(1, filmMs)
	marked := func(b float64) []WindowText {
		w := hear(cues, filmMs, 1, b, "en", 7)
		for i := range w {
			w[i].Tr.Subgen = true
		}
		return w
	}
	for _, c := range []struct {
		b    float64
		sync bool
	}{{0, false}, {300, false}, {450, false}, {600, false}, {800, true}, {-600, true}, {-650, true}, {900, true}} {
		r := fitSubtitle(cues, "en", marked(c.b))
		if r.Timing != "phrases" || r.Sync != c.sync {
			t.Errorf("subgen, %+.0f ms: %s; want sync %t", c.b, r, c.sync)
		}
		// Within 150 ms, as in TestFitOffsets (the simulated phrase noise).
		if c.sync && math.Abs(float64(r.OffsetMs)-c.b) > 150 {
			t.Errorf("subgen, %+.0f ms: offset %d", c.b, r.OffsetMs)
		}
	}
	// Two windows heard 800 ms off the rest are not a part of their own:
	// parts keep the 1000 ms phrase minimum (a film read by subgen).
	w := marked(2500)
	off := hear(cues, filmMs, 1, 3300, "en", 7)
	for _, i := range []int{4, 5} {
		w[i] = off[i]
		w[i].Tr.Subgen = true
	}
	if r := fitSubtitle(cues, "en", w); !r.Sync || len(r.Segments) > 1 || math.Abs(float64(r.OffsetMs)-2500) > 150 {
		t.Errorf("subgen, 2500 ms with two windows at 3300 ms: %s; want one 2500 ms shift", r)
	}
	w = marked(900)
	w[3].Tr.Subgen = false
	if r := fitSubtitle(cues, "en", w); r.Sync {
		t.Errorf("one window not from subgen, 900 ms: %s; want the 1000 ms minimum", r)
	}
}

func TestFitOffsets(t *testing.T) {
	cues := film(1, filmMs)
	for _, c := range []struct {
		name string
		b    float64 // speech = cue + b, so the fix is +b
		sync bool
	}{
		{"subtitle 2.5 s early", 2500, true},
		{"subtitle 7.34 s late", -7340, true},
		{"subtitle 9 min early", 540_000, true},
		{"in sync", 0, false},
		{"900 ms off: under the 1000 ms phrase minimum", 900, false},
		{"1100 ms off: over the phrase minimum", 1100, true},
	} {
		r := fitSubtitle(cues, "en", hear(cues, filmMs, 1, c.b, "en", 7))
		if r.Timing != "phrases" {
			t.Errorf("%s: timing %q, want phrases", c.name, r.Timing)
		}
		if r.Sync != c.sync {
			t.Errorf("%s: %s", c.name, r)
			continue
		}
		// Within 150 ms: over 20 seeds the simulated phrase noise gave
		// errors up to 110 ms (medians -20 to +35 ms).
		if c.sync && (math.Abs(float64(r.OffsetMs)-c.b) > 150 || r.FromFPS != 0) {
			t.Errorf("%s: %s; want offset %+.0f ms within 150", c.name, r, c.b)
		}
	}
}

func TestFitFrameRates(t *testing.T) {
	cues := film(2, filmMs)
	// A subtitle timed for 25 fps on a 23.976 video: speech = cue*25/23.976.
	k := 25 / (24000.0 / 1001)
	r := fitSubtitle(cues, "en", hear(cues, filmMs, k, 1200, "en", 3))
	if !r.Sync || r.FromFPS != 25 || r.ToFPS != 23.976 || math.Abs(float64(r.OffsetMs)-1200) > 100 {
		t.Fatalf("25 to 23.976 plus 1.2 s: %s", r)
	}
	// HolyArrs's own formula, applied to the result, lands the cues on the speech.
	for _, c := range cues[100:110] {
		if d := float64(applyFix(c.StartMs, r)) - (k*float64(c.StartMs) + 1200); math.Abs(d) > 150 {
			t.Errorf("cue at %d lands %.0f ms from the speech", c.StartMs, d)
		}
	}
	// The other way: a 23.976 subtitle on a 25 fps video.
	r = fitSubtitle(cues, "en", hear(cues, filmMs, 1/k, 0, "en", 4))
	if !r.Sync || r.FromFPS != 23.976 || r.ToFPS != 25 || math.Abs(float64(r.OffsetMs)) > 100 {
		t.Errorf("23.976 to 25: %s", r)
	}
}

func TestFitRefusals(t *testing.T) {
	cues := film(3, filmMs)
	cases := []struct {
		name string
		wins []WindowText
		rule string
	}{
		{"other language", hear(cues, filmMs, 1, 2500, "es", 1), "too few to compare its words with"},
		{"low language probability", func() []WindowText {
			w := hear(cues, filmMs, 1, 2500, "en", 1)
			for i := range w {
				w[i].Tr.Probability = 0.79
			}
			return w
		}(), "too few to compare its words with"},
		{"3 of 12 windows in the language", func() []WindowText {
			w := hear(cues, filmMs, 1, 2500, "en", 1)
			for i := 3; i < len(w); i++ {
				w[i].Tr.Language = "de"
			}
			return w
		}(), "only 3 of 12"},
		// Two shifts taking turns, never three windows in a row: no part,
		// so no break, and too few windows agree on one offset. (Six and
		// six in a row is a break: breaks_test.go.)
		{"alternating windows", func() []WindowText {
			a, b := hear(cues, filmMs, 1, 2000, "en", 1), hear(cues, filmMs, 1, -5000, "en", 1)
			w := append([]WindowText(nil), a...)
			for i := 1; i < len(w); i += 2 {
				w[i] = b[i]
			}
			return w
		}(), "agree"},
		{"no matching text", hear(film(99, filmMs), filmMs, 1, 2500, "en", 1), "matched lines"},
		{"failed uploads", func() []WindowText {
			w := hear(cues, filmMs, 1, 2500, "en", 1)
			for i := range 9 {
				w[i].Err = fmt.Errorf("503")
			}
			return w
		}(), "only 3 of 12"},
	}
	for _, c := range cases {
		r := fitSubtitle(cues, "en", c.wins)
		if r.Sync || !strings.Contains(r.Reason, c.rule) {
			t.Errorf("%s: %s; want refused naming %q", c.name, r, c.rule)
		}
	}
}

func TestFitNoisyWindows(t *testing.T) {
	cues := film(4, filmMs)
	w := hear(cues, filmMs, 1, 2500, "en", 5)
	// Three windows hear another film in the same language.
	other := hear(film(77, filmMs), filmMs, 1, 0, "en", 5)
	w[1], w[4], w[6] = other[1], other[4], other[6]
	r := fitSubtitle(cues, "en", w)
	if !r.Sync || math.Abs(float64(r.OffsetMs)-2500) > 100 {
		t.Errorf("3 of 12 windows wrong: %s", r)
	}
}

func TestFitRepeatedLineIsNoAnchor(t *testing.T) {
	cues := []Cue{{StartMs: 10_000, Text: "get down get down now"}, {StartMs: 50_000, Text: "get down get down now"}}
	wins := []WindowText{{BaseMs: 0, Tr: Transcript{Language: "en", Probability: 1, Segments: []Segment{{Start: 12, Text: "get down get down now"}}}}}
	if a := anchorsFor(candidates(cues), wins, []bool{true}, 1, false); len(a) != 0 {
		t.Errorf("a line said twice anchored: %+v", a)
	}
	// Two cues heard as one segment still anchor, at the first cue.
	cues = []Cue{{StartMs: 10_000, Text: "where is the car"}, {StartMs: 12_000, Text: "in the old garage"}, {StartMs: 30_000, Text: "something else entirely here"}}
	wins[0].Tr.Segments = []Segment{{Start: 11, Text: "Where is the car? In the old garage."}}
	if a := anchorsFor(candidates(cues), wins, []bool{true}, 1, false); len(a) != 1 || a[0].d != 1000 {
		t.Errorf("merged cues: %+v", a)
	}
}

// One frame rate change, with one window heard 700 ms off (real windows
// have been, see breakEndHeardShare): the odd one joins a neighbour, so two
// parts hold all twelve windows, one more than the right rate does. A real
// break holds one window more than a frame rate that half-fits it too, and
// stays a break.
func TestFitFPSWithOneOddWindow(t *testing.T) {
	const dur = 45 * 60_000
	k := 24000.0 / 1001 / 24
	cues := film(5, dur)
	wins := hearWords(cues, dur, k, 0, "en", 5)
	if r := fitSubtitle(cues, "en", wins); r.FromFPS != 23.976 || r.ToFPS != 24 || len(r.Segments) > 1 {
		t.Fatalf("no odd window: %s", r)
	}
	wins[5] = hearWords(cues, dur, k, -700, "en", 5)[5]
	if r := fitSubtitle(cues, "en", wins); r.FromFPS != 23.976 || r.ToFPS != 24 || len(r.Segments) > 1 {
		t.Errorf("window 6 heard 700 ms off: %s", r)
	}

	// changed is the film with its lines said stepMs later from minute on.
	changed := func(k float64, minute int64, stepMs float64) FitResult {
		cut := cues[slices.IndexFunc(cues, func(c Cue) bool { return c.StartMs > minute*60_000 })].StartMs
		place := func(ms int64) (float64, bool) {
			if ms >= cut {
				return k*float64(ms) + stepMs, true
			}
			return k * float64(ms), true
		}
		rnd := lcg(5)
		var wins []WindowText
		for _, st := range media.WindowStarts(dur) {
			wins = append(wins, hearWindow(cues, st, place, "en", &rnd, true))
		}
		return fitSubtitle(cues, "en", wins)
	}
	if r := changed(1, 24, -1200); r.FromFPS != 0 || len(r.Segments) != 2 {
		t.Errorf("a break in the middle: %s", r)
	}
	// Only the last window hears this one: the frame rate alone would leave
	// the lines there 900 ms off.
	if r := changed(k, 36, 900); r.Sync && len(r.Segments) < 2 {
		t.Errorf("a break only the last window hears: %s", r)
	}
}

func TestFitFPSNeedsAdvantage(t *testing.T) {
	// With only 5 usable windows a frame-rate change can't reach the 6
	// agreeing windows it needs, so it is refused.
	cues := film(5, filmMs)
	w := hear(cues, filmMs, 25/(24000.0/1001), 0, "en", 6)
	for i := 0; i < 7; i++ {
		w[i].Tr.Segments = nil
	}
	r := fitSubtitle(cues, "en", w)
	if r.Sync {
		t.Errorf("frame-rate change from 5 windows: %s", r)
	}
}

func TestFitNegativeCues(t *testing.T) {
	cues := film(6, filmMs)
	// Speech 3 s before the subtitle: the first cue (at 2 s) would go below 0.
	early := []Cue{{StartMs: 100, Text: "a"}, {StartMs: 500, Text: "b"}, {StartMs: 900, Text: "c"}}
	all := append(early, cues...)
	r := fitSubtitle(all, "en", hear(cues, filmMs, 1, -3000, "en", 8))
	if r.Sync || !strings.Contains(r.Reason, "before the start") {
		t.Errorf("three cues pushed below 0: %s", r)
	}
}

// With word timings the offset is exact although the segments are as rough
// as phrase timings, and the 300 ms minimum applies. Lines early by less
// than fitPreRollMs (speech after them, b > 0) are left alone too, as
// people's subtitles often start before the speech.
func TestFitWordTimings(t *testing.T) {
	if fitPreRollMs != 650 {
		t.Fatal("lines up to 650 ms early are left alone")
	}
	cues := film(11, filmMs)
	for _, c := range []struct {
		name string
		b    float64
		sync bool
	}{
		{"2.5 s early", 2500, true},
		{"7.34 s late", -7340, true},
		{"400 ms late: over the 300 ms word minimum", -400, true},
		{"250 ms late: under it", -250, false},
		{"250 ms early: under it", 250, false},
		{"400 ms early: under the 650 ms for early lines", 400, false},
		{"620 ms early: still under it", 620, false},
		{"700 ms early: over it", 700, true},
		{"in sync", 0, false},
	} {
		r := fitSubtitle(cues, "en", hearWords(cues, filmMs, 1, c.b, "en", 12))
		if r.Timing != "words" || r.Sync != c.sync {
			t.Errorf("%s: %s", c.name, r)
			continue
		}
		if math.Abs(float64(r.OffsetMs)-c.b) > 30 {
			t.Errorf("%s: offset %d ms, want %+.0f within 30", c.name, r.OffsetMs, c.b)
		}
	}
	// 25 to 23.976 is found with words too.
	k := 25 / (24000.0 / 1001)
	r := fitSubtitle(cues, "en", hearWords(cues, filmMs, k, -120, "en", 13))
	if !r.Sync || r.FromFPS != 25 || r.ToFPS != 23.976 || math.Abs(float64(r.OffsetMs)+120) > 30 {
		t.Errorf("words, 25 to 23.976 and -120 ms: %s", r)
	}
	// One window that heard speech without words: phrases for all, and
	// 900 ms is then under the phrase minimum.
	w := hearWords(cues, filmMs, 1, 900, "en", 14)
	w[5].Tr.Words = false
	for i := range w[5].Tr.Segments {
		w[5].Tr.Segments[i].Words = nil
	}
	if r := fitSubtitle(cues, "en", w); r.Timing != "phrases" || r.Sync {
		t.Errorf("mixed windows: %s; want phrases and no sync", r)
	}
	// Nor does one that heard only lines too short to match, without words
	// (a server answering "I'm sorry." with its segment alone): words, and
	// the 900 ms offset is fixed. Two films and an episode fell back to
	// phrases on such windows ("Roger.", "I'm sorry.").
	for _, short := range [][]string{{"Roger."}, {"I'm sorry."}, {"Scandinavia", "Oh no."}} {
		w = hearWords(cues, filmMs, 1, 900, "en", 14)
		w[5].Tr.Words = false
		w[5].Tr.Segments = nil
		for j, txt := range short {
			w[5].Tr.Segments = append(w[5].Tr.Segments, Segment{Start: float64(3 + 4*j), End: float64(4 + 4*j), Text: txt})
		}
		if r := fitSubtitle(cues, "en", w); r.Timing != "words" || !r.Sync || math.Abs(float64(r.OffsetMs)-900) > 30 {
			t.Errorf("a window of short lines %q without words: %s; want words and a 900 ms sync", short, r)
		}
	}
	// Two such windows and one silent: still words.
	w = hearWords(cues, filmMs, 1, 900, "en", 14)
	for _, i := range []int{2, 9} {
		w[i].Tr.Words = false
		w[i].Tr.Segments = []Segment{{Start: 5, End: 6, Text: "Roger."}}
	}
	w[6].Tr = Transcript{Language: "en", Probability: 0.98}
	if r := fitSubtitle(cues, "en", w); r.Timing != "words" || !r.Sync {
		t.Errorf("two short windows and a silent one: %s; want words and a sync", r)
	}
	// Only short windows without words heard anything: nothing is timed by
	// words, and too little was heard to sync.
	w = hearWords(cues, filmMs, 1, 900, "en", 14)
	for i := range w {
		w[i].Tr.Words = false
		w[i].Tr.Segments = []Segment{{Start: 5, End: 6, Text: "Roger."}}
	}
	if r := fitSubtitle(cues, "en", w); r.Timing == "words" || r.Sync {
		t.Errorf("only short windows: %s; want no word timing and no sync", r)
	}
	// A window with no speech doesn't decide the timing.
	w = hearWords(cues, filmMs, 1, 900, "en", 14)
	w[5].Tr = Transcript{Language: "en", Probability: 0.98}
	if r := fitSubtitle(cues, "en", w); r.Timing != "words" || !r.Sync {
		t.Errorf("one silent window: %s; want words and a sync", r)
	}
}

// fitInlierTolMs at its edge: 8 windows at +2000 and 4 more 560 ms away all
// agree; 640 ms away the 4 don't, which leaves 8 of 12 (under 75%).
func TestFitInlierTolerance(t *testing.T) {
	cues := film(15, filmMs)
	mix := func(d float64) FitResult {
		a, b := hearWords(cues, filmMs, 1, 2000, "en", 16), hearWords(cues, filmMs, 1, 2000+d, "en", 16)
		for _, i := range []int{1, 4, 7, 10} {
			a[i] = b[i]
		}
		return fitSubtitle(cues, "en", a)
	}
	if r := mix(560); !r.Sync || r.Inliers != 12 {
		t.Errorf("560 ms apart: %s; want 12 agreeing and a sync", r)
	}
	if r := mix(640); r.Sync || r.Inliers != 8 || !strings.Contains(r.Reason, "agree") {
		t.Errorf("640 ms apart: %s; want 8 agreeing and refused", r)
	}
}

func TestLeadWord(t *testing.T) {
	ws := func(s string) []Word {
		var out []Word
		for i, f := range strings.Fields(s) {
			out = append(out, Word{Start: float64(i), Word: " " + f})
		}
		return out
	}
	for _, c := range []struct {
		words, cue string
		at         float64
		ok         bool
	}{
		{"where is the car", "Where is the car?", 0, true},
		{"yes you know you said so", "You said so.", 3, true},      // not the first "you"
		{"okay then. Where is the car", "- Where is it?", 2, true}, // two of three lead words
		{"squirrel is the car", "Where is the car?", 0, false},     // first word misheard
		{"where now", "Where is the car?", 0, false},               // one lead word only
		{"go", "Go!", 0, true},                                     // a one-word cue needs only it
	} {
		lead := tokenList(c.cue)
		w, ok := leadWord(ws(c.words), lead[:min(len(lead), fitLeadTokens)])
		if ok != c.ok || (ok && w.Start != c.at) {
			t.Errorf("%q in %q: %+v %t; want at %v %t", c.cue, c.words, w, ok, c.at, c.ok)
		}
	}
}

// Faster-Whisper's words split at an apostrophe in French ("C", "'est"),
// and a hyphenated word is one of its words but two of a line's.
func TestLeadWordElided(t *testing.T) {
	words := []Word{{Start: 1, End: 1.1, Word: " C"}, {Start: 1.1, End: 1.3, Word: "'est"}, {Start: 1.3, End: 1.5, Word: " pas"}, {Start: 1.5, End: 1.8, Word: " vrai"}}
	if w, ok := leadWord(words, tokenList("C'est pas vrai")); !ok || w.Start != 1 {
		t.Errorf("got %+v, %v", w, ok)
	}
	words = []Word{{Start: 1, Word: " My"}, {Start: 2, Word: " co-worker"}, {Start: 3, Word: " says"}}
	if w, ok := leadWord(words, tokenList("Co-worker says")); !ok || w.Start != 2 {
		t.Errorf("hyphenated: got %+v, %v", w, ok)
	}
}

// plainWindows hears each line as one segment of its own, word for word, at
// at(its start), so only the rule under test decides.
func plainWindows(cues []Cue, lengthMs int64, at func(ms int64) float64) []WindowText {
	var wins []WindowText
	for _, base := range media.WindowStarts(lengthMs) {
		w := WindowText{BaseMs: base, Tr: Transcript{Language: "en", Probability: 0.98, Duration: 90, Words: true, WordTiming: ptr("asr")}}
		for _, c := range cues {
			if from := (at(c.StartMs) - float64(base)) / 1000; from >= 0 && from <= 87 {
				w.Tr.Segments = append(w.Tr.Segments, saidSegment(c.Text, from))
			}
		}
		wins = append(wins, w)
	}
	return wins
}

// saidSegment is text said from second from on, a word every 0.3 s.
func saidSegment(text string, from float64) Segment {
	s := Segment{Start: from, End: from, Text: text}
	for _, f := range strings.Fields(text) {
		s.Words = append(s.Words, Word{Start: s.End, End: s.End + 0.25, Word: " " + f})
		s.End += 0.3
	}
	return s
}

// matches says whether one segment, said where line i of cues is, gives an
// anchor to it.
func matches(cues []Cue, i int, said string) bool {
	w := WindowText{Tr: Transcript{Language: "en", Probability: 1, Words: true, Segments: []Segment{saidSegment(said, float64(cues[i].StartMs)/1000)}}}
	as := anchorsFor(candidates(cues), []WindowText{w}, []bool{true}, 1, true)
	return len(as) == 1 && as[0].first == i
}

func asSaid(ms int64) float64 { return float64(ms) }

// Every line twice, as in an .ass with an outline under the text: at one
// time, or a few ms apart. It is one place to match, so a sync is found and
// the text isn't another video's. The same words said again seconds later
// are two places, and tell nothing.
func TestFitLinesShownTwice(t *testing.T) {
	cues := film(5, filmMs)
	late := plainWindows(cues, filmMs, func(ms int64) float64 { return float64(ms) - 2000 })
	right := plainWindows(cues, filmMs, asSaid)
	for _, apart := range []int64{0, 40} {
		var twice []Cue
		for _, c := range cues {
			twice = append(twice, c, Cue{StartMs: c.StartMs + apart, EndMs: c.EndMs + apart, Text: c.Text})
		}
		if r := fitSubtitle(twice, "en", late); !r.Sync || abs64(r.OffsetMs+2000) > apart {
			t.Errorf("%d ms apart, 2 s late: %s", apart, r)
		}
		if ig := checkIntegrity(twice, "en", right); len(ig.Flags) > 0 {
			t.Errorf("%d ms apart, in sync: %s", apart, ig)
		}
	}
	again := append(slices.Clone(cues), moved(cues, func(_ int, ms int64) int64 { return ms + 1500 })...)
	sort.SliceStable(again, func(i, j int) bool { return again[i].StartMs < again[j].StartMs })
	if r := fitSubtitle(again, "en", late); r.Sync || r.Usable > 0 {
		t.Errorf("each line again 1.5 s later: %s", r)
	}
}
