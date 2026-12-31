package plugin

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"whisper-subtitles/internal/media"
)

func TestParseLibraryPaths(t *testing.T) {
	for _, c := range []struct {
		in    string
		want  map[string]string
		warns int
	}{
		{"", nil, 0},
		{"movies=/media/movies", map[string]string{"movies": "/media/movies"}, 0},
		{" movies = /media/movies/ , shows=/media/TV Shows// ", map[string]string{"movies": "/media/movies", "shows": "/media/TV Shows"}, 0},
		{"movies=/a; more_movies=/b more_shows=/c\nshows=/d", map[string]string{"movies": "/a", "more_movies": "/b", "more_shows": "/c", "shows": "/d"}, 0},
		{"Movies=/srv/Films, old and new, shows=/tv", map[string]string{"movies": "/srv/Films, old and new", "shows": "/tv"}, 0},
		{"movies=/", map[string]string{"movies": "/"}, 0},
		{"movies=media/movies, shows=/tv", map[string]string{"shows": "/tv"}, 1}, // no slash in front
		{`movies=D:\media`, nil, 1},
		{"movies=", nil, 1},
		{"/media/movies", nil, 1}, // no name
		{"/media/movies, shows=/tv", map[string]string{"shows": "/tv"}, 1},
		{"movies:/media/movies", nil, 1},
		{"movies=/a, movies=/b", map[string]string{"movies": "/a"}, 1},
		{"movies=/a, shows:/b, more_movies=/c", map[string]string{"movies": "/a", "more_movies": "/c"}, 1},
		{"movies=/a shows: /b", map[string]string{"movies": "/a"}, 1},
		{"movies=/a, /b", map[string]string{"movies": "/a"}, 1},
		{"movies=/a: b, c/My Films: 2", map[string]string{"movies": "/a: b, c/My Films: 2"}, 0},
	} {
		got, warn := parseLibraryPaths(c.in)
		if !reflect.DeepEqual(got, c.want) || len(warn) != c.warns {
			t.Errorf("%q: %v, warnings %q; want %v and %d", c.in, got, warn, c.want, c.warns)
		}
		if s := strings.Join(warn, "\n"); strings.Contains(s, "/a") || strings.Contains(strings.ReplaceAll(s, "movies=/media/movies, shows=/media/tv", ""), "media") {
			t.Errorf("%q: a warning shows a path: %q", c.in, warn)
		}
	}
}

// Paths are mapped below the folder only, and a name that is no approved
// folder is logged.
func TestLibraryPath(t *testing.T) {
	log := &syncBuf{}
	logf := func(f string, a ...any) { fmt.Fprintf(log, f+"\n", a...) }
	lib := t.TempDir()
	if real, err := filepath.EvalSymlinks(lib); err == nil {
		lib = real
	}
	if err := errors.Join(os.MkdirAll(lib+"/films/docs", 0o755), os.Symlink(lib+"/films/docs", lib+"/link")); err != nil {
		t.Skip(err) // Windows without the right to make links
	}
	folders := []Folder{{"docs", lib + "/link"}, {"more_shows", lib + "/films/kids"}, {"movies", lib + "/films/"}, {"shows", lib + "/tv"}, {"more_movies", lib + "/films/anime"}}
	l := newLibrary(map[string]string{"movies": "/srv/My Films", "shows": "/", "more_movies": "/anime", "tv": "/srv/tv"}, folders, logf)
	for full, want := range map[string]string{
		lib + "/films/A (2020)/A & B #1.mkv": "/srv/My Films/A (2020)/A & B #1.mkv",
		lib + "/tv/S/E.mkv":                  "/S/E.mkv",
		lib + "/films/anime/B/B.mkv":         "/anime/B/B.mkv", // a folder inside another
		lib + "/tv2/S/E.mkv":                 "",
		lib + "/films/kids/K/K.mkv":          "", // left out of the setting
		lib + "/films/docs/D/D.mkv":          "", // left out too, by a link
	} {
		if got, _ := l.path(full); got != want {
			t.Errorf("%s: %q, want %q", full, got, want)
		}
	}
	if s := log.String(); strings.Count(s, "\n") != 1 || !strings.Contains(s, "no approved folder is called tv (approved: docs, more_shows, movies, shows, more_movies)") || strings.Contains(s, "/srv") {
		t.Errorf("log %q", s)
	}
	if l := newLibrary(map[string]string{"tv": "/srv/tv"}, folders, logf); l != nil {
		t.Errorf("with no folder left: %+v, want none", l)
	}
}

// newApp gives the one Whisper client its library, and keeps it off without
// the setting.
func TestLibraryWired(t *testing.T) {
	for _, paths := range []map[string]string{nil, {"movies": "/media/movies"}} {
		set := readySettings()
		set.Transcribe, set.LibraryPaths = true, paths
		a, _ := testApp(t, set, t.TempDir())
		if w := a.site.mk.asr.(*Whisper); (w.library != nil) != (paths != nil) {
			t.Errorf("library_paths %v: library %+v", paths, w.library)
		}
	}
}

// el is a Matroska element with an 8-byte size.
func el(id uint32, parts ...[]byte) []byte {
	data := bytes.Join(parts, nil)
	idb := binary.BigEndian.AppendUint32(nil, id)
	return append(binary.BigEndian.AppendUint64(bytes.TrimLeft(idb, "\x00"), 1<<56|uint64(len(data))), data...)
}

// lateFilm is a video of durMs whose fourth track, the third with audio,
// says each cue in a block of its own at its time. That track starts at
// lateMs; the picture starts at 0.
func lateFilm(durMs, lateMs int64, cues []Cue) []byte {
	track := func(n, typ byte, name string) []byte {
		return el(0xAE, el(0xD7, []byte{n}), el(0x73C5, []byte{n}), el(0x83, []byte{typ}), el(0x86, []byte("A_AAC")), el(0x536E, []byte(name)), el(0x22B59C, []byte("eng")))
	}
	block := func(n byte, rel int64, data string) []byte {
		return el(0xA3, []byte{0x80 | n, byte(rel >> 8), byte(rel), 0x80}, []byte(data))
	}
	b := el(0x1A45DFA3, el(0x4282, []byte("matroska")))
	b = append(b, 0x18, 0x53, 0x80, 0x67, 0x01, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF)
	b = append(b, el(0x1549A966, el(0x2AD7B1, []byte{0x0F, 0x42, 0x40}), el(0x4489, binary.BigEndian.AppendUint64(nil, math.Float64bits(float64(durMs)+0.7))))...)
	b = append(b, el(0x1654AE6B, track(1, 1, ""), track(2, 2, "Director's commentary"), track(3, 2, "Audio description"), track(4, 2, ""))...)
	i := 0
	for at := int64(0); at < durMs; at += 5000 {
		parts := [][]byte{el(0xE7, binary.BigEndian.AppendUint32(nil, uint32(at)))}
		for ms := at; ms < min(at+5000, durMs); ms += 100 {
			parts = append(parts, block(1, ms-at, "picture"), block(2, ms-at, "commentary"))
			for ; i < len(cues) && cues[i].StartMs <= ms; i++ {
				if s := cues[i].StartMs; s >= lateMs {
					parts = append(parts, block(4, s-at, fmt.Sprintf("cue %d", i)))
				}
			}
			if ms >= lateMs {
				parts = append(parts, block(4, ms-at, "quiet"))
			}
		}
		b = append(b, el(0x1F43B675, parts...)...)
	}
	return b
}

// saidIn finds the cues said in track track of a Matroska file, in ms on
// the file's own clock, and where its last block is.
func saidIn(b []byte, track byte) (said map[int]int64, last int64) {
	said = map[int]int64{}
	vint := func(i int, keep bool) (v uint64, n int) {
		n = bits.LeadingZeros8(b[i]) + 1
		v = uint64(b[i])
		if !keep {
			v &= 0xFF >> n
		}
		for j := 1; j < n; j++ {
			v = v<<8 | uint64(b[i+j])
		}
		return v, n
	}
	var cluster int64
	for i := 0; i < len(b); {
		id, n := vint(i, true)
		i += n
		size, n := vint(i, false)
		i += n
		if id == 0x18538067 || id == 0x1F43B675 {
			continue // its children come next
		}
		data := b[i : i+int(size)]
		i += int(size)
		switch {
		case id == 0xE7:
			cluster = 0
			for _, c := range data {
				cluster = cluster<<8 | int64(c)
			}
		case id == 0xA3 && data[0] == 0x80|track:
			last = cluster + int64(int16(binary.BigEndian.Uint16(data[1:])))
			var c int
			if _, err := fmt.Sscanf(string(data[4:]), "cue %d", &c); err == nil {
				said[c] = last
			}
		}
	}
	return said, last
}

// pathServer is a Whisper server that hears what a Matroska file says, sent
// to it or read by path below its own root, which holds the same files.
type pathServer struct {
	t      *testing.T
	root   string // where its /media/films is on this disk
	cues   []Cue
	status string // GET /status; "" answers 404

	mu       sync.Mutex
	statuses int
	windows  []url.Values
	uploads  int
	// refuse, when set, answers a path request in place of the server.
	refuse func(w http.ResponseWriter, n int) bool
	// edit changes the window named in the answer; nil names none.
	edit func(win map[string]int64) map[string]int64
	// headerless leaves out X-Window, and bodyless "window".
	headerless, bodyless bool
	down                 int // GET /asr fails this many times
}

const pathStatus = `{"scheduler":{"active":0},"tasks":[],"features":["path_window"],"history":[]}`

func (s *pathServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/status":
		s.statuses++
		if s.status == "" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, s.status)
		return
	case r.Method == http.MethodGet:
		if s.down > 0 {
			s.down--
			http.Error(w, "starting", http.StatusBadGateway)
			return
		}
		io.WriteString(w, "ready")
		return
	}
	q := r.URL.Query()
	var film []byte
	track, from, to := byte(1), int64(0), int64(math.MaxInt64)
	var win map[string]int64
	if q.Has("local_path") {
		s.windows = append(s.windows, q)
		if s.refuse != nil && s.refuse(w, len(s.windows)) {
			return
		}
		if b, _ := io.ReadAll(r.Body); len(b) != 0 {
			s.t.Errorf("a path request with a body of %d bytes", len(b))
		}
		var err error
		film, err = os.ReadFile(strings.Replace(q.Get("local_path"), "/media/films", s.root, 1))
		if err != nil {
			s.t.Error(err)
		}
		from, _ = strconv.ParseInt(q.Get("start_ms"), 10, 64)
		to, _ = strconv.ParseInt(q.Get("end_ms"), 10, 64)
		n, _ := strconv.ParseInt(q.Get("audio_stream"), 10, 64)
		track = byte(n + 2) // the audio tracks are 2, 3 and 4
		_, last := saidIn(film, 1)
		to = min(to, last+100)
		win = map[string]int64{"start_ms": from, "end_ms": to, "audio_stream": n, "file_size": int64(len(film))}
	} else {
		s.uploads++
		f, _, err := r.FormFile("audio_file")
		if err != nil {
			s.t.Error(err)
			return
		}
		film, _ = io.ReadAll(f)
	}
	said, last := saidIn(film, track)
	to = min(to, last+100)
	type seg struct {
		Start float64 `json:"start"`
		End   float64 `json:"end"`
		Text  string  `json:"text"`
		Words []Word  `json:"words"`
	}
	segs := []seg{}
	for c, ms := range said {
		words := strings.Fields(s.cues[c].Text)
		if ms < from || ms >= to {
			continue
		}
		g := seg{Text: s.cues[c].Text}
		for i, x := range words {
			at := float64(ms-from)/1000 + 0.2*float64(i)
			g.Words = append(g.Words, Word{Start: at, End: at + 0.2, Word: " " + x})
		}
		g.Start, g.End = g.Words[0].Start, g.Words[len(words)-1].End
		segs = append(segs, g)
	}
	slices.SortFunc(segs, func(a, b seg) int { return int(1000 * (a.Start - b.Start)) })
	a := map[string]any{"language": "en", "language_probability": 1, "confidence": 0.95, "detected_language": "en", "word_timing": "asr",
		"video_duration_sec": float64(to-from) / 1000, "segments": segs}
	if win != nil {
		if s.edit != nil {
			win = s.edit(win)
		}
		h, _ := json.Marshal(win)
		if win != nil && !s.headerless {
			w.Header().Set("X-Window", string(h))
		}
		if win != nil && !s.bodyless {
			a["window"] = win
		}
	}
	json.NewEncoder(w).Encode(a)
}

func (s *pathServer) asked() (windows, uploads, statuses int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.windows), s.uploads, s.statuses
}

// set changes the server between requests.
func (s *pathServer) set(f func()) { s.mu.Lock(); defer s.mu.Unlock(); f() }

type libraryRig struct {
	s     *pathServer
	w     *Whisper
	q     *asrQueue
	lib   string
	film  string
	track media.Track
	log   *syncBuf
	logf  func(string, ...any)
}

// newLibraryRig is a film with cues, its audio from lateMs, in a folder the
// server has as /media/films; on is library_paths.
func newLibraryRig(t *testing.T, durMs, lateMs int64, cues []Cue, on bool) *libraryRig {
	t.Helper()
	lib := t.TempDir()
	if real, err := filepath.EvalSymlinks(lib); err == nil {
		lib = real
	}
	r := &libraryRig{lib: lib, film: filepath.Join(lib, "Film & Co (2020)/Film #1.mkv"), log: &syncBuf{}}
	touch(t, r.film)
	if err := os.WriteFile(r.film, lateFilm(durMs, lateMs, cues), 0o644); err != nil {
		t.Fatal(err)
	}
	r.logf = func(f string, a ...any) { fmt.Fprintf(r.log, f+"\n", a...) }
	r.s = &pathServer{t: t, root: lib, cues: cues, status: pathStatus}
	srv := httptest.NewServer(r.s)
	t.Cleanup(srv.Close)
	r.w = newWhisper(srv.URL)
	r.w.RetryWait, r.w.Logf = 10*time.Millisecond, r.logf
	if on {
		r.w.library = newLibrary(map[string]string{"movies": "/media/films"}, []Folder{{"movies", lib}}, r.logf)
	}
	r.q = newASRQueue()
	r.q.probeEvery = 10 * time.Millisecond
	r.q.watchDown(r.w.probe, r.logf)
	v, closer, err := openVideo(r.film)
	if err != nil {
		t.Fatal(err)
	}
	defer closer.Close()
	ch, err := media.PickAudio(v.AllTracks(), "en")
	if err != nil || ch.Track.Number != 4 {
		t.Fatalf("track %+v, %v", ch.Track, err)
	}
	r.track = ch.Track
	return r
}

// window asks for one sync window of the film.
func (r *libraryRig) window(t *testing.T, startMs, durMs int64) WindowText {
	t.Helper()
	v, closer, err := openVideo(r.film)
	if err != nil {
		t.Fatal(err)
	}
	defer closer.Close()
	k := &checker{asr: r.w, queue: r.q, dataDir: t.TempDir(), logf: r.logf}
	return k.window(context.Background(), "Film #1.mkv, window 1 of 2", v, r.track, startMs, durMs, "en")
}

// heard is each segment's text by its time in the film.
func heard(w WindowText) map[string]int64 {
	out := map[string]int64{}
	for _, s := range w.Tr.Segments {
		out[s.Text] = w.BaseMs + int64(math.Round(s.Start*1000))
	}
	return out
}

func (r *libraryRig) noPathLogged(t *testing.T) {
	t.Helper()
	if s := r.log.String(); strings.Contains(s, "/media") || strings.Contains(s, "%2F") || strings.Contains(s, r.lib) {
		t.Errorf("a path is in the log:\n%s", s)
	}
}

const libraryFilmMs = 10 * 60_000

// A window read by path is heard at the same times of the film as the same
// window uploaded, also when the audio starts late: the server counts from
// the window's start, an upload from its first block.
func TestLibraryWindowTimes(t *testing.T) {
	cues := film(7, libraryFilmMs)
	up, by := newLibraryRig(t, libraryFilmMs, 7300, cues, false), newLibraryRig(t, libraryFilmMs, 7300, cues, true)
	for _, start := range []int64{0, 5000, 200_050, libraryFilmMs - 60_000} {
		u, p := up.window(t, start, 90_000), by.window(t, start, 90_000)
		if u.Err != nil || p.Err != nil {
			t.Fatalf("from %d: uploaded %v, by path %v", start, u.Err, p.Err)
		}
		if start == 0 && u.BaseMs != 7300 || p.BaseMs != start {
			t.Errorf("from %d: an upload counts from %d, a path from %d", start, u.BaseMs, p.BaseMs)
		}
		if len(heard(u)) < 5 || !reflect.DeepEqual(heard(u), heard(p)) {
			t.Errorf("from %d: heard\n%v uploaded and\n%v by path", start, heard(u), heard(p))
		}
		for _, c := range cues {
			if at, ok := heard(p)[c.Text]; ok && at != c.StartMs {
				t.Errorf("%q heard at %d, said at %d", c.Text, at, c.StartMs)
			}
		}
	}
	if w, n, st := by.s.asked(); w != 4 || n != 0 || st != 1 {
		t.Errorf("by path: %d windows, %d uploads, /status read %d times; want 4, 0, 1", w, n, st)
	}
	q := by.s.windows[0]
	if q.Get("local_path") != "/media/films/Film & Co (2020)/Film #1.mkv" || q.Get("start_ms") != "0" || q.Get("end_ms") != "90000" || q.Get("audio_stream") != "2" ||
		q.Get("clean_audio") != "false" || q.Get("vad_filter") != "true" || q.Get("language") != "en" || q.Get("word_timestamps") != "true" {
		t.Errorf("query %v", q)
	}
	if s := by.log.String(); strings.Count(s, "\n") != 1 || !strings.Contains(s, "reads the audio from its own library folders") {
		t.Errorf("log:\n%s", s)
	}
	by.noPathLogged(t)
	// Without the setting nothing is asked or said.
	if w, n, st := up.s.asked(); w != 0 || n != 4 || st != 0 || up.log.String() != "" {
		t.Errorf("without library_paths: %d windows, %d uploads, /status read %d times, log %q", w, n, st, up.log.String())
	}
}

// Whatever the server does with a window but read it, the window is
// uploaded, and so is the next one at once, with one line in the log.
func TestLibraryFallsBack(t *testing.T) {
	cues := film(7, libraryFilmMs)
	code := func(c int) func(s *pathServer) {
		return func(s *pathServer) {
			s.refuse = func(w http.ResponseWriter, n int) bool {
				http.Error(w, "can't read /media/films/Film & Co (2020)/Film #1.mkv", c)
				return true
			}
		}
	}
	says := func(k string, d int64) func(s *pathServer) {
		return func(s *pathServer) {
			s.edit = func(w map[string]int64) map[string]int64 { w[k] += d; return w }
		}
	}
	for _, c := range []struct {
		name string
		set  func(s *pathServer)
		log  string
	}{
		{"no such file", code(404), "answered 404"},
		{"bad window", code(400), "answered 400"},
		{"no such track", code(422), "answered 422"},
		{"server error", code(500), "answered 500"},
		{"forbidden by a proxy", code(403), "403 Forbidden"},
		{"another start", says("start_ms", -1), "something else was read"},
		{"a later end", says("end_ms", 1), "something else was read"},
		{"an end cut short in the film", says("end_ms", -1), "something else was read"},
		{"another track", says("audio_stream", -1), "something else was read: 100000 to 190000 ms of audio track 1, not 100000 to 190000 ms of audio track 2"},
		{"another file", says("file_size", -1), "bytes, not this one of"},
		{"no window named", func(s *pathServer) { s.edit = func(map[string]int64) map[string]int64 { return nil } }, "doesn't say which window was read"},
		{"half a window named", func(s *pathServer) {
			s.edit = func(w map[string]int64) map[string]int64 { delete(w, "start_ms"); return w }
		}, "doesn't say which window was read"},
		{"connection lost", func(s *pathServer) {
			s.refuse = func(w http.ResponseWriter, n int) bool { return hangUp(n)(w, n) }
		}, "the connection was lost"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newLibraryRig(t, libraryFilmMs, 0, cues, true)
			c.set(r.s)
			for i := range 2 {
				w := r.window(t, 100_000, 90_000)
				if w.Err != nil || len(heard(w)) < 5 || heard(w)[w.Tr.Segments[0].Text] < 100_000 {
					t.Fatalf("window %d: %v, heard %v", i+1, w.Err, heard(w))
				}
			}
			asks := 1
			if c.name == "connection lost" {
				asks = 2 // once more by path (ask)
			}
			if w, n, _ := r.s.asked(); w != asks || n != 2 {
				t.Errorf("%d windows asked by path and %d uploaded, want %d and 2", w, n, asks)
			}
			if s := r.log.String(); strings.Count(s, c.log) != asks || strings.Count(s, "this file's audio is uploaded") != 1 {
				t.Errorf("log:\n%s\nwant %q %d times", s, c.log, asks)
			}
			// Only a file it can't find or that is another one is blamed on
			// the folder, and an answer without a window on the server.
			if blamed := c.name == "no such file" || c.name == "another file" || strings.Contains(c.name, "window named"); (len(r.w.library.lines()) == 1) != blamed {
				t.Errorf("status page %q", r.w.library.lines())
			}
			r.noPathLogged(t)
		})
	}
}

// hangUp closes the connection of the nth request by path without an answer.
func hangUp(nth int) func(http.ResponseWriter, int) bool {
	return func(w http.ResponseWriter, n int) bool {
		if n != nth {
			return false
		}
		c, _, _ := w.(http.Hijacker).Hijack()
		c.Close()
		return true
	}
}

// One lost connection costs one more request by path, and nothing of the file
// is uploaded for it: a check's window, a language check and a piece written.
func TestLibraryLostOnce(t *testing.T) {
	r := newLibraryRig(t, libraryFilmMs, 0, film(7, libraryFilmMs), true)
	r.s.refuse = hangUp(1)
	for i := range 2 {
		if w := r.window(t, 100_000, 90_000); w.Err != nil || len(heard(w)) < 5 {
			t.Errorf("window %d: %v, heard %v", i+1, w.Err, heard(w))
		}
	}
	r.s.refuse = hangUp(4)
	got, err := newLangDetector(t.TempDir(), r.w, r.q, openVideo, r.logf).check(context.Background(), detectJob{full: r.film, track: r.track})
	if err != nil || got.Lang != "en" {
		t.Errorf("language check: %+v, %v", got, err)
	}
	if n, up, _ := r.s.asked(); n != 5 || up != 0 || strings.Count(r.log.String(), "asking once more") != 2 {
		t.Errorf("%d by path, %d uploaded, want 5 and 0; log:\n%s", n, up, r.log)
	}
	r.noPathLogged(t)
}

// ask has a window heard of another film, a copy of the rig's at rel.
func (r *libraryRig) ask(t *testing.T, rel string) {
	t.Helper()
	b, err := os.ReadFile(r.film)
	if err != nil {
		t.Fatal(err)
	}
	r.film = filepath.Join(r.lib, rel)
	touch(t, r.film)
	if err := os.WriteFile(r.film, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if w := r.window(t, 0, 90_000); w.Err != nil {
		t.Fatalf("%s: %v", rel, w.Err)
	}
}

// says checks the status page's lines about the folders.
func (r *libraryRig) says(t *testing.T, when string, want ...string) {
	t.Helper()
	if got := r.w.library.lines(); !slices.Equal(got, want) {
		t.Errorf("%s: %q, want %q", when, got, want)
	}
}

// The status page blames a folder the server never read from at once, and
// later only when three films in a row can't be found there or are others;
// one window read from it clears it. The log has each film once.
func TestLibraryFolderLine(t *testing.T) {
	const dur = 3 * 60_000
	notFound := func(body string) func(*pathServer) {
		return func(s *pathServer) {
			s.refuse = func(w http.ResponseWriter, _ int) bool {
				w.WriteHeader(http.StatusNotFound)
				io.WriteString(w, body)
				return true
			}
		}
	}
	for name, c := range map[string]struct {
		wrong func(*pathServer)
		why   string
	}{
		"no such file":      {notFound(`{"error":"can't read /media/films/1.mkv","reason":"not_readable"}`), whyMissing},
		"no reason given":   {notFound("gone"), whyMissing},
		"an unknown reason": {notFound(`{"reason":"tired"}`), whyMissing},
		"another file": {func(s *pathServer) {
			s.edit = func(w map[string]int64) map[string]int64 { w["file_size"]++; return w }
		}, whyOther},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLibraryRig(t, dur, 0, film(7, dur), true)
			line := "Audio from movies is uploaded: " + c.why
			wrong := func() { r.s.set(func() { c.wrong(r.s) }) }
			right := func() { r.s.set(func() { r.s.refuse, r.s.edit = nil, nil }) }
			wrong()
			r.ask(t, "1.mkv")
			r.says(t, "nothing was ever read", line)
			right()
			r.ask(t, "2.mkv")
			r.says(t, "one film was read")
			wrong()
			r.ask(t, "3.mkv")
			r.ask(t, "4.mkv")
			r.awayAndBack(t) // so 4 is asked for again
			r.ask(t, "4.mkv")
			r.says(t, "two films in a row")
			r.ask(t, "5.mkv")
			r.says(t, "three films in a row", line)
			right()
			r.ask(t, "6.mkv")
			r.says(t, "read again")
			wrong()
			r.ask(t, "7.mkv")
			r.says(t, "one film alone")
			if n, up, _ := r.s.asked(); n != 8 || up != 6 {
				t.Errorf("%d by path, %d uploaded, want 8 and 6", n, up)
			}
			if n := strings.Count(r.log.String(), "this file's audio is uploaded"); n != 6 {
				t.Errorf("%d lines, want 6:\n%s", n, r.log)
			}
			r.noPathLogged(t)
		})
	}
}

// A folder that doesn't answer is on the status page at once and is left
// alone for a while: its other films are uploaded without waiting for the
// same answer, each with its line in the log, and other folders go on.
func TestLibraryFolderSilent(t *testing.T) {
	const dur = 3 * 60_000
	r := newLibraryRig(t, dur, 0, film(7, dur), true)
	r.w.library = newLibrary(map[string]string{"movies": "/media/films/m", "shows": "/media/films/tv"},
		[]Folder{{"movies", r.lib + "/m"}, {"shows", r.lib + "/tv"}}, r.logf)
	asked := func(when string, want int) {
		t.Helper()
		if n, _, _ := r.s.asked(); n != want {
			t.Errorf("%s: %d windows asked by path, want %d", when, n, want)
		}
	}
	r.ask(t, "m/1.mkv")
	r.s.set(func() {
		r.s.refuse = func(w http.ResponseWriter, n int) bool {
			if !strings.HasPrefix(r.s.windows[n-1].Get("local_path"), "/media/films/m/") {
				return false
			}
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"error":"/media/films/m doesn't answer","reason":"folder_not_answering"}`)
			return true
		}
	})
	line := "Audio from movies is uploaded: " + whySilent
	r.ask(t, "m/9.mkv") // one alone may only be slow to read
	r.ask(t, "m/9.mkv")
	r.says(t, "one film")
	r.ask(t, "m/2.mkv")
	r.says(t, "a second film", line)
	r.ask(t, "m/3.mkv")
	r.ask(t, "m/3.mkv")
	r.ask(t, "m/4.mkv")
	asked("in the pause", 3)
	r.ask(t, "tv/1.mkv")
	asked("another folder", 4)
	r.says(t, "after another folder was read", line)
	movies := r.w.library.folders[0]
	if d := time.Until(movies.until); d > folderPause || d < folderPause-time.Minute {
		t.Errorf("a pause of %s, want %s", d, folderPause)
	}
	// Past the pause one film asks again, not each.
	movies.until = time.Now()
	r.ask(t, "m/5.mkv")
	r.ask(t, "m/6.mkv")
	asked("after the pause", 5)
	// A look that finds the server there, such as the status page's, doesn't
	// end the pause, and a film known to be uploaded isn't asked for again.
	if err := r.w.probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.ask(t, "m/6.mkv")
	r.ask(t, "m/8.mkv")
	asked("after a look at the server", 5)
	// The server was away: its folder may be back.
	r.s.set(func() { r.s.refuse = nil })
	r.awayAndBack(t)
	r.ask(t, "m/7.mkv")
	asked("the server came back", 6)
	r.says(t, "read again")
	// A film read in between: the next slow one is alone again.
	r.s.set(func() {
		r.s.refuse = func(w http.ResponseWriter, _ int) bool {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"reason":"folder_not_answering"}`)
			return true
		}
	})
	r.ask(t, "m/10.mkv")
	r.says(t, "one slow film after a good one")
	if n := strings.Count(r.log.String(), "(whisper: the folder doesn't answer there); this file's audio is uploaded"); n != 8 {
		t.Errorf("%d lines, want one for each of films 2 to 6 and 8 to 10:\n%s", n, r.log)
	}
	r.noPathLogged(t)
}

// awayAndBack has the server not be there for one probe.
func (r *libraryRig) awayAndBack(t *testing.T) {
	t.Helper()
	at := r.w.Base
	r.w.Base = "http://127.0.0.1:1"
	if r.w.probe(context.Background()) == nil {
		t.Fatal("the server is there")
	}
	r.w.Base = at
}

// The folder's line reaches the status page; the server's path doesn't.
func TestLibraryStatusPage(t *testing.T) {
	set := readySettings()
	set.LibraryPaths = map[string]string{"movies": "/media/films"}
	a, _ := testApp(t, set, t.TempDir())
	page := func() (statusData, []byte) {
		f := a.pages.file(statusDataJS)
		return readStatus(t, string(f.Body), "whisperStatusArrived(", ");\n"), f.Body
	}
	if d, _ := page(); len(d.Server.Folders) != 0 {
		t.Errorf("before anything was asked: %q", d.Server.Folders)
	}
	a.library.folders[0].note("Film.mkv", errFolderSilent)
	a.library.folders[0].note("Another.mkv", errFolderSilent)
	d, b := page()
	if !slices.Equal(d.Server.Folders, []string{"Audio from movies is uploaded: " + whySilent}) || bytes.Contains(b, []byte("/media")) {
		t.Errorf("status page data %s", b)
	}
}

// Answers that are right as they are: the end cut to the film's, which the
// plugin knows in whole ms, and the window named in only one place.
func TestLibraryAccepts(t *testing.T) {
	cues := film(7, libraryFilmMs)
	for name, set := range map[string]func(*pathServer){
		"header and body": func(*pathServer) {},
		"header only":     func(s *pathServer) { s.bodyless = true },
		"body only":       func(s *pathServer) { s.headerless = true },
		"past the film's end by a little": func(s *pathServer) {
			s.edit = func(w map[string]int64) map[string]int64 { w["end_ms"]++; return w }
		},
	} {
		r := newLibraryRig(t, libraryFilmMs, 0, cues, true)
		set(r.s)
		w := r.window(t, libraryFilmMs-60_000, 90_000)
		if n, up, _ := r.s.asked(); w.Err != nil || n != 1 || up != 0 || len(heard(w)) < 5 {
			t.Errorf("%s: %v, %d by path, %d uploaded, log %s", name, w.Err, n, up, r.log)
		}
	}
}

// A key that is wanted and a busy server count as they do for an upload:
// nothing is uploaded instead, and the next window is asked by path.
func TestLibraryKeepsOtherErrors(t *testing.T) {
	const busy = "server_busy"
	cues := film(7, libraryFilmMs)
	for code, want := range map[int]error{401: errASRKey, 503: errASRTimeout} {
		r := newLibraryRig(t, libraryFilmMs, 0, cues, true)
		r.q.first = time.Millisecond // the pause after a timeout
		r.s.refuse = func(w http.ResponseWriter, n int) bool {
			if n == 1 {
				http.Error(w, `{"error":"no room for /media/library/Film.mkv","reason":"`+busy+`"}`, code)
			}
			return n == 1
		}
		w := r.window(t, 0, 90_000)
		if !errors.Is(w.Err, want) {
			t.Errorf("%d: %v, want %v", code, w.Err, want)
		}
		if code == 503 && !strings.Contains(w.Err.Error(), busy) {
			t.Errorf("the reason isn't named: %v", w.Err)
		}
		if w := r.window(t, 0, 90_000); w.Err != nil {
			t.Errorf("after %d: %v", code, w.Err)
		}
		if n, up, _ := r.s.asked(); n != 2 || up != 0 || strings.Contains(r.log.String(), "is uploaded") {
			t.Errorf("%d: %d by path, %d uploaded, log:\n%s", code, n, up, r.log)
		}
		r.noPathLogged(t)
	}
}

// A server without room for the window by path isn't busy: the piece is
// uploaded, which needs less, and nothing pauses.
func TestLibraryNoTempSpace(t *testing.T) {
	r := newLibraryRig(t, libraryFilmMs, 0, film(7, libraryFilmMs), true)
	r.s.refuse = func(w http.ResponseWriter, _ int) bool {
		http.Error(w, `{"error":"no room for /media/library/Film.mkv","reason":"no_temp_space"}`, http.StatusServiceUnavailable)
		return true
	}
	if w := r.window(t, 0, 90_000); w.Err != nil {
		t.Error(w.Err)
	}
	if n, up, _ := r.s.asked(); n != 1 || up != 1 || !strings.Contains(r.log.String(), "answered 503: no_temp_space); this file's audio is uploaded") {
		t.Errorf("%d by path, %d uploaded, want 1 and 1; log:\n%s", n, up, r.log)
	}
	if s := r.q.state(); s.State != "up" {
		t.Errorf("the uploads pause: %+v", s)
	}
	r.noPathLogged(t)
}

// A window the server goes away on is waited for as an upload is; after the
// third time it is given up, and the file's other windows are uploaded.
func TestLibraryWindowStopsServer(t *testing.T) {
	r := newLibraryRig(t, libraryFilmMs, 0, film(7, libraryFilmMs), true)
	r.s.refuse = func(w http.ResponseWriter, n int) bool {
		r.s.down = 2
		c, _, _ := w.(http.Hijacker).Hijack()
		c.Close()
		return true
	}
	if w := r.window(t, 0, 90_000); !errors.Is(w.Err, errASRFailed) {
		t.Errorf("%v, want %v", w.Err, errASRFailed)
	}
	for range 2 { // the second after the server came back
		if w := r.window(t, 100_000, 90_000); w.Err != nil {
			t.Error(w.Err)
		}
	}
	if n, up, _ := r.s.asked(); n != asrAwayMax || up != 2 {
		t.Errorf("%d by path, %d uploaded, want %d and 2; log:\n%s", n, up, asrAwayMax, r.log)
	}
	r.noPathLogged(t)
}

// A server that doesn't say it reads windows gets uploads, with one line
// that says why; it is asked again once it was away.
func TestLibraryNeedsFeature(t *testing.T) {
	cues := film(7, libraryFilmMs)
	for status, why := range map[string]string{
		`{"tasks":[],"history":[]}`:                "no features in it",
		`{"features":["other"],"tasks":[]}`:        "no path_window in its features",
		`{"features":{"path_window":1}}`:           "no features in it",
		"":                                         "it answered 404",
		`{"features":null}`:                        "no path_window in its features",
		"<html>path_window</html>":                 "no features in it",
		`{"features":"path_window","tasks":[]}`:    "no features in it",
		`{"features":["path_windows"],"tasks":[]}`: "no path_window in its features",
	} {
		r := newLibraryRig(t, libraryFilmMs, 0, cues, true)
		r.s.status = status
		for range 2 {
			if w := r.window(t, 0, 90_000); w.Err != nil {
				t.Fatal(w.Err)
			}
		}
		if n, up, st := r.s.asked(); n != 0 || up != 2 || st != 1 {
			t.Errorf("%q: %d by path, %d uploaded, /status read %d times", status, n, up, st)
		}
		if s := r.log.String(); strings.Count(s, "\n") != 1 || !strings.Contains(s, why) || !strings.Contains(s, "audio is uploaded") {
			t.Errorf("%q: log %q, want one line with %q", status, s, why)
		}
		// A look at the server: it may have been updated, so it is asked, and
		// there is nothing new to say.
		if err := r.w.probe(context.Background()); err != nil {
			t.Fatal(err)
		}
		r.window(t, 0, 90_000)
		r.s.set(func() { r.s.status = pathStatus })
		r.window(t, 0, 90_000) // not away in between: not asked
		if n, _, st := r.s.asked(); n != 0 || st != 2 || strings.Count(r.log.String(), "\n") != 1 {
			t.Errorf("%q: %d by path, /status read %d times, log:\n%s", status, n, st, r.log)
		}
		_ = r.w.probe(context.Background()) // now it is a version that can
		r.window(t, 0, 90_000)
		if n, _, _ := r.s.asked(); n != 1 {
			t.Errorf("%q: after coming back: %d by path; log:\n%s", status, n, r.log)
		}
	}
}

// An older server put in the place of one that reads windows may hear whole
// films. Once a window runs out of time it is asked again what it can do.
func TestLibraryServerReplaced(t *testing.T) {
	r := newLibraryRig(t, libraryFilmMs, 0, film(7, libraryFilmMs), true)
	r.q.first = time.Millisecond // the pause after a timeout
	if w := r.window(t, 0, 90_000); w.Err != nil {
		t.Fatal(w.Err)
	}
	r.says(t, "a server that can")
	r.s.set(func() {
		r.s.status = `{"tasks":[],"history":[]}`
		r.s.refuse = func(w http.ResponseWriter, _ int) bool {
			http.Error(w, "busy", http.StatusServiceUnavailable) // a timeout to the plugin
			return true
		}
	})
	if w := r.window(t, 0, 90_000); !errors.Is(w.Err, errASRTimeout) {
		t.Fatalf("%v, want %v", w.Err, errASRTimeout)
	}
	if w := r.window(t, 0, 90_000); w.Err != nil {
		t.Error(w.Err)
	}
	if n, up, _ := r.s.asked(); n != 2 || up != 1 {
		t.Errorf("%d by path, %d uploaded, want 2 and 1; log:\n%s", n, up, r.log)
	}
	r.says(t, "an older server", whyNoWindows)
}

// An older server in its place hears the whole film for a window, which looks
// like another client's long job on that film. The same isn't sent again and
// again to stay in its queue: the piece is uploaded.
func TestLibraryOlderServerAtWork(t *testing.T) {
	r := newLibraryRig(t, libraryFilmMs, 0, film(7, libraryFilmMs), true)
	if w := r.window(t, 0, 90_000); w.Err != nil {
		t.Fatal(w.Err)
	}
	r.w.HTTP = &http.Client{Timeout: 500 * time.Millisecond}
	r.w.busyMax = 5 * time.Second
	r.s.set(func() {
		r.s.status = `{"tasks":[{"filename":"Film #1.mkv","status":"active","video_duration":7200}],"history":[]}`
		r.s.refuse = func(http.ResponseWriter, int) bool {
			r.s.mu.Unlock() // it answers GET /status meanwhile
			time.Sleep(800 * time.Millisecond)
			r.s.mu.Lock()
			return true
		}
	})
	if w := r.window(t, 0, 90_000); w.Err != nil {
		t.Error(w.Err)
	}
	if n, up, _ := r.s.asked(); n != 2 || up != 1 || strings.Contains(r.log.String(), "sending it again") {
		t.Errorf("%d by path, %d uploaded, want 2 and 1; log:\n%s", n, up, r.log)
	}
	r.says(t, "an older server", whyNoWindows)
}

// A status that fails for a moment doesn't make it an older server.
func TestLibraryStatusFailsOnce(t *testing.T) {
	r := newLibraryRig(t, libraryFilmMs, 0, film(7, libraryFilmMs), true)
	r.s.refuse = func(w http.ResponseWriter, n int) bool {
		switch n {
		case 1:
			r.s.status = "" // answers 404
		case 2:
			r.s.status = pathStatus
			return false
		}
		http.Error(w, "busy", http.StatusGatewayTimeout)
		return true
	}
	v, closer, err := openVideo(r.film)
	if err != nil {
		t.Fatal(err)
	}
	defer closer.Close()
	p := byPath(context.Background(), "Film #1.mkv, window 1 of 2", r.w, v, r.track, 0, 90_000)
	for range 2 {
		_, err = p.transcribe(context.Background(), "en", true)
	}
	if n, up, _ := r.s.asked(); err != nil || n != 2 || up != 0 {
		t.Errorf("%v; %d by path, %d uploaded, want 2 and 0; log:\n%s", err, n, up, r.log)
	}
	r.says(t, "a status that failed once")
}

// A server that says it reads windows, but names none in its answer, may have
// heard the whole film: a look that finds it there doesn't have it asked for
// the next film, only coming back after being away does.
func TestLibraryNoWindow(t *testing.T) {
	const dur = 3 * 60_000
	r := newLibraryRig(t, dur, 0, film(7, dur), true)
	r.s.set(func() { r.s.edit = func(map[string]int64) map[string]int64 { return nil } })
	r.ask(t, "1.mkv")
	if err := r.w.probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.ask(t, "2.mkv")
	if n, up, _ := r.s.asked(); n != 1 || up != 2 {
		t.Errorf("after a look at the server: %d by path, %d uploaded, want 1 and 2", n, up)
	}
	r.awayAndBack(t)
	r.s.set(func() { r.s.edit = nil })
	r.ask(t, "2.mkv")
	if n, up, _ := r.s.asked(); n != 2 || up != 2 {
		t.Errorf("after it was away: %d by path, %d uploaded, want 2 and 2", n, up)
	}
}

// A window with no audio at all is sent in no way, as without the setting.
func TestLibraryNoAudio(t *testing.T) {
	r := newLibraryRig(t, libraryFilmMs, 200_000, film(7, libraryFilmMs), true)
	if w := r.window(t, 0, 90_000); w.Err == nil || w.Err.Error() != "no audio at 0 ms" {
		t.Errorf("%v", w.Err)
	}
	if n, up, _ := r.s.asked(); n != 0 || up != 0 {
		t.Errorf("%d by path, %d uploaded", n, up)
	}
}

// A sync check ends in the same fix, with every window read by path.
func TestLibrarySync(t *testing.T) {
	const dur = 40 * 60_000
	cues := film(7, dur)
	var fixes []SyncFix
	for _, on := range []bool{false, true} {
		lr := newLibraryRig(t, dur, 7300, cues, on)
		r := newRig(t, &fakeAV{}, moved(cues, func(_ int, ms int64) int64 { return ms + 2500 }))
		r.k.asr, r.k.queue, r.k.open, r.loc.Video = lr.w, lr.q, openVideo, lr.film
		if err := r.run(); err != nil {
			t.Fatal(err)
		}
		fixes = append(fixes, r.syncBody(t))
		if n, up, _ := lr.s.asked(); n+up != media.Windows || on && up != 0 {
			t.Errorf("library_paths %t: %d by path, %d uploaded", on, n, up)
		}
		if s := r.log.String(); strings.Contains(s, "/media") {
			t.Errorf("a path is in the log:\n%s", s)
		}
		lr.noPathLogged(t)
	}
	if !reflect.DeepEqual(fixes[0], fixes[1]) || abs64(fixes[1].OffsetMS+2500) > 100 {
		t.Errorf("uploaded %+v, by path %+v, want the same, about -2500 ms", fixes[0], fixes[1])
	}
}

// A written subtitle is the same by upload, by path, and when the server
// refuses halfway: pieces are kept in the film's times, whichever way they
// were heard, so one make can hold both.
func TestLibraryMake(t *testing.T) {
	cues := film(7, libraryFilmMs)
	var first, cuts []byte
	for _, c := range []struct {
		name            string
		on              bool
		refuseFrom      int
		older           bool // an older server is put in its place then
		slow            bool // a proxy in front stops waiting then, four times
		busy            bool // it stops waiting once, for a server at work for others
		lost            int  // the request whose connection breaks
		windows, upload int
	}{{"uploaded", false, 0, false, false, false, 0, 0, 7}, {"by path", true, 0, false, false, false, 0, 7, 0}, {"refused from piece 3", true, 3, false, false, false, 0, 3, 5},
		{"an older server from piece 3", true, 3, true, false, false, 0, 3, 5}, {"too slow from piece 3", true, 3, false, true, false, 0, 3, 5},
		{"busy at piece 3", true, 3, false, false, true, 0, 8, 0}, {"a connection lost at piece 3", true, 0, false, false, false, 3, 8, 0}} {
		r := newLibraryRig(t, libraryFilmMs, 7300, cues, c.on)
		r.q.first = time.Millisecond // the pause after a timeout
		r.s.refuse = func(w http.ResponseWriter, n int) bool {
			if c.refuseFrom == 0 || n < c.refuseFrom {
				return c.lost > 0 && hangUp(c.lost)(w, n)
			}
			if c.slow {
				if n < c.refuseFrom+4 {
					http.Error(w, "", http.StatusGatewayTimeout)
				}
				return n < c.refuseFrom+4
			}
			if c.busy {
				r.s.status = pathStatus
				if n == c.refuseFrom {
					r.s.status = busyStatus
					http.Error(w, "", http.StatusGatewayTimeout)
				}
				return n == c.refuseFrom
			}
			if c.older {
				r.s.status = `{"tasks":[],"history":[]}`
				http.Error(w, "still at the whole film", http.StatusGatewayTimeout)
				return true
			}
			http.Error(w, "gone", http.StatusNotFound)
			return true
		}
		fi, err := os.Stat(r.film)
		if err != nil {
			t.Fatal(err)
		}
		data := t.TempDir()
		m := &maker{dataDir: data, folders: []Folder{{"movies", r.lib}}, asr: r.w, queue: r.q, cache: newMadeCache(data), logf: r.logf, open: openVideo, reports: newReportStore(data, r.logf)}
		k := offerKey{Track: 4, Lang: "en", Size: fi.Size(), MTime: fi.ModTime().Unix()}
		b, err := m.make(context.Background(), makeReq{Key: k.String(), Language: "en", FileID: 70, Folder: "movies", Path: "Film & Co (2020)/Film #1.mkv"})
		if err != nil {
			t.Fatalf("%s: %v\n%s", c.name, err, r.log)
		}
		if n, up, _ := r.s.asked(); n != c.windows || up != c.upload {
			t.Errorf("%s: %d by path and %d uploaded, want %d and %d", c.name, n, up, c.windows, c.upload)
		}
		// The pieces end in the same pauses too.
		var rep struct {
			Chunks []writeChunk `json:"chunks"`
		}
		_ = filepath.WalkDir(data, func(p string, d os.DirEntry, err error) error {
			if b, rerr := os.ReadFile(p); rerr == nil && len(rep.Chunks) == 0 {
				_ = json.Unmarshal(b, &rep)
			}
			return nil
		})
		ends, _ := json.Marshal(rep.Chunks)
		if first == nil {
			first, cuts = b, ends
			if n := len(parseSRTBack(t, b)); n < 100 || len(rep.Chunks) != 7 || rep.Chunks[0].EndMs%chunkMs == 0 {
				t.Errorf("only %d lines, pieces %s", n, ends)
			}
		} else if !bytes.Equal(b, first) || !bytes.Equal(ends, cuts) {
			t.Errorf("%s: the subtitle or its pieces %s differ from the uploaded ones %s:\n%s", c.name, ends, cuts, b)
		}
		if c.on && r.s.windows[0].Has("clean_audio") {
			t.Error("writing asked for clean_audio, which follows the server's setting")
		}
		r.noPathLogged(t)
		// Nor in anything kept, such as the report.
		_ = filepath.WalkDir(data, func(p string, d os.DirEntry, err error) error {
			if b, rerr := os.ReadFile(p); rerr == nil && bytes.Contains(b, []byte("/media/films")) {
				t.Errorf("the server's path is in %s", p)
			}
			return nil
		})
	}
}

// The language checks of an untagged track go by path as well: one window, of
// the track asked for. A server that hears the whole film, or something else,
// is told by its answer, and the check is uploaded.
func TestLibraryDetect(t *testing.T) {
	whole := func(win map[string]int64) map[string]int64 {
		win["start_ms"], win["end_ms"] = 0, libraryFilmMs
		return win
	}
	for name, tc := range map[string]struct {
		set       func(s *pathServer)
		paths, up int
		next      int // by path, for a window after it
	}{
		"by path":           {func(*pathServer) {}, 1, 0, 1},
		"named in the body": {func(s *pathServer) { s.headerless = true }, 1, 0, 1},
		"an older server":   {func(s *pathServer) { s.status = `{"tasks":[],"history":[]}` }, 0, 1, 0},
		"no window named":   {func(s *pathServer) { s.edit = func(map[string]int64) map[string]int64 { return nil } }, 1, 1, 0},
		"the whole film":    {func(s *pathServer) { s.edit = whole }, 1, 1, 0},
		"another file":      {func(s *pathServer) { s.edit = func(w map[string]int64) map[string]int64 { w["file_size"]++; return w } }, 1, 1, 0},
		"not found there":   {func(s *pathServer) { s.refuse = answers(http.StatusNotFound) }, 1, 1, 0},
		"refused":           {func(s *pathServer) { s.refuse = answers(http.StatusBadRequest) }, 1, 1, 0},
	} {
		r := newLibraryRig(t, libraryFilmMs, 0, film(7, libraryFilmMs), true)
		r.s.set(func() { tc.set(r.s) })
		d := newLangDetector(t.TempDir(), r.w, r.q, openVideo, r.logf)
		got, err := d.check(context.Background(), detectJob{full: r.film, track: r.track})
		if err != nil || got.Lang != "en" || got.Confidence != 0.95 {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
		n, up, _ := r.s.asked()
		if n != tc.paths || up != tc.up {
			t.Errorf("%s: %d by path, %d uploaded, want %d and %d; log:\n%s", name, n, up, tc.paths, tc.up, r.log)
		}
		if n > 0 {
			q := r.s.windows[0]
			from, _ := strconv.Atoi(q.Get("start_ms"))
			to, _ := strconv.Atoi(q.Get("end_ms"))
			if to-from != detectWindowMs || q.Get("audio_stream") != "2" || q.Has("output") || q.Has("language") {
				t.Errorf("%s: asked for %v", name, q)
			}
		}
		if w := r.window(t, 0, 90_000); w.Err != nil {
			t.Errorf("%s: a window after it: %v", name, w.Err)
		}
		if n2, up2, _ := r.s.asked(); n2-n != tc.next || up2-up != 1-tc.next {
			t.Errorf("%s: a window after it: %d by path, %d uploaded", name, n2-n, up2-up)
		}
		r.noPathLogged(t)
	}

	// A busy server isn't sent the same as an upload: the next search asks again.
	r := newLibraryRig(t, libraryFilmMs, 0, film(7, libraryFilmMs), true)
	r.q.first = time.Millisecond // the pause after a timeout
	r.s.set(func() { r.s.refuse = answers(http.StatusServiceUnavailable) })
	got, err := newLangDetector(t.TempDir(), r.w, r.q, openVideo, r.logf).check(context.Background(), detectJob{full: r.film, track: r.track})
	if n, up, _ := r.s.asked(); !errors.Is(err, errASRTimeout) || n != 1 || up != 0 {
		t.Errorf("busy: %+v, %v; %d by path, %d uploaded, want 1 and 0", got, err, n, up)
	}
}

// A window by path that ran out of time isn't sent again like that, nor
// anything else at once: the next try uploads it, which takes the server far
// less. A server busy with something else was never slow, so it goes by path.
func TestLibrarySlow(t *testing.T) {
	late := func(r *libraryRig) func(http.ResponseWriter, int) bool {
		return func(http.ResponseWriter, int) bool {
			r.s.mu.Unlock() // it answers GET /status meanwhile
			time.Sleep(200 * time.Millisecond)
			r.s.mu.Lock()
			return true
		}
	}
	limit := func(r *libraryRig) {
		r.w.detectLimit, r.w.HTTP = 100*time.Millisecond, &http.Client{Timeout: 100 * time.Millisecond}
	}
	for name, c := range map[string]struct {
		set      func(r *libraryRig)
		paths    int // -1 for any number
		uploaded bool
	}{
		"a proxy stops waiting": {func(r *libraryRig) { r.s.refuse = answers(http.StatusGatewayTimeout) }, 1, true},
		"out of time":           {func(r *libraryRig) { r.s.refuse = late(r); limit(r) }, -1, true},
		"busy with another": {func(r *libraryRig) {
			r.s.refuse = late(r)
			limit(r)
			r.w.busyMax = 250 * time.Millisecond
			r.s.status = busyStatus
		}, -1, false},
		"a proxy stops waiting for a busy one": {func(r *libraryRig) { r.s.refuse, r.s.status = answers(http.StatusGatewayTimeout), busyStatus }, 1, false},
	} {
		for _, detect := range []bool{false, true} {
			r := newLibraryRig(t, libraryFilmMs, 0, film(7, libraryFilmMs), true)
			r.q.first = time.Millisecond // the pause after a timeout
			client := r.w.HTTP
			r.s.set(func() { c.set(r) })
			try := func() error {
				if !detect {
					return r.window(t, 0, 90_000).Err
				}
				got, err := newLangDetector(t.TempDir(), r.w, r.q, openVideo, r.logf).check(context.Background(), detectJob{full: r.film, track: r.track})
				if err == nil && got.Lang == "" {
					err = errASRTimeout // kept as Late
				}
				return err
			}
			if err := try(); !errors.Is(err, errASRTimeout) {
				t.Errorf("%s, detect %t: %v, want a timeout", name, detect, err)
			}
			n, up, _ := r.s.asked()
			if up != 0 || n == 0 || c.paths >= 0 && n != c.paths {
				t.Errorf("%s, detect %t: %d by path, %d uploaded, want nothing sent after it", name, detect, n, up)
			}
			r.s.set(func() { r.s.refuse, r.s.status = nil, pathStatus })
			r.w.detectLimit, r.w.HTTP = 0, client
			if err := try(); err != nil {
				t.Errorf("%s, detect %t: the next try: %v", name, detect, err)
			}
			if n2, up2, _ := r.s.asked(); (up2 == 1) != c.uploaded || n2+up2 != n+1 {
				t.Errorf("%s, detect %t: the next try: %d by path, %d uploaded; log:\n%s", name, detect, n2-n, up2, r.log)
			}
			r.noPathLogged(t)
		}
	}
}

// A piece that waited for its turn is looked at again before it is sent: what
// the one ahead of it met may have it uploaded.
func TestLibraryWaitingPiece(t *testing.T) {
	for name, met := range map[string]func(r *libraryRig, ahead *pathWindow){
		"no window named": func(r *libraryRig, ahead *pathWindow) {
			r.s.set(func() { r.s.edit = func(map[string]int64) map[string]int64 { return nil } })
			_, err := ahead.transcribe(context.Background(), "en", true)
			if !errors.Is(err, errNoWindow) || !ahead.refused(err) {
				t.Errorf("the one ahead: %v", err)
			}
		},
		"the film is uploaded": func(r *libraryRig, ahead *pathWindow) { ahead.refused(statusError{code: http.StatusBadRequest}) },
		"the folder is silent": func(r *libraryRig, ahead *pathWindow) {
			ahead.folder.until, ahead.folder.closed = time.Now().Add(time.Hour), errFolderSilent
		},
	} {
		for _, detect := range []bool{false, true} {
			r := newLibraryRig(t, libraryFilmMs, 0, film(7, libraryFilmMs), true)
			v, closer, err := openVideo(r.film)
			if err != nil {
				t.Fatal(err)
			}
			defer closer.Close()
			ahead := byPath(context.Background(), "ahead", r.w, v, r.track, 0, 90_000)
			p := byPath(context.Background(), "waiting", r.w, v, r.track, 100_000, 90_000)
			if ahead == nil || p == nil {
				t.Fatal("not by path")
			}
			met(r, ahead)
			before, _, _ := r.s.asked()
			until := p.folder.until
			if detect {
				_, _, err = p.detect(context.Background())
			} else {
				_, err = p.transcribe(context.Background(), "en", true)
			}
			if err == nil || !p.refused(err) {
				t.Errorf("%s, detect %t: %v, want it uploaded", name, detect, err)
			}
			if n, _, _ := r.s.asked(); n != before {
				t.Errorf("%s, detect %t: it was asked for by path", name, detect)
			}
			if !p.folder.until.Equal(until) || p.folder.silent != "" {
				t.Errorf("%s, detect %t: a folder that wasn't asked counts as silent", name, detect)
			}
		}
	}
}

// busyStatus is a server at work for somebody else.
const busyStatus = `{"tasks":[{"filename":"other.mkv","status":"active","video_duration":7200}],"features":["path_window"],"history":[]}`

// A folder where a second film in a row runs out of time is left alone for a
// while, as one that doesn't answer. A server busy with others isn't slow.
func TestLibraryFolderSlow(t *testing.T) {
	const dur = 3 * 60_000
	r := newLibraryRig(t, dur, 0, film(7, dur), true)
	r.q.first = time.Millisecond
	b, err := os.ReadFile(r.film)
	if err != nil {
		t.Fatal(err)
	}
	ask := func(name string, late bool, paths, uploads int, lines ...string) {
		t.Helper()
		r.film = filepath.Join(r.lib, name)
		touch(t, r.film)
		if err := os.WriteFile(r.film, b, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := r.window(t, 0, 90_000).Err; errors.Is(err, errASRTimeout) != late || !late && err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if n, up, _ := r.s.asked(); n != paths || up != uploads {
			t.Errorf("%s: %d by path, %d uploaded, want %d and %d", name, n, up, paths, uploads)
		}
		r.says(t, name, lines...)
	}
	proxy := func(status string) {
		r.s.set(func() { r.s.refuse, r.s.status = answers(http.StatusGatewayTimeout), status })
	}
	line := "Audio from movies is uploaded: " + whySlow
	ask("1.mkv", false, 1, 0)
	proxy(busyStatus)
	ask("2.mkv", true, 2, 0)
	ask("3.mkv", true, 3, 0)
	proxy(pathStatus)
	ask("3.mkv", true, 4, 0) // still asked by path, and slow now
	ask("3.mkv", false, 4, 1)
	ask("4.mkv", true, 5, 1, line)
	ask("5.mkv", false, 5, 2, line)
	movies := r.w.library.folders[0]
	movies.until = time.Now()
	ask("6.mkv", true, 6, 2, line) // past the pause one film asks again
	ask("7.mkv", false, 6, 3, line)
	movies.until = time.Now()
	r.s.set(func() { r.s.refuse = nil })
	ask("8.mkv", false, 7, 3)
	proxy(pathStatus)
	ask("9.mkv", true, 8, 3) // alone again after a good one
	ask("10.mkv", true, 9, 3, line)
	r.awayAndBack(t)
	ask("11.mkv", true, 10, 3)
	if s := r.log.String(); !strings.Contains(s, "(whisper: the folder is too slow there); this file's audio is uploaded") {
		t.Errorf("the log doesn't say why:\n%s", s)
	}
	r.noPathLogged(t)
}

// A server that didn't say what it can do, once, says nothing about the films
// that wait: they go by path again when it does.
func TestLibraryWaitingNoStatus(t *testing.T) {
	r := newLibraryRig(t, libraryFilmMs, 0, film(7, libraryFilmMs), true)
	v, closer, err := openVideo(r.film)
	if err != nil {
		t.Fatal(err)
	}
	defer closer.Close()
	p := byPath(context.Background(), "waiting", r.w, v, r.track, 0, 90_000)
	r.w.library.asked, r.w.library.ok = true, false // the look for another film failed
	if _, err := p.transcribe(context.Background(), "en", true); !errors.Is(err, errNoPaths) || !p.refused(err) {
		t.Fatalf("%v, want it uploaded this time", err)
	}
	r.w.library.asked = false // as probe does
	if byPath(context.Background(), "next", r.w, v, r.track, 100_000, 90_000) == nil {
		t.Error("the film is uploaded for good")
	}
}

// What an earlier request met says nothing about this one.
func TestLibraryBusyThenSlow(t *testing.T) {
	r := newLibraryRig(t, libraryFilmMs, 0, film(7, libraryFilmMs), true)
	v, closer, err := openVideo(r.film)
	if err != nil {
		t.Fatal(err)
	}
	defer closer.Close()
	p := byPath(context.Background(), "it", r.w, v, r.track, 0, 90_000)
	p.busy = true
	r.w.HTTP = &http.Client{Timeout: 50 * time.Millisecond}
	r.s.set(func() {
		r.s.refuse = func(http.ResponseWriter, int) bool {
			r.s.mu.Unlock()
			time.Sleep(200 * time.Millisecond)
			r.s.mu.Lock()
			return true
		}
	})
	if _, err := p.transcribe(context.Background(), "en", true); !errors.Is(err, errASRTimeout) || p.refused(err) || p.known() == nil {
		t.Errorf("%v, busy %t: want it uploaded next", err, p.busy)
	}
}

// A language check that got no answer in time by path is uploaded the next
// time, also after a restart, which forgets which films are uploaded.
func TestLibraryDetectLate(t *testing.T) {
	r := newLibraryRig(t, libraryFilmMs, 0, film(7, libraryFilmMs), true)
	r.q.first = time.Millisecond
	dir, j := t.TempDir(), detectJob{full: r.film, track: r.track, key: detectKey{Path: "Film #1.mkv", Track: r.track.Number}}
	for _, late := range []int{0, 1} {
		d := newLangDetector(dir, r.w, r.q, openVideo, r.logf)
		d.known[j.key.String()] = detection{At: time.Now().Unix(), Late: late}
		n, up, _ := r.s.asked()
		if got, err := d.check(context.Background(), j); err != nil || got.Lang == "" {
			t.Fatalf("late %d: %+v, %v", late, got, err)
		}
		if n2, up2, _ := r.s.asked(); (n2 > n) != (late == 0) || (up2 > up) != (late == 1) {
			t.Errorf("late %d: %d by path, %d uploaded", late, n2-n, up2-up)
		}
	}
}

// answers refuses every path request with code.
func answers(code int) func(http.ResponseWriter, int) bool {
	return func(w http.ResponseWriter, _ int) bool { http.Error(w, "no", code); return true }
}

// A window with a damaged spot is uploaded and counts as heard up to it, as
// without the setting. The film's other windows go by path.
func TestLibraryDamaged(t *testing.T) {
	r := newLibraryRig(t, libraryFilmMs, 0, film(7, libraryFilmMs), true)
	b, err := os.ReadFile(r.film)
	if err != nil {
		t.Fatal(err)
	}
	// The stand-in server can't read past damage, so it has a whole copy.
	r.s.root = t.TempDir()
	there := strings.Replace(r.film, r.lib, r.s.root, 1)
	touch(t, there)
	if err := os.WriteFile(there, b, 0o644); err != nil {
		t.Fatal(err)
	}
	// The second half of the cluster from 0:40 to 0:45.
	id, at := []byte{0x1F, 0x43, 0xB6, 0x75}, 0
	for range 9 {
		at += bytes.Index(b[at:], id) + len(id)
	}
	end := at + bytes.Index(b[at:], id)
	clear(b[at+(end-at)/2 : end])
	if err := os.WriteFile(r.film, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if w := r.window(t, 0, 90_000); w.Err != nil || w.endMs(90_000) < 41_000 || w.endMs(90_000) > 45_000 {
		t.Errorf("heard up to %d, %v; want up to the damage", w.endMs(90_000), w.Err)
	}
	if n, up, _ := r.s.asked(); n != 0 || up != 1 {
		t.Errorf("at the damage: %d by path, %d uploaded, want 0 and 1", n, up)
	}
	if w := r.window(t, 100_000, 90_000); w.Err != nil {
		t.Error(w.Err)
	}
	if n, up, _ := r.s.asked(); n != 1 || up != 1 {
		t.Errorf("after it: %d by path, %d uploaded, want 1 and 1", n, up)
	}
}

// withCues puts an index of every cluster in front of a lateFilm's first.
func withCues(film []byte) []byte {
	id, at := []byte{0x1F, 0x43, 0xB6, 0x75}, []int{}
	for i := bytes.Index(film, id); i >= 0; {
		at = append(at, i)
		n := bytes.Index(film[i+4:], id)
		if n < 0 {
			break
		}
		i += 4 + n
	}
	u32 := func(n int) []byte { return binary.BigEndian.AppendUint32(nil, uint32(n)) }
	seg := bytes.Index(film, []byte{0x18, 0x53, 0x80, 0x67}) + 12
	index := func(shift int) []byte {
		var points [][]byte
		for k, pos := range at {
			points = append(points, el(0xBB, el(0xB3, u32(5000*k)), el(0xB7, el(0xF7, []byte{1}), el(0xF1, u32(pos-seg+shift)))))
		}
		return el(0x1C53BB6B, points...)
	}
	return slices.Concat(film[:at[0]], index(len(index(0))), film[at[0]:])
}

// A window whose start is damaged is uploaded too: the server would fill the
// damage with silence and not say so.
func TestLibraryDamagedAtStart(t *testing.T) {
	r := newLibraryRig(t, libraryFilmMs, 0, film(7, libraryFilmMs), true)
	b, err := os.ReadFile(r.film)
	if err != nil {
		t.Fatal(err)
	}
	b = withCues(b)
	r.s.root = t.TempDir() // the stand-in server can't read past damage
	there := strings.Replace(r.film, r.lib, r.s.root, 1)
	touch(t, there)
	if err := os.WriteFile(there, b, 0o644); err != nil {
		t.Fatal(err)
	}
	// The whole cluster from 1:40 to 1:45.
	id, at := []byte{0x1F, 0x43, 0xB6, 0x75}, 0
	for range 21 {
		at += bytes.Index(b[at:], id) + len(id)
	}
	clear(b[at-len(id) : at+bytes.Index(b[at:], id)])
	if err := os.WriteFile(r.film, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if w := r.window(t, 100_000, 90_000); w.Err != nil || w.BaseMs < 105_000 || w.BaseMs > 105_100 {
		t.Errorf("heard from %d, %v; want from the damage's end", w.BaseMs, w.Err)
	}
	if n, up, _ := r.s.asked(); n != 0 || up != 1 {
		t.Errorf("at the damage: %d by path, %d uploaded, want 0 and 1", n, up)
	}
	if w := r.window(t, 0, 90_000); w.Err != nil {
		t.Error(w.Err)
	}
	if n, up, _ := r.s.asked(); n != 1 || up != 1 {
		t.Errorf("before it: %d by path, %d uploaded, want 1 and 1", n, up)
	}
}
