package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"whisper-subtitles/internal/media"
)

// speechEvery is how often the fake film's speaker says a line, and
// speechLen how long each takes.
const (
	speechEvery = 4000
	speechLen   = 2500
)

// filmAV is a fake film and Whisper server for makes: line n is said from
// n*speechEvery, and Whisper hears every line inside the window it is sent.
type filmAV struct {
	dur    int64
	tracks []media.Track
	capMs  int64 // a window stops after this much audio (the 64 MiB cap)
	// broken are stretches that can't be read, from and to, in order; the
	// last one has EndOfFile when the rest of the file is gone.
	broken [][2]int64

	mu     sync.Mutex
	last   media.Window
	reads  []struct{ from, dur int64 }
	langs  []string
	names  []string // uploadName of each upload
	calls  int
	onCall func(n int) error
	// extra adds segments to what Whisper hears in a window.
	extra func(w media.Window) []Segment
	// edit changes upload n's answer last.
	edit func(n int, tr *Transcript)
}

func newFilmAV(dur int64) *filmAV {
	return &filmAV{dur: dur, tracks: []media.Track{engTrack()}}
}

func (f *filmAV) Duration() int64          { return f.dur }
func (f *filmAV) AllTracks() []media.Track { return f.tracks }
func (f *filmAV) Extract(t media.Track, from, dur, max int64, w io.Writer) (media.Window, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, struct{ from, dur int64 }{from, dur})
	end := min(from+dur, f.dur)
	win := media.Window{BaseMs: from, EndMs: end, Blocks: 10}
	if f.capMs > 0 && end-from > f.capMs {
		win.EndMs, win.Capped = from+f.capMs, true
	}
	for _, b := range f.broken {
		if b[0] <= win.BaseMs && win.BaseMs < b[1] {
			if b[1] == media.EndOfFile {
				return media.Window{}, fmt.Errorf("%w: bad element id", media.ErrCorrupt)
			}
			if win.BaseMs, win.BrokenAtStart = b[1], true; b[1] >= end {
				return media.Window{BaseMs: from, EndMs: from, BrokenTo: b[1]}, nil
			}
		} else if win.BaseMs < b[0] && b[0] < win.EndMs {
			win.EndMs, win.BrokenTo, win.Capped = b[0], b[1], false
		}
	}
	n, err := w.Write([]byte("audio"))
	win.Bytes = int64(n)
	f.last = win
	return win, err
}

func (f *filmAV) TranscribeChunk(ctx context.Context, path, lang string) (Transcript, error) {
	f.mu.Lock()
	f.calls++
	n, win, hook, extra, edit := f.calls, f.last, f.onCall, f.extra, f.edit
	f.langs = append(f.langs, lang)
	f.names = append(f.names, uploadName(ctx))
	f.mu.Unlock()
	if _, err := os.Stat(path); err != nil {
		return Transcript{}, fmt.Errorf("chunk file missing during upload: %v", err)
	}
	if hook != nil {
		if err := hook(n); err != nil {
			return Transcript{}, err
		}
	}
	tr := Transcript{Language: lang, Probability: 1, Duration: float64(win.EndMs-win.BaseMs) / 1000}
	sec := func(ms int64) float64 { return float64(ms-win.BaseMs) / 1000 }
	for i := win.BaseMs / speechEvery; i*speechEvery < win.EndMs; i++ {
		st, en := i*speechEvery, i*speechEvery+speechLen
		if st < win.BaseMs || en > win.EndMs {
			continue // cut by the window's edge
		}
		text := fmt.Sprintf(" Line %d is said here.", i)
		tr.Segments = append(tr.Segments, Segment{Start: sec(st), End: sec(en), Text: text,
			Words: []Word{{Start: sec(st), End: sec(st + 1000), Word: fmt.Sprintf(" Line %d", i)}, {Start: sec(st + 1000), End: sec(en), Word: " is said here."}}})
	}
	if extra != nil {
		tr.Segments = append(tr.Segments, extra(win)...)
	}
	tr.Words = len(tr.Segments) > 0
	if edit != nil {
		edit(n, &tr)
	}
	return tr, nil
}

type makeRig struct {
	m   *maker
	av  *filmAV
	req makeReq
	log *syncBuf
	lib string
}

func newMakeRig(t *testing.T, dur int64) *makeRig {
	t.Helper()
	lib, data := t.TempDir(), t.TempDir()
	p := filepath.Join(lib, "Film (2020)/Film (2020).mkv")
	touch(t, p)
	if err := os.WriteFile(p, []byte("not really a film"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	av := newFilmAV(dur)
	log := &syncBuf{}
	m := &maker{dataDir: data, folders: []Folder{{"movies", lib}}, asr: av, queue: newASRQueue(), cache: newMadeCache(data),
		logf: func(f string, a ...any) { fmt.Fprintf(log, f+"\n", a...) },
		open: func(string) (video, io.Closer, error) { return av, io.NopCloser(nil), nil }}
	k := offerKey{Track: 1, Lang: "en", Size: fi.Size(), MTime: fi.ModTime().Unix()}
	return &makeRig{m: m, av: av, log: log, lib: lib,
		req: makeReq{Key: k.String(), Language: "en", FileID: 70, Folder: "movies", Path: "Film (2020)/Film (2020).mkv"}}
}

func (r *makeRig) run() ([]byte, error) { return r.m.make(context.Background(), r.req) }

// wantEveryLine checks the subtitle has every line the film says, once
// each, in order, at the time it is said.
func wantEveryLine(t *testing.T, b []byte, dur int64) {
	t.Helper()
	cues := parseSRTBack(t, b)
	checkCueLimits(t, cues)
	want := int((dur-speechLen)/speechEvery) + 1 // lines said whole before the end
	if len(cues) != want {
		t.Fatalf("%d lines, want %d", len(cues), want)
	}
	for i, c := range cues {
		if c.Text != fmt.Sprintf("Line %d is said here.", i) || c.StartMs != int64(i)*speechEvery {
			t.Fatalf("line %d: %q at %d", i, c.Text, c.StartMs)
		}
	}
}

func TestMakeChunkPlan(t *testing.T) {
	if chunkMs != 90_000 || chunkPadMs != 15_000 || uploadCapBytes != 64<<20 || minWindowMs != 30_000 || asrChunkTimeout != asrUploadTimeout {
		t.Fatal("chunks must be 90 s with 15 s pads, 64 MiB, 30 s at least")
	}
	for _, c := range []struct {
		dur    int64
		chunks int
	}{{60_000, 1}, {5 * 60_000, 4}, {2 * 3_600_000, 80}, {3 * 3_600_000, 120}, {105_000, 1}, {105_001, 2}} {
		r := newMakeRig(t, c.dur)
		b, err := r.run()
		if err != nil {
			t.Fatalf("%d ms: %v", c.dur, err)
		}
		wantEveryLine(t, b, c.dur)
		// Chunks end in a pause near 90 s, so there may be some more or less.
		if r.av.calls != len(r.av.reads) || r.av.calls < c.chunks-c.chunks/30 || r.av.calls > c.chunks+c.chunks/30 {
			t.Errorf("%d ms: %d uploads, want about %d", c.dur, r.av.calls, c.chunks)
		}
		start := int64(0)
		for i, rd := range r.av.reads {
			if i > 0 {
				next := rd.from + chunkPadMs
				if own := next - start; own < chunkMs-cutPauseMs || own > chunkMs+cutPauseMs || next%speechEvery < speechLen {
					t.Errorf("%d ms: chunk %d ends at %d, %d ms after it starts", c.dur, i-1, next, own)
				}
				start = next
			}
			if wantFrom := max(0, start-chunkPadMs); rd.from != wantFrom || rd.dur != start+chunkMs+chunkPadMs-wantFrom {
				t.Errorf("%d ms: chunk %d read %+v", c.dur, i, rd)
			}
		}
		for _, l := range r.av.langs {
			if l != "en" {
				t.Errorf("upload without its language: %q", l)
			}
		}
		left, _ := filepath.Glob(filepath.Join(r.m.dataDir, windowPattern))
		if len(left) != 0 {
			t.Errorf("audio files left: %v", left)
		}
	}
}

// A lossless track fills 64 MiB early: the next chunk starts where that
// one really ended, and nothing is lost or said twice.
func TestMakeCappedChunks(t *testing.T) {
	r := newMakeRig(t, 3_600_000)
	r.av.capMs = 100_000 // a window would be 120 s
	b, err := r.run()
	if err != nil {
		t.Fatal(err)
	}
	wantEveryLine(t, b, 3_600_000)
	if r.av.calls <= 3_600_000/chunkMs {
		t.Errorf("%d uploads for 1 h in pieces capped at 100 s", r.av.calls)
	}
	if got := r.av.reads[1].from + chunkPadMs; got < 100_000-chunkPadMs-cutPauseMs || got > 100_000-chunkPadMs+cutPauseMs {
		t.Errorf("second chunk starts at %d, want about %d", got, 100_000-chunkPadMs)
	}
}

func TestMakeCappedTooShort(t *testing.T) {
	r := newMakeRig(t, 3_600_000)
	r.av.capMs = 40_000 // owns 25 s: under 30 s
	if _, err := r.run(); !errors.Is(err, errMakeRule) || !strings.Contains(err.Error(), "too large per second") {
		t.Fatalf("got %v", err)
	}
	if r.av.calls != 0 {
		t.Errorf("%d uploads", r.av.calls)
	}
}

// Where a video is damaged nothing is written, and the lines before and after
// are all there; only a video with too much of that gets no subtitle.
func TestMakeDamagedVideo(t *testing.T) {
	const dur = 3_600_000
	for name, tc := range map[string]struct {
		broken  [][2]int64
		capMs   int64
		refused bool
	}{
		"one spot":                        {broken: [][2]int64{{1_800_500, 1_806_000}}},
		"at a cut":                        {broken: [][2]int64{{88_000, 93_000}}},
		"just after a piece begins":       {broken: [][2]int64{{91_000, 95_000}}},
		"longer than a pad":               {broken: [][2]int64{{600_000, 640_000}}},
		"longer than a piece":             {broken: [][2]int64{{600_000, 800_000}}},
		"two in one piece":                {broken: [][2]int64{{610_000, 612_000}, {616_000, 620_000}}},
		"at the start":                    {broken: [][2]int64{{0, 7_000}}},
		"the start gone, over two pieces": {broken: [][2]int64{{0, 200_000}}},
		"a third gone at the start":       {broken: [][2]int64{{0, 1_200_000}}, refused: true},
		"the last minute gone":            {broken: [][2]int64{{3_540_000, media.EndOfFile}}},
		"the last seconds gone":           {broken: [][2]int64{{3_595_000, media.EndOfFile}}},
		"in a track sent in less at once": {broken: [][2]int64{{600_000, 604_000}}, capMs: 100_000},
		"too much of it":                  {broken: [][2]int64{{600_000, 1_000_000}}, refused: true},
		"a quarter gone":                  {broken: [][2]int64{{2_700_000, media.EndOfFile}}, refused: true},
	} {
		r := newMakeRig(t, dur)
		r.av.broken, r.av.capMs = tc.broken, tc.capMs
		b, err := r.run()
		if tc.refused {
			calls := r.av.calls
			_, again := r.run()
			if !errors.Is(err, errMakeRule) || !errors.Is(again, errMakeRule) || !strings.Contains(err.Error(), "damaged") || r.av.calls != calls {
				t.Errorf("%s: %v, then %v after %d more uploads", name, err, again, r.av.calls-calls)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var want []int64
	lines:
		for at := int64(0); at+speechLen <= dur; at += speechEvery {
			for _, s := range tc.broken {
				if at < s[1] && at+speechLen > s[0] {
					continue lines
				}
			}
			want = append(want, at)
		}
		cues := parseSRTBack(t, b)
		checkCueLimits(t, cues)
		var got []int64
		for _, c := range cues {
			got = append(got, c.StartMs)
		}
		if !slices.EqualFunc(got, want, func(a, b int64) bool { return abs64(a-b) <= 200 }) {
			t.Errorf("%s: %d lines, want %d", name, len(got), len(want))
			for i := range want {
				if i >= len(got) || abs64(got[i]-want[i]) > 200 {
					t.Logf("  from line %d, said at %d", i, want[i])
					break
				}
			}
		}
		if n := strings.Count(r.log.String(), "the video is damaged from"); n != len(tc.broken) {
			t.Errorf("%s: %d damaged spots in the log:\n%s", name, n, r.log)
		}
	}
}

// Refused before anything is read or sent.
func TestMakeRefusals(t *testing.T) {
	cases := []struct {
		name string
		edit func(r *makeRig)
		want string
	}{
		{"not a key", func(r *makeRig) { r.req.Key = "track-2:en" }, "not one of this plugin's keys"},
		{"other language", func(r *makeRig) { r.req.Language = "fr" }, "offer was for en"},
		{"video changed", func(r *makeRig) {
			os.WriteFile(filepath.Join(r.lib, r.req.Path), []byte("an upgraded film, larger"), 0o644)
		}, "changed since the search"},
		{"no folder", func(r *makeRig) { r.req.Folder = "" }, "none of the plugin's folders"},
		{"unknown folder", func(r *makeRig) { r.req.Folder = "shows" }, "not approved"},
		{"escaping path", func(r *makeRig) { r.req.Path = "../etc/passwd" }, "refused path"},
		{"track gone", func(r *makeRig) { r.av.tracks[0].Number = 2 }, "no track 1"},
		{"commentary now", func(r *makeRig) { r.av.tracks[0].Commentary = true }, "not a dialogue"},
		{"other language now", func(r *makeRig) { r.av.tracks[0].Language = "ger" }, "not en"},
		{"no duration", func(r *makeRig) { r.av.dur = 0 }, "duration is unknown"},
	}
	for _, c := range cases {
		r := newMakeRig(t, 600_000)
		c.edit(r)
		_, err := r.run()
		if !errors.Is(err, errMakeRule) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
		if r.av.calls != 0 {
			t.Errorf("%s: %d uploads", c.name, r.av.calls)
		}
	}
}

// A Bokmål track, by the key 2.1.1 gave it too, is sent as Whisper's
// Norwegian, and asking for the other name of it sends nothing again. A key
// for a language Whisper doesn't have, offered before, is refused.
func TestMakeNorwegian(t *testing.T) {
	r := newMakeRig(t, 600_000)
	r.av.tracks[0].Language = "nob"
	r.req.Key, r.req.Language = strings.Replace(r.req.Key, ":en:", ":nb:", 1), "nb"
	b, err := r.run()
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range r.av.langs {
		if l != "no" {
			t.Fatalf("sent as %q, want no", r.av.langs)
		}
	}
	calls := r.av.calls
	r.req.Language = "no"
	if b2, err := r.run(); err != nil || string(b2) != string(b) || r.av.calls != calls {
		t.Errorf("asked for no: %v, %d more uploads", err, r.av.calls-calls)
	}

	r = newMakeRig(t, 600_000)
	r.av.tracks[0].Language = "gle"
	r.req.Key, r.req.Language = strings.Replace(r.req.Key, ":en:", ":ga:", 1), "ga"
	if _, err := r.run(); !errors.Is(err, errMakeRule) || !strings.Contains(err.Error(), "doesn't have the language") || r.av.calls != 0 {
		t.Errorf("an Irish key: %v, %d uploads", err, r.av.calls)
	}
}

// A second ask for the same key answers from the data folder.
func TestMakeCached(t *testing.T) {
	r := newMakeRig(t, 1_200_000)
	b1, err := r.run()
	if err != nil {
		t.Fatal(err)
	}
	calls := r.av.calls
	if got, ok := r.m.cached(r.req); !ok || string(got) != string(b1) {
		t.Fatal("not cached")
	}
	b2, err := r.run()
	if err != nil || string(b2) != string(b1) || r.av.calls != calls {
		t.Fatalf("second make: %v, %d more uploads", err, r.av.calls-calls)
	}
	// Once the video changes, the old subtitle is never handed out.
	p := filepath.Join(r.lib, r.req.Path)
	if err := os.WriteFile(p, []byte("an upgraded film, larger"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.m.cached(r.req); ok {
		t.Error("cached subtitle of the old video handed out")
	}
	if _, err := r.run(); !errors.Is(err, errMakeRule) {
		t.Errorf("make after the change: %v", err)
	}
	// Another file id with the same key is another make.
	other := r.req
	other.FileID = 71
	if _, ok := r.m.cached(other); ok {
		t.Error("cached across files")
	}
	if _, err := os.Stat(r.m.cache.workDir(madeID(r.req.FileID, r.req.Key))); !os.IsNotExist(err) {
		t.Errorf("work folder kept after the subtitle was saved: %v", err)
	}
}

// A stop after chunk 3 resumes at chunk 4, and the result is whole.
func TestMakeResumes(t *testing.T) {
	r := newMakeRig(t, 2*3_600_000)
	if _, err := r.run(); err != nil {
		t.Fatal(err)
	}
	before := r.av.reads // of a make nothing stopped
	r = newMakeRig(t, 2*3_600_000)
	r.av.onCall = func(n int) error {
		if n == 4 {
			return fmt.Errorf("%w: server went away", ErrASR)
		}
		return nil
	}
	if _, err := r.run(); !errors.Is(err, ErrASR) || !strings.Contains(err.Error(), "chunk 4") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(r.log.String(), "resuming") {
		t.Errorf("a first make logged a resume: %s", r.log)
	}
	r.av.onCall = nil
	r.av.reads = nil
	b, err := r.run()
	if err != nil {
		t.Fatal(err)
	}
	wantEveryLine(t, b, 2*3_600_000)
	if len(r.av.reads) != len(before)-3 || r.av.reads[0] != before[3] {
		t.Errorf("resumed with %d reads from %+v, want %d from %+v", len(r.av.reads), r.av.reads[0], len(before)-3, before[3])
	}
	want := fmt.Sprintf("Film (2020).mkv, en: resuming at chunk 4 of about %d (%s); 3 chunks reused from before\n", 2*3_600_000/chunkMs, srtStamp(before[3].from+chunkPadMs))
	if strings.Count(r.log.String(), "resuming") != 1 || !strings.Contains(r.log.String(), want) {
		t.Errorf("log: %s\nwant %q", r.log, want)
	}
}

// Segments Whisper marks as not speech are left out and counted.
func TestMakeDropsNotSpeech(t *testing.T) {
	r := newMakeRig(t, 3*chunkMs)
	r.av.extra = func(w media.Window) []Segment {
		// 3 s past a line's start, after it ends and before the next.
		at := float64((3000-w.BaseMs%speechEvery+speechEvery)%speechEvery) / 1000
		return []Segment{
			{Start: at + 20, End: at + 20.5, Text: "Thanks for watching!", NoSpeechProb: f64(0.95)},
			{Start: at + 40, End: at + 40.5, Text: "[music]", NoSpeechProb: f64(0.7), AvgLogprob: f64(-1.4)},
		}
	}
	b, err := r.run()
	if err != nil {
		t.Fatal(err)
	}
	wantEveryLine(t, b, 3*chunkMs)
	if !strings.Contains(r.log.String(), "6 segments dropped as not speech") {
		t.Errorf("log: %s", r.log)
	}
}

// A film where Whisper hears nothing gets no subtitle.
func TestMakeNoSpeechError(t *testing.T) {
	r := newMakeRig(t, 3_600_000)
	r.m.asr = silentASR{}
	if _, err := r.run(); !errors.Is(err, errNoSpeech) || !strings.Contains(err.Error(), "in en") {
		t.Fatalf("got %v", err)
	}
	// Asked again, every chunk is already written: none is sent again.
	r.m.asr = r.av
	if _, err := r.run(); !errors.Is(err, errNoSpeech) || r.av.calls != 0 {
		t.Fatalf("got %v after %d uploads", err, r.av.calls)
	}
	if want := fmt.Sprintf("all %d chunks reused from before", 3_600_000/chunkMs); !strings.Contains(r.log.String(), want) || strings.Contains(r.log.String(), "resuming") {
		t.Errorf("log: %s", r.log)
	}
}

// HolyArrs asks a week later for a subtitle it has wanted for long: only what
// was missing goes out again. The first try's server heard nothing in one piece,
// which is asked for again too, since it may have been the server's fault.
func TestMakeWeekLater(t *testing.T) {
	r := newMakeRig(t, 3_600_000)
	r.av.onCall = func(n int) error {
		if n == 41 { // the last piece
			return errASRFailed
		}
		return nil
	}
	if _, err := r.run(); err == nil {
		t.Fatal("want a failure at the last piece")
	}
	id := madeID(r.req.FileID, r.req.Key)
	ch, ok := r.m.cache.chunk(id, 20)
	if !ok {
		t.Fatal("no chunk 21")
	}
	if err := r.m.cache.putChunk(id, 20, chunkFile{Start: ch.Start, Next: ch.Next}); err != nil {
		t.Fatal(err)
	}
	later := func(days int) {
		r.m.cache.now = func() time.Time { return time.Now().Add(time.Duration(days) * 24 * time.Hour) }
		if err := r.m.cache.prune(); err != nil {
			t.Fatal(err)
		}
	}
	later(7)
	r.av.onCall, r.av.calls = nil, 0
	b, err := r.run()
	if err != nil || r.av.calls != 2 {
		t.Fatalf("%d uploads a week later (%v), want 2; %s", r.av.calls, err, r.log)
	}
	wantEveryLine(t, b, 3_600_000)
	// Finished after HolyArrs stopped waiting, it is there a week later.
	later(14)
	if _, ok := r.m.cached(r.req); !ok {
		t.Error("the finished subtitle is gone a week later")
	}
}

// fewLines hears one line in the whole film and only noise in the rest.
type fewLines struct{ calls int }

func (f *fewLines) TranscribeChunk(ctx context.Context, path, lang string) (Transcript, error) {
	f.calls++
	tr := Transcript{Language: lang, Probability: 1, Duration: 120}
	if f.calls == 1 {
		tr.Segments = []Segment{{Start: 20, End: 22, Text: "Hello there."}}
	}
	return tr, nil
}

// A piece without audio, or too damaged to read, wasn't heard, so it doesn't
// make a server that hears nothing look like one that works.
func TestChunkNothing(t *testing.T) {
	var hole chunkFile
	hole.damaged(0, 200_000)
	for want, chs := range map[bool][]chunkFile{
		true:  {{}, {Notes: []string{noAudioNote}}, hole},
		false: {{Notes: []string{droppedNote + "2"}}, {Notes: append([]string{droppedNote + "1"}, hole.Notes...)}, {Segs: make([]tSeg, 1)}, {Left: make([]tSeg, 1)}},
	} {
		for _, ch := range chs {
			if ch.nothing() != want {
				t.Errorf("%+v: %t", ch, !want)
			}
		}
	}
}

// A film with almost no speech is known to be quiet for 15 days, however
// often it is asked for. A server that heard nothing at all may be the one at
// fault: once it works, the film is written within days.
func TestMakeQuietFilm(t *testing.T) {
	day := func(r *makeRig, n int) {
		r.m.cache.now = func() time.Time { return time.Now().Add(time.Duration(n)*24*time.Hour + time.Hour) }
		if err := r.m.cache.prune(); err != nil {
			t.Fatal(err)
		}
	}
	r := newMakeRig(t, 3_600_000)
	few := &fewLines{}
	r.m.asr = few
	if _, err := r.run(); !errors.Is(err, errNoSpeech) {
		t.Fatalf("got %v", err)
	}
	all := few.calls
	few.calls = 0
	for _, d := range []int{1, 7, 14} {
		day(r, d)
		if _, err := r.run(); !errors.Is(err, errNoSpeech) || few.calls != 0 {
			t.Fatalf("day %d: %v after %d uploads, want none", d, err, few.calls)
		}
	}
	day(r, 21)
	if _, err := r.run(); !errors.Is(err, errNoSpeech) || few.calls != all {
		t.Errorf("day 21: %v after %d uploads, want all %d again, the piece with a line too", err, few.calls, all)
	}

	r = newMakeRig(t, 3_600_000)
	r.m.asr = silentASR{}
	if _, err := r.run(); !errors.Is(err, errNoSpeech) {
		t.Fatalf("got %v", err)
	}
	r.m.asr = r.av
	day(r, 2)
	if _, err := r.run(); err != nil {
		t.Errorf("no subtitle two days after a server that heard nothing: %v", err)
	}
}

// The note of a quiet film holds for the server that heard it: another one is
// asked at once. The server's address isn't written down.
func TestMakeQuietOtherServer(t *testing.T) {
	r := newMakeRig(t, 3_600_000)
	r.m.server = "http://me:secret@whisper.lan:9000"
	r.m.asr = &fewLines{}
	if _, err := r.run(); !errors.Is(err, errNoSpeech) {
		t.Fatalf("got %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(r.m.cache.workDir(madeID(r.req.FileID, r.req.Key)), quietFile)); err != nil || strings.Contains(string(b), "whisper.lan") || strings.Contains(string(b), "secret") {
		t.Errorf("the note %q (%v) names the server", b, err)
	}
	r.m.asr = r.av
	if _, err := r.run(); !errors.Is(err, errNoSpeech) || r.av.calls != 0 {
		t.Fatalf("same server: %v after %d uploads", err, r.av.calls)
	}
	r.m.server = "http://other.lan:9000"
	b, err := r.run()
	if err != nil {
		t.Fatalf("another server: %v", err)
	}
	wantEveryLine(t, b, 3_600_000)
}

// silentASR hears nothing.
type silentASR struct{}

func (s silentASR) TranscribeChunk(ctx context.Context, path, lang string) (Transcript, error) {
	return Transcript{Language: lang, Probability: 1, Duration: 600}, nil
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

// Fillers at edges are logged one by one and counted per make.
func TestMakeLogsEdgeFillers(t *testing.T) {
	r := newMakeRig(t, 3*chunkMs)
	r.av.extra = func(w media.Window) []Segment {
		if w.BaseMs != 0 {
			return nil
		}
		// The first upload: 30 s is a mark, 45 s is not.
		return []Segment{{Start: 30, End: 30.5, Text: " you"}, {Start: 45, End: 45.5, Text: " you"}}
	}
	b, err := r.run()
	if err != nil {
		t.Fatal(err)
	}
	// One "you" is kept, the one at 45 s: it may share a cue with the line
	// said just before it (mergeShort). The one at 30 s is dropped.
	cues := parseSRTBack(t, b)
	var at []int64
	for _, c := range cues {
		for _, w := range strings.Fields(c.Text) {
			if w == "you" {
				at = append(at, c.StartMs)
			}
		}
	}
	if len(at) != 1 || at[0] > 45_000 || at[0] < 44_000 {
		t.Errorf("yous kept in cues starting at %v, want one, in the cue that holds 45 s", at)
	}
	if !strings.Contains(r.log.String(), `dropped "you" at 00:00:30,000, 30.0 s into the upload`) ||
		!strings.Contains(r.log.String(), "0 segments dropped as not speech, 1 as filler at a piece edge") {
		t.Errorf("log: %s", r.log)
	}
}

func TestOfferKey(t *testing.T) {
	k := offerKey{Track: 12, Lang: "en", Size: 54_321_987_654, MTime: 1_764_150_000}
	s := k.String()
	if s != "v1:t12:en:54321987654:1764150000" || len(s) > 200 {
		t.Errorf("key %q", s)
	}
	back, err := parseKey(s)
	if err != nil || back != k {
		t.Errorf("parsed %+v, %v", back, err)
	}
	for _, bad := range []string{"", "track-2:en", "v1:t2:EN:1:2", "v1:t2:en:1", "v1:t2:en:1:2:3", "v1:t2:en:-1:2", "v2:t2:en:1:2"} {
		if _, err := parseKey(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestCachePrune(t *testing.T) {
	dir := t.TempDir()
	c := newMadeCache(dir)
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	put := func(i int, age time.Duration) string {
		at := now.Add(-age)
		c.now = func() time.Time { return at }
		id := madeID(int64(i), "k")
		if err := c.put(id, int64(i), "k", []byte("1\n00:00:01,000 --> 00:00:02,000\nx\n")); err != nil {
			t.Fatal(err)
		}
		c.now = func() time.Time { return now }
		return id
	}
	old := put(1, 15*24*time.Hour+time.Minute)
	fresh := put(2, 15*24*time.Hour-time.Minute)
	for i := range madeMax {
		put(100+i, time.Duration(i)*time.Second)
	}
	// An unfinished make: one from 15 days ago, one a little older.
	if err := c.openWork("w1", 5, "k"); err != nil {
		t.Fatal(err)
	}
	if err := c.openWork("w2", 6, "k"); err != nil {
		t.Fatal(err)
	}
	used := func(id string, age time.Duration) { os.Chtimes(c.workDir(id), now.Add(-age), now.Add(-age)) }
	used("w1", 15*24*time.Hour-time.Minute)
	used("w2", 15*24*time.Hour+time.Minute)
	if err := c.prune(); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.get(old, 1, "k"); ok {
		t.Error("over 15 days kept")
	}
	if _, ok := c.get(fresh, 2, "k"); ok {
		t.Error("201st newest kept")
	}
	if _, ok := c.get(madeID(100, "k"), 100, "k"); !ok {
		t.Error("newest dropped")
	}
	ents, _ := os.ReadDir(c.madeDir())
	if len(ents) != 2*madeMax {
		t.Errorf("%d files kept, want %d", len(ents), 2*madeMax)
	}
	if _, err := os.Stat(c.workDir("w1")); err != nil {
		t.Error("work folder of the last 15 days removed")
	}
	if _, err := os.Stat(c.workDir("w2")); !os.IsNotExist(err) {
		t.Error("work folder of over 15 days ago kept")
	}
	// The unfinished makes used last are kept, workMax of them.
	for i := range workMax {
		id := fmt.Sprintf("x%d", i)
		if err := c.openWork(id, 7, "k"); err != nil {
			t.Fatal(err)
		}
		used(id, time.Duration(i)*time.Hour)
	}
	if err := c.prune(); err != nil {
		t.Fatal(err)
	}
	if works, _ := os.ReadDir(filepath.Join(dir, workDirName)); len(works) != workMax {
		t.Errorf("%d work folders kept, want %d", len(works), workMax)
	}
	if _, err := os.Stat(c.workDir("w1")); !os.IsNotExist(err) {
		t.Error("the work folder used longest ago kept past workMax")
	}
	if madeKeep != 15*24*time.Hour || madeMax != 200 || workKeep != 15*24*time.Hour || workMax != 50 || emptyKeep != 2*24*time.Hour {
		t.Error("keep both 15 days, 200 subtitles, 50 work folders, empty chunks 2 days")
	}
}

// A make keeps going through a Whisper outage: no upload is sent while it
// can't be reached, and it carries on when GET /asr answers.
func TestMakeWaitsForWhisper(t *testing.T) {
	r := newMakeRig(t, 3*chunkMs)
	d := &downServer{up: atomic.Bool{}}
	d.up.Store(true)
	r.m.queue.watchDown(d.probe, r.m.logf)
	r.m.queue.probeEvery = 20 * time.Millisecond
	r.av.onCall = func(n int) error {
		if n == 2 {
			d.up.Store(false)
			go func() { time.Sleep(150 * time.Millisecond); d.up.Store(true) }()
		}
		if !d.up.Load() {
			return fmt.Errorf("%w (dial tcp: connection refused)", errASRDown)
		}
		return nil
	}
	b, err := r.run()
	if err != nil {
		t.Fatal(err)
	}
	wantEveryLine(t, b, 3*chunkMs)
	if r.av.calls != 4 { // chunk 2 twice
		t.Errorf("%d uploads, want 4", r.av.calls)
	}
	if l := r.log.String(); strings.Count(l, "went away") != 1 || strings.Count(l, "is back after") != 1 {
		t.Errorf("log: %s", l)
	}
}

// Still down when HolyArrs stops waiting: the make fails and keeps its
// finished chunks, and the next ask resumes from them.
func TestMakeGivesUpWhileDown(t *testing.T) {
	r := newMakeRig(t, 4*chunkMs)
	d := &downServer{}
	d.up.Store(true)
	r.m.queue.watchDown(d.probe, r.m.logf)
	r.m.queue.probeEvery = 20 * time.Millisecond
	r.av.onCall = func(n int) error {
		if n >= 3 {
			d.up.Store(false)
		}
		if !d.up.Load() {
			return fmt.Errorf("%w (dial tcp: connection refused)", errASRDown)
		}
		return nil
	}
	giveUp := time.Now().Add(150 * time.Millisecond)
	_, err := r.m.make(withGiveUp(context.Background(), func() time.Time { return giveUp }), r.req)
	if !errors.Is(err, errASRDown) || !strings.Contains(err.Error(), "chunk 3") || time.Now().Before(giveUp) {
		t.Fatalf("got %v", err)
	}
	if r.av.calls != 3 {
		t.Errorf("%d uploads, want 3 (none while down)", r.av.calls)
	}
	id := madeID(r.req.FileID, r.req.Key)
	for i := range 2 {
		if _, ok := r.m.cache.chunk(id, i); !ok {
			t.Errorf("chunk %d was not kept", i+1)
		}
	}
	r.av.onCall = nil
	d.up.Store(true)
	r.m.queue.cameBack()
	b, err := r.run()
	if err != nil {
		t.Fatal(err)
	}
	wantEveryLine(t, b, 4*chunkMs)
	if !strings.Contains(r.log.String(), "resuming at chunk 3 of about 4") {
		t.Errorf("log: %s", r.log)
	}
}

// A folder that is away when a make starts is waited for as long as HolyArrs
// waits: a failed make would hold the language back for a day.
func TestMakeWaitsForFolder(t *testing.T) {
	r := newMakeRig(t, 2*chunkMs)
	r.m.folderWait = 10 * time.Millisecond
	if err := os.Rename(r.lib, r.lib+".away"); err != nil {
		t.Fatal(err)
	}
	giveUp := time.Now().Add(50 * time.Millisecond)
	ctx := withGiveUp(context.Background(), func() time.Time { return giveUp })
	if _, err := r.m.make(ctx, r.req); !errors.Is(err, errFolderAway) {
		t.Fatalf("away for good: %v", err)
	}
	giveUp = time.Now().Add(time.Minute)
	go func() { time.Sleep(50 * time.Millisecond); os.Rename(r.lib+".away", r.lib) }()
	b, err := r.m.make(ctx, r.req)
	if err != nil {
		t.Fatal(err)
	}
	wantEveryLine(t, b, 2*chunkMs)
}

// A busy server makes a make wait out the backoff and send the chunk again,
// keeping its pieces; it fails only when the pause would run past
// HolyArrs's wait.
func TestMakeWaitsOutBackoff(t *testing.T) {
	r := newMakeRig(t, 3*chunkMs)
	r.m.queue = newASRQueueWith(100*time.Millisecond, time.Second)
	r.av.onCall = func(n int) error {
		if n == 2 {
			return fmt.Errorf("%w (10m0s): context deadline exceeded", errASRTimeout)
		}
		return nil
	}
	giveUp := time.Now().Add(time.Hour)
	t0 := time.Now()
	b, err := r.m.make(withGiveUp(context.Background(), func() time.Time { return giveUp }), r.req)
	if err != nil {
		t.Fatal(err)
	}
	wantEveryLine(t, b, 3*chunkMs)
	if r.av.calls != 4 || time.Since(t0) < 100*time.Millisecond {
		t.Errorf("%d uploads in %s; want 4, with the 100ms pause", r.av.calls, time.Since(t0))
	}
	if !strings.Contains(r.log.String(), "no uploads for 100ms, then the chunk at 00:01:31,335 is sent again") {
		t.Errorf("log: %s", r.log)
	}

	// The pause would end after HolyArrs stops waiting: fail now, keep chunk 1.
	r = newMakeRig(t, 3*chunkMs)
	r.m.queue = newASRQueueWith(time.Hour, time.Hour)
	r.av.onCall = func(n int) error {
		if n >= 2 {
			return fmt.Errorf("%w (10m0s): context deadline exceeded", errASRTimeout)
		}
		return nil
	}
	giveUp = time.Now().Add(30 * time.Minute)
	t0 = time.Now()
	_, err = r.m.make(withGiveUp(context.Background(), func() time.Time { return giveUp }), r.req)
	if !errors.Is(err, errASRTimeout) || r.av.calls != 2 || time.Since(t0) > 5*time.Second {
		t.Fatalf("got %v after %d uploads in %s", err, r.av.calls, time.Since(t0))
	}
	if _, ok := r.m.cache.chunk(madeID(r.req.FileID, r.req.Key), 0); !ok {
		t.Error("chunk 1 was not kept")
	}
	if !strings.Contains(r.log.String(), "the pause of 1h0m0s runs past HolyArrs's wait") {
		t.Errorf("log: %s", r.log)
	}
}

// Each make upload is named by its chunk, for the Whisper client's log.
func TestMakeNamesUploads(t *testing.T) {
	r := newMakeRig(t, 3*chunkMs)
	if _, err := r.run(); err != nil {
		t.Fatal(err)
	}
	if len(r.av.names) != 3 || r.av.names[1] != "Film (2020).mkv, en, chunk 2 at 00:01:31,335" {
		t.Errorf("names %q", r.av.names)
	}
}

// A make settles its word timing on the first chunk that can tell and keeps
// it, a resumed make included, so cues never jump 0.17 s partway through.
// Chunk 1 has too few word times (DTW assumed), chunk 2 has aligned words
// (off the 20 ms grid), and chunks 3 on have few words on the grid, which
// alone would assume DTW again.
func TestMakeSettlesWordTiming(t *testing.T) {
	r := newMakeRig(t, 400_000)
	few := func(tr *Transcript) { // one segment's words: 4 times, on the grid
		for i := range tr.Segments {
			if i > 0 {
				tr.Segments[i].Words = nil
			}
		}
	}
	r.av.edit = func(n int, tr *Transcript) {
		if n == 2 {
			for i := range tr.Segments {
				for j := range tr.Segments[i].Words {
					tr.Segments[i].Words[j].Start += 0.007
					tr.Segments[i].Words[j].End += 0.007
				}
			}
			return
		}
		few(tr)
	}
	r.av.onCall = func(n int) error {
		if n == 3 {
			return fmt.Errorf("%w: cut off for the test", errASRLost)
		}
		return nil
	}
	if _, err := r.run(); err == nil {
		t.Fatal("want the make cut off at chunk 3")
	}
	// The two chunks kept for the resume carry the decision.
	id := madeID(r.req.FileID, r.req.Key)
	for i, w := range []struct {
		lead    float64
		settled bool
	}{{wordLeadSec, false}, {alignLeadSec, true}} {
		ch, ok := r.m.cache.chunk(id, i)
		if !ok || !near(ch.Lead, w.lead) || ch.Settled != w.settled {
			t.Errorf("chunk %d (kept %t): lead %v settled %t; want %v %t (%s)", i+1, ok, ch.Lead, ch.Settled, w.lead, w.settled, ch.Timing)
		}
	}
	// Resumed: chunks 3 on keep the alignment chunk 2 settled, so nothing
	// new is logged for them (their own few words would say DTW).
	r.av.onCall = nil
	resumed, err := r.run()
	if err != nil {
		t.Fatal(err)
	}
	// The same answers made in one go give the same subtitle.
	whole := newMakeRig(t, 400_000)
	whole.av.edit = r.av.edit
	once, err := whole.run()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(resumed, once) {
		t.Errorf("resumed make differs from one made in one go:\n%s\n---\n%s", resumed, once)
	}
	log := r.log.String()
	if !strings.Contains(log, "chunk 1: word timing: dtw by default") || !strings.Contains(log, "chunk 2: word timing: alignment by grid 0%") ||
		strings.Contains(log, "chunk 3: word timing") || strings.Contains(log, "chunk 4: word timing") {
		t.Errorf("log:\n%s", log)
	}
}

// A make from mixed answers logs each mark's move, never one figure for
// every word.
func TestMakeMixedWordTiming(t *testing.T) {
	r := newMakeRig(t, 200_000)
	r.av.edit = func(n int, tr *Transcript) {
		tr.WordTiming = ptr("mixed")
		for i := range tr.Segments {
			tr.Segments[i].WordTiming = []string{"dtw", "align", "asr"}[i%3]
		}
	}
	if _, err := r.run(); err != nil {
		t.Fatal(err)
	}
	log := r.log.String()
	if !strings.Contains(log, "chunk 1: word timing: mixed by the server's word_timing: dtw segments moved +0.17 s, align ones -0.15 s, asr ones not at all\n") ||
		strings.Contains(log, "word times moved") {
		t.Errorf("log:\n%s", log)
	}
}
