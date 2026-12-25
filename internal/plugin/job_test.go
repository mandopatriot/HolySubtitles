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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"whisper-subtitles/internal/media"
)

// writeSRT writes cues as an SRT file.
func writeSRT(t *testing.T, p string, cues []Cue) {
	t.Helper()
	ts := func(ms int64) string {
		return fmt.Sprintf("%02d:%02d:%02d,%03d", ms/3_600_000, ms/60_000%60, ms/1000%60, ms%1000)
	}
	var b strings.Builder
	for i, c := range cues {
		fmt.Fprintf(&b, "%d\n%s --> %s\n%s\n\n", i+1, ts(c.StartMs), ts(c.EndMs), c.Text)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fakeAV is a video and a Whisper server at once: Extract records the
// window, and Transcribe answers with what hearWords made for it.
type fakeAV struct {
	dur     int64
	tracks  []media.Track
	heard   map[int64]Transcript // by window start
	mu      sync.Mutex
	last    int64
	extract []struct{ start, dur, max int64 }
	langs   []string
	paths   []string
	names   []string          // uploadName of each upload
	onCall  func(n int) error // optional: an error for upload n (from 1)
	onRead  func() error      // optional: an error for a read of the video
	calls   int
	// hearAt, when set, hears a window heard has none for, such as a
	// probe between the usual windows.
	hearAt func(start int64) Transcript
	// baseOff puts each window's first block this many ms after the start
	// asked for, as a real file's blocks do.
	baseOff int64
	// capMs, when set, is how much of a piece fits an upload.
	capMs int64
}

func (f *fakeAV) Duration() int64          { return f.dur }
func (f *fakeAV) AllTracks() []media.Track { return f.tracks }
func (f *fakeAV) Extract(t media.Track, start, dur, max int64, w io.Writer) (media.Window, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.last = start
	f.extract = append(f.extract, struct{ start, dur, max int64 }{start, dur, max})
	if f.onRead != nil {
		if err := f.onRead(); err != nil {
			return media.Window{}, err
		}
	}
	n, err := w.Write(bytes.Repeat([]byte("a"), 1000))
	win := media.Window{BaseMs: start + f.baseOff, EndMs: start + dur, Blocks: 10, Bytes: int64(n)}
	if f.capMs > 0 && f.capMs < dur {
		win.EndMs, win.Capped = start+f.capMs, true
	}
	return win, err
}

func (f *fakeAV) Transcribe(ctx context.Context, path, lang string) (Transcript, error) {
	f.mu.Lock()
	f.calls++
	n, start := f.calls, f.last
	f.langs = append(f.langs, lang)
	f.paths = append(f.paths, path)
	f.names = append(f.names, uploadName(ctx))
	hook := f.onCall
	f.mu.Unlock()
	if _, err := os.Stat(path); err != nil {
		return Transcript{}, fmt.Errorf("window file missing during upload: %v", err)
	}
	if hook != nil {
		if err := hook(n); err != nil {
			return Transcript{}, err
		}
	}
	if tr, ok := f.heard[start]; ok || f.hearAt == nil {
		return tr, nil
	}
	return f.hearAt(start), nil
}

func engTrack() media.Track {
	return media.Track{Number: 1, Audio: true, Enabled: true, Default: true, CodecID: "A_AAC", Language: "eng"}
}

// newFakeAV hears the film's cues placed at k*cue + b, with word timings.
func newFakeAV(cues []Cue, k, b float64) *fakeAV {
	f := &fakeAV{dur: filmMs, tracks: []media.Track{engTrack()}, heard: map[int64]Transcript{}}
	for _, w := range hearWords(cues, filmMs, k, b, "en", 31) {
		f.heard[w.BaseMs] = w.Tr
	}
	return f
}

// fakeTitle serves title 7's subtitles (subtitle 700 on file 70) and
// records sync calls. row can change between calls.
type fakeTitle struct {
	mu    sync.Mutex
	row   SubRow
	gets  atomic.Int32
	syncs []string
	// syncErr, when set, is a sync's 400 answer.
	syncErr string
	// turnDowns are the turn-down bodies; turnDownErr, when set, is
	// answered instead.
	turnDowns   []string
	turnDownErr int
	// kind is what GET /api/v1/titles/7 says title 7 is; "" is a movie,
	// "fail" answers 503, "gone" 404.
	kind string
	// made is the language title 7 was made in; "" is not known.
	made string
	// episodes answer GET /api/v1/titles/7/episodes; file 70 is of item 77,
	// and of Version version.
	episodes []EpisodeInfo
	version  string
	// filesFail answers 503 to GET /api/v1/titles/7/subtitles; extra
	// files are listed after file 70.
	filesFail bool
	extra     []FileView
	// syncing, when set, runs before a sync is answered.
	syncing func()
}

func (ft *fakeTitle) server(t *testing.T) *HolyArrs {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, `{"error":"no token"}`, http.StatusUnauthorized)
			return
		}
		ft.mu.Lock()
		defer ft.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/titles/7" && ft.kind == "fail":
			http.Error(w, `{"error":"busy"}`, http.StatusServiceUnavailable)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/titles/7" && ft.kind == "gone":
			http.Error(w, `{"error":"no such title"}`, http.StatusNotFound)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/titles/7":
			kind := ft.kind
			if kind == "" {
				kind = "movie"
			}
			json.NewEncoder(w).Encode(map[string]any{"id": 7, "kind": kind, "name": "Film", "original_language": ft.made})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/titles/7/subtitles" && ft.filesFail:
			http.Error(w, `{"error":"busy"}`, http.StatusServiceUnavailable)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/titles/7/subtitles":
			ft.gets.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"files": append([]FileView{{FileID: 70, ItemID: 77, VersionLabel: ft.version, RelativePath: "Film/Film.mkv", Subtitles: []SubRow{ft.row}}}, ft.extra...)})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/titles/7/episodes" && ft.kind == "show":
			json.NewEncoder(w).Encode(map[string]any{"episodes": ft.episodes})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/subtitles/700/sync":
			b, _ := io.ReadAll(r.Body)
			if r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("sync sent as %q", r.Header.Get("Content-Type"))
			}
			if ft.syncErr != "" {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": ft.syncErr})
				return
			}
			ft.syncs = append(ft.syncs, string(b))
			if ft.syncing != nil {
				ft.syncing()
			}
			nr := ft.row
			nr.ID = 701
			json.NewEncoder(w).Encode(nr)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/subtitles/700/turn-down":
			if ft.turnDownErr != 0 {
				http.Error(w, `{"error":"only a subtitle HolyArrs fetched from a site can be turned down"}`, ft.turnDownErr)
				return
			}
			b, _ := io.ReadAll(r.Body)
			ft.turnDowns = append(ft.turnDowns, string(b))
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, `{"error":"no such route"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	ha, err := newHolyArrs(srv.URL, "tok")
	if err != nil {
		t.Fatal(err)
	}
	return ha
}

type checkRig struct {
	k    *checker
	av   *fakeAV
	ft   *fakeTitle
	c    Candidate
	loc  Located
	log  *syncBuf
	data string
	cues []Cue
}

func newRig(t *testing.T, av *fakeAV, cues []Cue) *checkRig {
	t.Helper()
	lib, data := t.TempDir(), t.TempDir()
	writeSRT(t, filepath.Join(lib, "Film/Film.en.srt"), cues)
	touch(t, filepath.Join(lib, "Film/Film.mkv"))
	loc, err := locate([]Folder{{"movies", lib}}, "Film/Film.mkv", "Film/Film.en.srt")
	if err != nil {
		t.Fatal(err)
	}
	rel, score := "Film/Film.en.srt", 80
	ft := &fakeTitle{row: SubRow{ID: 700, FileID: 70, Language: "en", Place: "beside", RelativePath: &rel,
		Score: &score, Origin: "fetched", State: "present"}}
	log := &syncBuf{}
	k := &checker{ha: ft.server(t), asr: av, queue: newASRQueue(), dataDir: data, logf: func(f string, a ...any) { fmt.Fprintf(log, f+"\n", a...) },
		open: func(string) (video, io.Closer, error) { return av, io.NopCloser(nil), nil }}
	c := Candidate{TitleID: 7, SubtitleID: 700, FileID: 70, VideoRel: "Film/Film.mkv", SubRel: rel, Language: "en", Format: "srt", Score: &score}
	return &checkRig{k: k, av: av, ft: ft, c: c, loc: loc, log: log, data: data, cues: cues}
}

func (r *checkRig) run() error { return r.k.check(context.Background(), r.c, r.loc) }

func (r *checkRig) syncBody(t *testing.T) SyncFix {
	t.Helper()
	r.ft.mu.Lock()
	defer r.ft.mu.Unlock()
	if len(r.ft.syncs) != 1 {
		t.Fatalf("%d sync calls, want 1: %v", len(r.ft.syncs), r.ft.syncs)
	}
	var f SyncFix
	dec := json.NewDecoder(strings.NewReader(r.ft.syncs[0]))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		t.Fatal(err)
	}
	return f
}

func (r *checkRig) noSync(t *testing.T) {
	t.Helper()
	r.ft.mu.Lock()
	defer r.ft.mu.Unlock()
	if len(r.ft.syncs) != 0 {
		t.Errorf("sync sent: %v", r.ft.syncs)
	}
}

// noWindowFiles: every window file was removed after its upload.
func (r *checkRig) noWindowFiles(t *testing.T) {
	t.Helper()
	if m, _ := filepath.Glob(filepath.Join(r.data, "*")); len(m) != 0 {
		t.Errorf("left in the data folder: %v", m)
	}
}

func TestCheckSyncsOffset(t *testing.T) {
	cues := film(21, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 2500), cues)
	if err := r.run(); err != nil {
		t.Fatal(err)
	}
	f := r.syncBody(t)
	if math.Abs(float64(f.OffsetMS)-2500) > 30 || f.FromFPS != 0 || f.ToFPS != 0 {
		t.Errorf("sent %+v, want offset 2500 within 30 and no frame rates", f)
	}
	if !strings.Contains(r.ft.syncs[0], `"offset_ms"`) || strings.Contains(r.ft.syncs[0], "fps") {
		t.Errorf("body %s", r.ft.syncs[0])
	}
	// 12 windows of 90 s, capped at 64 MiB, each sent with the track's
	// language, from files in the data folder that are gone afterwards.
	starts := media.WindowStarts(filmMs)
	if len(r.av.extract) != len(starts) {
		t.Fatalf("%d windows, want %d", len(r.av.extract), len(starts))
	}
	for i, e := range r.av.extract {
		if e.start != starts[i] || e.dur != media.WindowMs || e.max != uploadCapBytes {
			t.Errorf("window %d: %+v", i, e)
		}
	}
	for i, l := range r.av.langs {
		if l != "en" {
			t.Errorf("upload %d sent language %q, want en", i, l)
		}
		if filepath.Dir(r.av.paths[i]) != r.data || !strings.HasPrefix(filepath.Base(r.av.paths[i]), "window-") {
			t.Errorf("upload %d from %s", i, r.av.paths[i])
		}
	}
	r.noWindowFiles(t)
	if !strings.Contains(r.log.String(), "synced") || !strings.Contains(r.log.String(), "now subtitle 701") {
		t.Errorf("log: %s", r.log)
	}
	// Re-read before the sync: one GET.
	if r.ft.gets.Load() != 1 {
		t.Errorf("%d reads of the title, want 1", r.ft.gets.Load())
	}
}

// A stop or the time limit during the Sync call doesn't lose what HolyArrs
// did: the sync is recorded as this plugin's.
func TestCheckStoppedWhileSyncing(t *testing.T) {
	cues := film(21, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 2500), cues)
	var got []SyncedRow
	r.k.synced = func(s SyncedRow) { got = append(got, s) }
	out := &syncOutcome{}
	ctx, stop := context.WithCancel(withOutcome(context.Background(), out))
	r.ft.syncing = func() { stop(); time.Sleep(100 * time.Millisecond) }
	if err := r.k.check(ctx, r.c, r.loc); err != nil || !out.Synced || out.NowID != 701 {
		t.Errorf("%v, outcome %+v", err, out)
	}
	if len(got) != 1 || got[0].SubtitleID != 701 {
		t.Errorf("recorded %+v", got)
	}
}

// A machine translation is checked and reported, never synced: HolyArrs would
// not replace it with a person's any more. One an earlier version synced isn't
// synced once more either.
func TestMachineMadeNotSynced(t *testing.T) {
	cues := film(21, filmMs)
	fps := newFakeAV(cues, 25/(24000.0/1001), -120)
	for _, c := range []struct {
		name string
		av   *fakeAV
		set  func(*checkRig)
		note string
	}{
		{"shift", newFakeAV(cues, 1, 2500), func(*checkRig) {}, "it needs a shift of +2.5 s, but a machine translation isn't synced"},
		{"frame rate", fps, func(*checkRig) {}, "it needs a frame-rate change from 25 to 23.976 fps and a shift of "},
		{"check only", newFakeAV(cues, 1, 2500), func(r *checkRig) { r.k.checkOnly = true }, "it needs a shift of +2.5 s"},
		{"re-check", newFakeAV(cues, 1, 2500), func(r *checkRig) { r.c.Again, r.ft.row.Sync = true, map[string]any{"offset_ms": 1000.0} }, "it needs a shift of +2.5 s"},
		{"refused end", newFakeAV(cues, 1, 2500), func(r *checkRig) {
			r.av.onCall = func(k int) error {
				if k > 10 {
					return statusError{413, "whisper: answered 413"}
				}
				return nil
			}
		}, "it needs a shift of +2.5 s"},
	} {
		r := newRig(t, c.av, cues)
		r.c.Machine = true
		c.set(r)
		out := &syncOutcome{}
		err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
		r.noSync(t)
		e := syncEntryFor(r.c, out, err, time.Now())
		if e.Outcome != "left alone" || !strings.HasPrefix(e.Note, c.note) || len(e.Note) > statusNoteMax || stoppedByLimit(context.Background(), err) {
			t.Errorf("%s: %+v", c.name, e)
		}
		if rep := out.Report; rep == nil || rep.Fix != nil || rep.LinesMeasured == 0 {
			t.Errorf("%s: report %+v", c.name, rep)
		}
	}
}

// In one title, by a check of the title and by its own event, the machine
// translation is left as it is while the person's subtitle is synced.
func TestMachineMadeInTitle(t *testing.T) {
	cues := film(21, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 2500), cues)
	lib, rel, made := filepath.Dir(filepath.Dir(r.loc.Video)), "Film/Film 4K.en.srt", "translated"
	writeSRT(t, filepath.Join(lib, rel), cues)
	touch(t, filepath.Join(lib, "Film/Film 4K.mkv"))
	r.ft.extra = []FileView{{FileID: 71, RelativePath: "Film/Film 4K.mkv", Subtitles: []SubRow{
		{ID: 900, FileID: 71, Language: "en", Place: "beside", RelativePath: &rel, Origin: "fetched", State: "present", Made: &made}}}}
	a, err := newApp(t.TempDir(), readySettings(), r.k.ha, []Folder{{"movies", lib}}, r.log)
	if err != nil {
		t.Fatal(err)
	}
	a.check = r.k.check
	a.runJob(context.Background(), Job{TitleID: 7, Manual: true})
	a.runJob(context.Background(), Job{EventID: 1, TitleID: 7, Kind: "movie", FileID: 71, Path: rel})
	r.syncBody(t)
	var got []string
	s, _ := a.status.recent()
	for _, e := range s {
		got = append(got, fmt.Sprint(e.SubtitleID, " ", e.Outcome))
	}
	if want := "900 left alone, 900 left alone, 700 synced"; strings.Join(got, ", ") != want {
		t.Errorf("%s, want %s; log:\n%s", strings.Join(got, ", "), want, r.log)
	}
}

// HolyArrs answers 400 both when its own disk or database fails during a Sync
// and when it refuses one: only the first is tried again.
func TestSyncDiskErrorTriedAgain(t *testing.T) {
	cues := film(21, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 2500), cues)
	r.ft.syncErr = "write /data/movies/Film/.Film.en.srt.tmp: no space left on device"
	if err := r.run(); err == nil || !strings.Contains(err.Error(), "no space left") || !stoppedByLimit(context.Background(), err) {
		t.Errorf("a full disk in HolyArrs: %v; want it tried again", err)
	}
	for msg, again := range map[string]bool{
		"database is locked": true,
		// The texts of HolyArrs 1.4.12.
		"this Library folder is look-only: HolyArrs shows what is in it but never changes its files": false,
		"the subtitle file is not a regular file under 5 MB":                                         false,
		"subtitle is too big": false,
		"timing fixes work on srt, vtt, ass and ssa, not sub":                                                                   false,
		`send any of {"offset_ms": 1500, "breaks": [{"from_ms": 600000, "offset_ms": 4500}], "from_fps": 25, "to_fps": 23.976}`: false,
	} {
		r.ft.syncErr = msg
		if _, err := r.k.ha.Sync(context.Background(), 700, SyncFix{OffsetMS: 1500}); err == nil || stoppedByLimit(context.Background(), err) != again {
			t.Errorf("%q: %v; tried again should be %v", msg, err, again)
		}
	}
}

func TestCheckSyncsFrameRate(t *testing.T) {
	cues := film(22, filmMs)
	r := newRig(t, newFakeAV(cues, 25/(24000.0/1001), -120), cues)
	if err := r.run(); err != nil {
		t.Fatal(err)
	}
	f := r.syncBody(t)
	if f.FromFPS != 25 || f.ToFPS != 23.976 || math.Abs(float64(f.OffsetMS)+120) > 30 {
		t.Errorf("sent %+v, want 25 to 23.976 and -120 ms", f)
	}
}

func TestCheckOnlySendsNothing(t *testing.T) {
	cues := film(23, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 2500), cues)
	r.k.checkOnly = true
	if err := r.run(); err != nil {
		t.Fatal(err)
	}
	r.noSync(t)
	if !strings.Contains(r.log.String(), `check only, would send {"offset_ms":25`) {
		t.Errorf("log: %s", r.log)
	}
}

func TestCheckInSyncLeftAlone(t *testing.T) {
	cues := film(24, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 0), cues)
	err := r.run()
	if !errors.Is(err, errRule) || !strings.Contains(err.Error(), "already in sync") {
		t.Errorf("got %v", err)
	}
	r.noSync(t)
	r.noWindowFiles(t)
	if r.ft.gets.Load() != 0 {
		t.Errorf("HolyArrs read %d times for a subtitle left alone", r.ft.gets.Load())
	}
}

// A subtitle that is right but for a part isn't called in sync: the report
// says so and scores it low enough for the refresh list. Nothing is sent.
func TestCheckInSyncButForAPart(t *testing.T) {
	// A 30 minute episode, 20 s late from the last window on.
	const length = 30 * 60_000
	late := film(53, length)
	m := slices.IndexFunc(late, func(q Cue) bool { return q.StartMs >= 1_440_000 })
	sceneGap(late, m, 20_000)
	from := late[m].StartMs
	lateAV := cutAV(late, func(ms int64) (float64, bool) {
		if ms >= from {
			ms -= 20_000
		}
		return float64(ms), true
	}, true, 53)
	lateAV.dur = length
	// A film 12 minutes late from minute 55 on, more than the check looks.
	far, place, _ := adCut(51, []int64{55}, []int64{720_000})
	for _, c := range []struct {
		name string
		cues []Cue
		av   *fakeAV
		why  string
	}{
		{"late from the last window on", late, lateAV, "window 12, at an end of the subtitle, heard its lines -"},
		{"over 10 minutes late after a gap", far, cutAV(far, place, true, 51), "5 windows, the first window 8, heard its lines -"},
	} {
		r := newRig(t, c.av, c.cues)
		out := &syncOutcome{}
		err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
		r.noSync(t)
		if !errors.Is(err, errRule) || !strings.Contains(err.Error(), "only part of it is in sync: "+c.why) || out.Misfit || out.TurnedDown {
			t.Errorf("%s: %v, %+v", c.name, err, out)
		}
		if s := scoreSync(out.Report); !out.Report.PartOff || s.Score != scorePartOffMost || s.Sure != "high" {
			t.Errorf("%s: part off %v, scores %d, sure %s", c.name, out.Report.PartOff, s.Score, s.Sure)
		}
	}
}

// What a right subtitle can read like is not a part that is off.
func TestWrongPart(t *testing.T) {
	at := func(shifts ...float64) []anchor {
		as := anchorsAt(shifts...) // 5 lines a window
		for i := range as {
			as[i].first = 10*as[i].window + i%5
			as[i].last = as[i].first
		}
		return as
	}
	few := at(0, 0, 0, 0, 0, 0, 0, -20_000)
	few = few[:len(few)-1]
	noise := at(0, 0, 0, 0, 0, 0, 0, 0)
	for i, d := range []float64{-20_000, 5000, 90_000, 5100, 5200, -40_000, 60_000} {
		noise = append(noise, anchor{window: 8, first: 80 + i, last: 80 + i, d: d})
	}
	song := at(0, 0, 0, 0, 0, 0, 0, 80_000)
	for i := range song[35:] {
		song[35+i].first, song[35+i].last = 60+i, 60+i // the lines window 7 heard
	}
	for _, c := range []struct {
		name    string
		offset  int64 // what the rest hears
		anchors []anchor
		wrong   bool
	}{
		{"all right", 0, at(0, 0, 0, 0, 0, 0, 0, 0), false},
		{"the last 20 s off", 0, at(0, 0, 0, 0, 0, 0, 0, -20_000), true},
		{"the first 2 s off", 0, at(2000, 0, 0, 0, 0, 0, 0, 0), true},
		{"the last 1.9 s off", 0, at(0, 0, 0, 0, 0, 0, 0, 1900), false},
		{"the last 2.4 s off, the rest 0.5 s early", 500, at(500, 500, 500, 500, 500, 500, 500, 2400), false},
		{"the last 1.9 s off, the one before 20 s", 0, at(0, 0, 0, 0, 0, 0, -20_000, 1900), true},
		{"one in the middle 20 s off", 0, at(0, 0, 0, 0, -20_000, 0, 0, 0), false},
		{"four lines of the last 20 s off", 0, few, false},
		{"the last matched lines anywhere", 0, noise, false},
		{"the last heard a song again", 0, song, false},
	} {
		r := FitResult{inSync: true, Timing: "words", OffsetMs: c.offset, anchors: c.anchors}
		if why, wrong := r.wrongPart(nil, "en", make([]WindowText, 9)); wrong != c.wrong {
			t.Errorf("%s: %t (%s), want %t", c.name, wrong, why, c.wrong)
		}
	}
}

// The file or the row changing while the audio was checked stops the sync.
func TestCheckChangedBeforeSync(t *testing.T) {
	cues := film(25, filmMs)
	for _, c := range []struct {
		name   string
		change func(r *checkRig)
		want   string
	}{
		{"file edited", func(r *checkRig) {
			os.WriteFile(r.loc.Sub, []byte("1\n00:00:01,000 --> 00:00:02,000\nhello\n"), 0o644)
		}, "the file changed"},
		{"synced by hand", func(r *checkRig) {
			r.ft.mu.Lock()
			r.ft.row.Sync = map[string]any{"offset_ms": 500}
			r.ft.mu.Unlock()
		}, "timing was changed"},
		{"replaced", func(r *checkRig) {
			r.ft.mu.Lock()
			r.ft.row.State = "replaced"
			r.ft.mu.Unlock()
		}, "changed in HolyArrs"},
		{"removed", func(r *checkRig) {
			r.ft.mu.Lock()
			r.ft.row.ID = 999
			r.ft.mu.Unlock()
		}, "gone"},
	} {
		r := newRig(t, newFakeAV(cues, 1, 2500), cues)
		r.av.onCall = func(n int) error {
			if n == media.Windows {
				c.change(r)
			}
			return nil
		}
		err := r.run()
		if !errors.Is(err, errRule) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
		r.noSync(t)
	}
}

func TestCheckUntaggedTrackSendsNoLanguage(t *testing.T) {
	cues := film(26, filmMs)
	av := newFakeAV(cues, 1, 2500)
	tr := engTrack()
	tr.Language = "und"
	av.tracks = []media.Track{tr}
	r := newRig(t, av, cues)
	if err := r.run(); err != nil {
		t.Fatal(err)
	}
	for i, l := range av.langs {
		if l != "" {
			t.Errorf("upload %d sent language %q for an untagged track", i, l)
		}
	}
	r.syncBody(t)
}

func TestCheckOtherLanguageUploadsNothing(t *testing.T) {
	cues := film(27, filmMs)
	av := newFakeAV(cues, 1, 2500)
	tr := engTrack()
	tr.Language = "spa"
	av.tracks = []media.Track{tr}
	r := newRig(t, av, cues)
	err := r.run()
	if !errors.Is(err, errRule) || !strings.Contains(err.Error(), "spa") {
		t.Errorf("got %v", err)
	}
	if len(av.extract) != 0 || av.calls != 0 {
		t.Errorf("%d windows cut, %d uploads for a Spanish-only video", len(av.extract), av.calls)
	}
}

// A track's bitrate shortens the window to fit 64 MiB, down to 30 s.
func TestCheckWindowLengthByBitrate(t *testing.T) {
	cues := film(28, filmMs)
	for _, c := range []struct {
		bps    int64
		durMs  int64
		refuse bool
	}{
		{640_000, media.WindowMs, false},                            // AC-3 5.1: 90 s is 7.2 MB
		{8_000_000, uploadCapBytes * 8 * 1000 / 8_000_000, false},   // 67.1 s
		{17_800_000, uploadCapBytes * 8 * 1000 / 17_800_000, false}, // just over 30 s
		{18_000_000, 0, true},                                       // 29.8 s: refused
	} {
		av := newFakeAV(cues, 1, 2500)
		tr := engTrack()
		tr.BPS = c.bps
		av.tracks = []media.Track{tr}
		r := newRig(t, av, cues)
		err := r.run()
		if c.refuse {
			if !errors.Is(err, errRule) || len(av.extract) != 0 {
				t.Errorf("%d b/s: %v, %d windows cut; want refused before cutting", c.bps, err, len(av.extract))
			}
			continue
		}
		if len(av.extract) == 0 || av.extract[0].dur != c.durMs {
			t.Errorf("%d b/s: windows %+v, want %d ms", c.bps, av.extract, c.durMs)
		}
	}
}

// A sync window behind a make's upload logs that it waits and when it gets
// the slot; a window that finds it free logs nothing about it.
func TestCheckLogsSlotWait(t *testing.T) {
	cues := film(31, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 2500), cues)
	hold, err := r.k.queue.acquire(context.Background(), prioMake)
	if err != nil {
		t.Fatal(err)
	}
	errc := make(chan error, 1)
	go func() { errc <- r.run() }()
	waitQueued(t, r.k.queue, prioSync, 1)
	time.Sleep(200 * time.Millisecond)
	hold()
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	log := r.log.String()
	n := len(media.WindowStarts(filmMs))
	wait := fmt.Sprintf("subtitle 700 (en, Film/Film.en.srt), window 1 of %d: waiting for the Whisper slot, held by a subtitle being written (1 upload goes first)\n", n)
	if !strings.Contains(log, wait) || !regexp.MustCompile(fmt.Sprintf(`window 1 of %d: got the Whisper slot after ([2-9]00ms|[0-9.]+s)\n`, n)).MatchString(log) {
		t.Errorf("log: %s", log)
	}
	if strings.Count(log, "Whisper slot") != 2 {
		t.Errorf("windows that found the slot free logged it: %s", log)
	}
}

// An upload with no answer in time ends the check at once, and the next
// upload waits for the pause, which doubles up to its limit and ends with
// an answer.
func TestCheckUploadTimeoutPauses(t *testing.T) {
	cues := film(29, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 2500), cues)
	r.k.queue = newASRQueueWith(150*time.Millisecond, 400*time.Millisecond)
	r.av.onCall = func(n int) error {
		if n == 3 {
			return fmt.Errorf("%w (10m0s): context deadline exceeded", errASRTimeout)
		}
		return nil
	}
	err := r.run()
	if !errors.Is(err, errASRTimeout) || r.av.calls != 3 {
		t.Fatalf("got %v after %d uploads; want the timeout after 3", err, r.av.calls)
	}
	r.noSync(t)
	r.noWindowFiles(t)
	if !strings.Contains(r.log.String(), "no uploads for 150ms") {
		t.Errorf("log: %s", r.log)
	}
	// The next check waits out the pause before its first upload.
	r.av.onCall = nil
	t0 := time.Now()
	var first time.Duration
	r.av.onCall = func(n int) error {
		if n == 4 {
			first = time.Since(t0)
		}
		return nil
	}
	if err := r.run(); err != nil {
		t.Fatal(err)
	}
	if first < 100*time.Millisecond {
		t.Errorf("first upload after %s, inside the 150 ms pause", first)
	}
	// Doubling, capped, and reset by an answer.
	g := newASRQueueWith(time.Second, 3*time.Second)
	for i, want := range []time.Duration{time.Second, 2 * time.Second, 3 * time.Second, 3 * time.Second} {
		if got := g.timedOut(); got != want {
			t.Errorf("timeout %d: pause %s, want %s", i+1, got, want)
		}
	}
	g.answered()
	if got := g.timedOut(); got != time.Second {
		t.Errorf("after an answer: pause %s, want %s", got, time.Second)
	}
	// A stop while paused ends the wait.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := g.acquire(ctx, prioSync); !errors.Is(err, context.Canceled) {
		t.Errorf("wait after a stop: %v", err)
	}
	if backoffFirst != 5*time.Minute || backoffMax != time.Hour || asrUploadTimeout != 9*time.Minute+40*time.Second ||
		asrUploadTimeout+statusTimeout >= 10*time.Minute { // HolyArrs's proxy ends the connection then
		t.Errorf("pause %s to %s, upload limit %s; want 5m, 1h and 9m40s", backoffFirst, backoffMax, asrUploadTimeout)
	}
}

// The real client: a server that answers too late is a timeout, tried once.
func TestTranscribeTimeoutNotRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/asr" {
			http.NotFound(w, r) // no /status: not Whisper Pro ASR
			return
		}
		calls.Add(1)
		io.Copy(io.Discard, r.Body)
		select {
		case <-time.After(5 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	w := newWhisper(srv.URL)
	w.RetryWait = time.Millisecond
	w.HTTP.Timeout = 50 * time.Millisecond
	_, err := w.Transcribe(context.Background(), windowFile(t, []byte("mka")), "en")
	if !errors.Is(err, errASRTimeout) || !errors.Is(err, ErrASR) {
		t.Errorf("got %v, want a timeout", err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("%d calls, want 1: a timeout is not retried", n)
	}
}

func TestOpenVideoRefusesOtherContainers(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"film.mp4", "film.avi", "film.ts"} {
		p := filepath.Join(dir, name)
		touch(t, p)
		if _, _, err := openVideo(p); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "not supported yet") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A .mkv that isn't one is left alone, not a crash.
	p := filepath.Join(dir, "broken.mkv")
	os.WriteFile(p, []byte("not matroska"), 0o644)
	if _, _, err := openVideo(p); !errors.Is(err, errRule) {
		t.Errorf("broken.mkv: %v", err)
	}
	// A disk that fails while the header is read, such as a NAS that went
	// away, is tried again. A folder stands in for it: it opens, and every
	// read of it fails.
	p = filepath.Join(dir, "away.mkv")
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := openVideo(p); err == nil || errors.Is(err, errRule) || !stoppedByLimit(context.Background(), err) {
		t.Errorf("the disk failing on away.mkv: %v; want it tried again", err)
	}
}

// The app uses the real check once the Whisper address is set.
func TestAppUsesChecker(t *testing.T) {
	a, _ := testApp(t, readySettings(), t.TempDir())
	if a.check == nil {
		t.Fatal("no check")
	}
	// A candidate whose video is an MP4 is left alone by the real check.
	dir := t.TempDir()
	touch(t, filepath.Join(dir, "f.mp4"))
	writeSRT(t, filepath.Join(dir, "f.en.srt"), film(30, 60_000))
	err := a.check(context.Background(), Candidate{Language: "en", Format: "srt"}, Located{Video: filepath.Join(dir, "f.mp4"), Sub: filepath.Join(dir, "f.en.srt")})
	if !errors.Is(err, errRule) || !strings.Contains(err.Error(), "not supported yet") {
		t.Errorf("got %v", err)
	}
}

// A sync keeps going through a Whisper outage and syncs once it is back, also
// when a reverse proxy answers 404 for the stopped server.
func TestCheckWaitsForWhisper(t *testing.T) {
	for _, down := range []error{
		fmt.Errorf("%w (whisper.test:9000 answered 502)", errASRDown),
		statusError{404, "whisper: http://whisper.test:9000 answered 404: 404 page not found"},
	} {
		cues := film(33, filmMs)
		r := newRig(t, newFakeAV(cues, 1, 2500), cues)
		d := &downServer{}
		d.up.Store(true)
		r.k.queue.watchDown(d.probe, r.k.logf)
		r.k.queue.probeEvery = 20 * time.Millisecond
		r.av.onCall = func(n int) error {
			if n == 4 {
				d.up.Store(false)
				go func() { time.Sleep(150 * time.Millisecond); d.up.Store(true) }()
			}
			if !d.up.Load() {
				return down
			}
			return nil
		}
		if err := r.run(); err != nil {
			t.Fatal(err)
		}
		if f := r.syncBody(t); math.Abs(float64(f.OffsetMS)-2500) > 30 {
			t.Errorf("sent %+v", f)
		}
		if l := r.log.String(); strings.Count(l, "went away") != 1 || strings.Count(l, "is back after") != 1 {
			t.Errorf("log: %s", l)
		}
	}
}

// A sync whose upload gets a 504 while GET /asr answers ends as a timeout
// and starts the backoff, like an upload with no answer.
func TestCheckGatewayBusyBacksOff(t *testing.T) {
	cues := film(35, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 2500), cues)
	d := &downServer{}
	d.up.Store(true)
	r.k.queue.watchDown(d.probe, r.k.logf)
	r.av.onCall = func(n int) error {
		if n == 3 {
			return fmt.Errorf("%w 504 for http://whisper.test:9000: Gateway Timeout", errASRGateway)
		}
		return nil
	}
	err := r.run()
	if !errors.Is(err, errASRTimeout) || r.av.calls != 3 {
		t.Fatalf("got %v after %d uploads; want a timeout after 3", err, r.av.calls)
	}
	r.noSync(t)
	if l := r.log.String(); !strings.Contains(l, "no uploads for 5m0s") || strings.Contains(l, "went away") {
		t.Errorf("log: %s", l)
	}
}

// A server that wants an API key: the check stops at the first upload and is
// cut off, to be tried again, not read as a subtitle in another language.
func TestCheckStopsAtMissingKey(t *testing.T) {
	cues := film(35, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 2500), cues)
	r.av.onCall = func(n int) error { return fmt.Errorf("%w (http://whisper.test:9000)", errASRKey) }
	err := r.run()
	if !errors.Is(err, errCutOff) || errors.Is(err, errRule) || !stoppedByLimit(context.Background(), err) || r.av.calls != 1 {
		t.Errorf("got %v after %d uploads; want cut off after 1", err, r.av.calls)
	}
	if err == nil || !strings.Contains(err.Error(), "wants an API key") {
		t.Errorf("the reason doesn't name the key: %v", err)
	}
	r.noSync(t)
}

// Each sync upload is named by its window, for the Whisper client's log.
func TestCheckNamesUploads(t *testing.T) {
	cues := film(37, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 2500), cues)
	if err := r.run(); err != nil {
		t.Fatal(err)
	}
	n := len(media.WindowStarts(filmMs))
	if len(r.av.names) != n || r.av.names[2] != fmt.Sprintf("subtitle 700 (en, Film/Film.en.srt), window 3 of %d", n) {
		t.Errorf("names %q", r.av.names)
	}
}

// A subtitle written without spaces between words can't be matched yet: it is
// left alone before anything is uploaded, never turned down. The same text
// marked as English is still judged.
func TestCheckUnspacedLanguage(t *testing.T) {
	cues := film(35, filmMs)
	const ja = "俺はもう家に帰るよ\u3000心配しないで"
	for _, c := range []struct {
		lang, text string
		turnDown   bool
	}{{"ja", ja, false}, {"en", ja, true}, {"ja", `<font color="#ffff00">` + ja + "</font>", false},
		{"zh", "我要回家了\nI am going home now, don't worry", false}} {
		for i := range cues {
			cues[i].Text = c.text
		}
		av := newFakeAV(film(36, filmMs), 1, 0)
		r := newRig(t, av, cues)
		r.c.Language, r.ft.row.Language, r.c.Fetched, r.k.turnDown = c.lang, c.lang, true, true
		// The video is spoken in the subtitle's language, so only the
		// spaces can make a difference.
		for i := range av.tracks {
			av.tracks[i].Language = c.lang
		}
		for k, tr := range av.heard {
			tr.Language = c.lang
			av.heard[k] = tr
		}
		out := &syncOutcome{}
		err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
		if !errors.Is(err, errRule) || out.TurnedDown != c.turnDown || (av.calls > 0) != c.turnDown ||
			strings.Contains(err.Error(), "without spaces") == c.turnDown {
			t.Errorf("%s %q: turned down %t after %d uploads: %v", c.lang, c.text, out.TurnedDown, av.calls, err)
		}
	}
}

// The first or last window alone hears its lines at another shift. Where the
// fix would leave them a second or more further off than they are, a break
// beside them keeps them as they are and the rest is fixed; with a frame-rate
// change, which moves every line, nothing is sent. An end that is off already
// moves with the rest, and one window in the middle is noise as before.
func TestCheckOddEnd(t *testing.T) {
	const ntsc = 25 / (24000.0 / 1001)
	for _, c := range []struct {
		name   string
		k, b   float64 // what the other windows hear
		window int
		off    float64 // what this one hears, with no frame-rate change
		sync   bool
		breaks int
	}{
		{"the last is right now", 1, 2500, 11, 0, true, 1},
		{"the first is right now", 1, 2500, 0, 0, true, 1},
		{"the last 0.7 s off now, 1.8 s after", 1, 2500, 11, 700, true, 1},
		{"the last 0.85 s off now, 1.65 s after", 1, 2500, 11, 850, true, 1},
		{"the last 1.1 s off now, 1.4 s after", 1, 2500, 11, 1100, true, 0},
		{"the last 4.5 s off now, 2 s after", 1, 2500, 11, 4500, true, 0},
		{"one in the middle is right now", 1, 2500, 6, 0, true, 0},
		{"another frame rate, the last is right now", ntsc, -120, 11, 0, false, 0},
		{"another frame rate, the first is right now", ntsc, 1500, 0, 0, false, 0},
	} {
		cues := film(39, filmMs)
		r := newRig(t, newFakeAV(cues, c.k, c.b), cues)
		w := hearWords(cues, filmMs, 1, c.off, "en", 31)[c.window]
		r.av.heard[w.BaseMs] = w.Tr
		r.av.hearAt = din // around it no line is made out
		out := &syncOutcome{}
		err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
		if c.sync {
			if err != nil || len(r.ft.syncs) != 1 {
				t.Errorf("%s: %v, %d syncs", c.name, err, len(r.ft.syncs))
				continue
			}
			f := r.syncBody(t)
			if len(f.Breaks) != c.breaks {
				t.Errorf("%s: sent %s, want %d breaks", c.name, f, c.breaks)
			}
			// Every line a window heard moves by that window's own shift.
			for i, st := range media.WindowStarts(filmMs) {
				want := int64(c.b)
				if c.breaks == 1 && i == c.window {
					want = 0
				}
				for _, cu := range cues {
					if cu.StartMs < st || cu.StartMs >= st+media.WindowMs-int64(c.b) {
						continue
					}
					if by := fixedAt(f, cu.StartMs) - cu.StartMs; abs64(by-want) > 150 {
						t.Errorf("%s: sent %s, the line at %s in window %d moves by %+d ms, want %+d", c.name, f, srtStamp(cu.StartMs), i+1, by, want)
						break
					}
				}
			}
			continue
		}
		r.noSync(t)
		if !errors.Is(err, errRule) || !strings.Contains(err.Error(), "at an end of the subtitle, heard its lines") || out.Misfit || out.TurnedDown {
			t.Errorf("%s: %v, %+v", c.name, err, out)
		}
	}
}

// In a 30 minute episode the last two windows, or the first two, can each
// hear a shift of their own, with no room for another between them. Each is
// alone, so both are noise to the fit, but the one further in says its lines
// are right.
func TestCheckTwoOddWindowsAtAnEnd(t *testing.T) {
	const length = 30 * 60_000
	for _, c := range []struct {
		name      string
		cuts      [2]int64 // where the shift changes, video ms
		offs      [3]int64
		sync      bool
		oddWindow string
	}{
		{"the last but one is right", [2]int64{1_310_000, 1_447_000}, [3]int64{2500, 0, 20_000}, false, "window 11,"},
		{"the second is right", [2]int64{172_000, 300_000}, [3]int64{-20_000, 0, -2500}, false, "window 2,"},
		{"neither is right", [2]int64{1_310_000, 1_447_000}, [3]int64{2500, 9000, 20_000}, true, ""},
	} {
		cues := film(48, length)
		var from [2]int64 // the first line of the second part and the third
		for i, cut := range c.cuts {
			m := slices.IndexFunc(cues, func(q Cue) bool { return q.StartMs+c.offs[i] >= cut })
			sceneGap(cues, m, max(0, c.offs[i]-c.offs[i+1]))
			from[i] = cues[m].StartMs
		}
		av := cutAV(cues, func(ms int64) (float64, bool) {
			switch {
			case ms < from[0]:
				ms += c.offs[0]
			case ms < from[1]:
				ms += c.offs[1]
			default:
				ms += c.offs[2]
			}
			return float64(ms), ms < length
		}, true, 48)
		av.dur = length
		r := newRig(t, av, cues)
		err := r.run()
		if c.sync {
			if err != nil || len(r.ft.syncs) != 1 {
				t.Errorf("%s: %v, %d syncs", c.name, err, len(r.ft.syncs))
			}
			continue
		}
		r.noSync(t)
		if !errors.Is(err, errRule) || !strings.Contains(err.Error(), c.oddWindow+" at an end of the subtitle, heard its lines") {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// A part close enough to be left as it is gets no shift, so its end is
// judged by that, not by the shift heard in the part. It shows with a
// frame-rate change, which moves that part's lines all the same.
func TestOddEndUsesSentShift(t *testing.T) {
	for _, c := range []struct {
		first float64 // what the first window hears, right as it is
		odd   bool
	}{{1500, true}, {-500, false}} {
		r := FitResult{Segments: []fitSegment{
			{FirstWin: 0, LastWin: 5, raw: 640},
			{FirstWin: 6, LastWin: 11, raw: -2000, OffsetMs: -2000},
		}}
		for w := range 12 {
			at := -2000.0
			if w < 6 {
				at = 640
			}
			if w == 0 {
				at = c.first
			}
			for range fitMinAnchors {
				r.anchors = append(r.anchors, anchor{window: w, d: at})
			}
		}
		if why, odd := r.oddEnd(); odd != c.odd {
			t.Errorf("the first window at %+.0f ms: %t (%s), want %t", c.first, odd, why, c.odd)
		}
	}
}

// Lost windows leave lines nobody heard: the subtitle may be right there, so
// no fix is sent though the others agree. It is tried again. One lost
// between windows that agree says nothing new.
func TestCheckLostPart(t *testing.T) {
	for _, c := range []struct {
		name string
		lost []int
		sync bool
	}{
		{"the second half", []int{7, 8, 9, 10, 11, 12}, false},
		{"the last one", []int{12}, false},
		{"the first one", []int{1}, false},
		{"two in the middle", []int{6, 7}, false},
		{"one in the middle", []int{6}, true},
		{"two apart", []int{4, 8}, true},
	} {
		cues := film(39, filmMs)
		r := newRig(t, newFakeAV(cues, 1, 2500), cues)
		r.av.onCall = func(k int) error {
			if slices.Contains(c.lost, k) {
				return errASRFailed
			}
			return nil
		}
		err := r.run()
		if c.sync {
			if err != nil || len(r.ft.syncs) != 1 {
				t.Errorf("%s: %v, %d syncs", c.name, err, len(r.ft.syncs))
			}
			continue
		}
		r.noSync(t)
		if want := fmt.Sprintf("%d of 12 windows were lost", len(c.lost)); !errors.Is(err, errCutOff) || !stoppedByLimit(context.Background(), err) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// Bokmål and Norwegian are one language to Whisper, which answers no: a
// subtitle marked as either is synced beside a track marked as either.
func TestCheckNorwegian(t *testing.T) {
	for _, c := range [][2]string{{"nob", "nb"}, {"nob", "no"}, {"nor", "nb"}, {"und", "nb"}} {
		cues := film(39, filmMs)
		av := newFakeAV(cues, 1, 2500)
		av.tracks[0].Language = c[0]
		for k, tr := range av.heard {
			tr.Language = "no"
			av.heard[k] = tr
		}
		r := newRig(t, av, cues)
		r.c.Language, r.ft.row.Language = c[1], c[1]
		if err := r.run(); err != nil || len(r.ft.syncs) != 1 {
			t.Errorf("%s track, %s subtitle: %v, %d syncs", c[0], c[1], err, len(r.ft.syncs))
		}
	}
}

// endsEarly is a video whose audio track ends at ms, before the video does.
type endsEarly struct {
	*fakeAV
	ms int64
}

func (v endsEarly) Extract(t media.Track, start, dur, max int64, w io.Writer) (media.Window, error) {
	if start >= v.ms {
		return media.Window{BaseMs: -1}, nil
	}
	return v.fakeAV.Extract(t, start, dur, max, w)
}

// onlyWindows is a video with audio at the given starts only.
type onlyWindows struct {
	*fakeAV
	at map[int64]bool
}

func (v onlyWindows) Extract(t media.Track, start, dur, max int64, w io.Writer) (media.Window, error) {
	if !v.at[start] {
		return media.Window{BaseMs: -1}, nil
	}
	return v.fakeAV.Extract(t, start, dur, max, w)
}

// changedWindow is a video whose windows come out as change makes them.
type changedWindow struct {
	*fakeAV
	change func(w *media.Window)
}

func (v changedWindow) Extract(t media.Track, start, dur, max int64, w io.Writer) (media.Window, error) {
	win, err := v.fakeAV.Extract(t, start, dur, max, w)
	v.change(&win)
	return win, err
}

// A window that meets a damaged spot counts as heard only as far as it could
// be read, and isn't sent when that is too short.
func TestWindowAtDamage(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(w *media.Window)
		to     int64 // heard up to, 0 when it isn't sent
	}{
		"whole":                  {func(*media.Window) {}, 190_000},
		"damaged near its end":   {func(w *media.Window) { w.EndMs, w.BrokenTo = 160_000, 163_000 }, 160_000},
		"damaged near its start": {func(w *media.Window) { w.EndMs, w.BrokenTo = 110_000, 113_000 }, 0},
		"damaged all through":    {func(w *media.Window) { *w = media.Window{BaseMs: 100_000, EndMs: 100_000, BrokenTo: 200_000} }, 0},
		"damaged at its start":   {func(w *media.Window) { w.BaseMs = 120_000 }, 190_000},
	} {
		cues := film(39, filmMs)
		r := newRig(t, newFakeAV(cues, 1, 0), cues)
		w := r.k.window(context.Background(), "x", changedWindow{r.av, tc.change}, engTrack(), 100_000, 90_000, "en")
		if tc.to == 0 {
			if !errors.Is(w.Err, media.ErrCorrupt) || r.av.calls != 0 {
				t.Errorf("%s: %v after %d uploads", name, w.Err, r.av.calls)
			}
			continue
		}
		if w.Err != nil || w.endMs(90_000) != tc.to {
			t.Errorf("%s: heard to %d, %v; want %d", name, w.endMs(90_000), w.Err, tc.to)
		}
	}
}

// A window without an answer leaves lines nobody heard, whatever the reason:
// here the subtitle is 2.5 s off up to a cut and right after it, and those
// after the cut fail. Nothing is sent, and it is tried again only when one of
// them was lost to something that may pass.
func TestCheckUnheardPart(t *testing.T) {
	refused := statusError{413, "whisper: http://whisper.test answered 413: too large"}
	damaged := fmt.Errorf("%w: bad element id at 53268", media.ErrCorrupt)
	starts := media.WindowStarts(filmMs)
	for _, c := range []struct {
		name  string
		from  int // the first window that fails
		err   func(k int) error
		again bool
	}{
		{"a damaged part of the file", 7, func(int) error { return damaged }, false},
		{"uploads the server refuses", 7, func(int) error { return refused }, false},
		{"an answer that can't be read, the last one", 12, func(int) error { return fmt.Errorf("%w: the answer is not the expected JSON", ErrASR) }, false},
		{"an error nobody thought of", 7, func(int) error { return errors.New("new") }, false},
		{"refused, and one lost to the connection", 7, func(k int) error {
			if k == 9 {
				return errASRLost
			}
			return refused
		}, true},
	} {
		cues := film(39, filmMs)
		cut := starts[c.from-1] - 1000
		av, seed := newFakeAV(cues, 1, 0), lcg(31)
		for _, st := range starts {
			av.heard[st] = hearWindow(cues, st, func(ms int64) (float64, bool) {
				if ms < cut {
					ms += 2500
				}
				return float64(ms), true
			}, "en", &seed, true).Tr
		}
		r := newRig(t, av, cues)
		r.av.onCall = func(k int) error {
			if k >= c.from {
				return c.err(k)
			}
			return nil
		}
		err := r.run()
		r.noSync(t)
		want := fmt.Sprintf("%d of 12 windows couldn't be heard", 13-c.from)
		if c.again {
			want = "1 of 12 windows were lost"
		}
		if err == nil || stoppedByLimit(context.Background(), err) != c.again || errors.Is(err, errRule) == c.again || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}

	// The audio track ends before the video: nothing is said there, and the
	// fix the others agree on is sent.
	cues := film(39, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 2500), cues)
	r.k.open = func(string) (video, io.Closer, error) { return endsEarly{r.av, starts[9]}, io.NopCloser(nil), nil }
	if err := r.run(); err != nil || len(r.ft.syncs) != 1 || r.av.calls != 9 {
		t.Errorf("no audio in the last 3: %v, %d syncs, %d uploads", err, len(r.ft.syncs), r.av.calls)
	}
}

// Windows lost to the connection, then a refusal for too few windows: cut
// off, for a retry, not left alone. Without lost windows, or with a refusal
// they could not have caused, it is left alone.
func TestCheckLostWindowsCutOff(t *testing.T) {
	lostErr := fmt.Errorf("%w: upload to http://whisper.test:9000 failed: read: connection reset by peer", errASRLost)
	n := len(media.WindowStarts(filmMs))
	for _, c := range []struct {
		name   string
		lose   int // the first windows lost
		french bool
		cutOff bool
	}{
		{"8 lost: too few agreeing", 8, false, true},
		{"10 lost: too few in the language", 10, false, true},
		{"none lost, French audio", 0, true, false},
		{"2 lost, French audio: they could not have made up 4", 2, true, false},
	} {
		cues := film(39, filmMs)
		av := newFakeAV(cues, 1, 2500)
		if c.french {
			for k, tr := range av.heard {
				tr.Language = "fr"
				av.heard[k] = tr
			}
		}
		r := newRig(t, av, cues)
		lose := c.lose
		r.av.onCall = func(k int) error {
			if k <= lose {
				return lostErr
			}
			return nil
		}
		err := r.run()
		if got := errors.Is(err, errCutOff); got != c.cutOff || errors.Is(err, errRule) == c.cutOff {
			t.Errorf("%s: %v", c.name, err)
		}
		if c.cutOff && !strings.Contains(err.Error(), fmt.Sprintf("%d of %d windows were lost", lose, n)) {
			t.Errorf("%s: %v", c.name, err)
		}
		r.noSync(t)
	}
	// A cut-off check is retried by the app; a left-alone one is not.
	if !stoppedByLimit(context.Background(), fmt.Errorf("%w: 8 of 12 windows lost", errCutOff)) || stoppedByLimit(context.Background(), fmt.Errorf("%w: x", errRule)) {
		t.Error("stoppedByLimit")
	}
}

// el is one EBML element with an 8-byte size.
func el(id uint32, payload []byte) []byte {
	var b []byte
	for s := 24; s >= 0; s -= 8 {
		if c := byte(id >> s); c != 0 || len(b) > 0 {
			b = append(b, c)
		}
	}
	b = binary.BigEndian.AppendUint64(b, uint64(len(payload))|1<<56)
	return append(b, payload...)
}

// cuelessMKV is an MKV of durMs without cues: one AC-3 track in English, a
// small block every 32 ms, in clusters of 5 s.
func cuelessMKV(durMs int64) []byte {
	info := append(el(0x2AD7B1, []byte{0x0F, 0x42, 0x40}), el(0x4489, binary.BigEndian.AppendUint64(nil, math.Float64bits(float64(durMs))))...)
	track := append(append(el(0xD7, []byte{1}), el(0x83, []byte{2})...), append(el(0x86, []byte("A_AC3")), el(0x22B59C, []byte("eng"))...)...)
	seg := append(el(0x1549A966, info), el(0x1654AE6B, el(0xAE, track))...)
	for at := int64(0); at < durMs; at += 5000 {
		c := el(0xE7, binary.BigEndian.AppendUint32(nil, uint32(at)))
		for ms := int64(0); ms < 5000; ms += 32 {
			c = append(c, el(0xA3, []byte{0x81, byte(ms >> 8), byte(ms), 0x80, 1, 2, 3, 4})...)
		}
		seg = append(seg, el(0x1F43B675, c)...)
	}
	return append(el(0x1A45DFA3, el(0x4282, []byte("matroska"))), el(0x18538067, seg)...)
}

type countReads struct {
	r     io.ReaderAt
	n     int
	after func(n int)
}

func (c *countReads) ReadAt(b []byte, off int64) (int, error) {
	c.n++
	c.after(c.n)
	return c.r.ReadAt(b, off)
}

// A stopped or timed-out check stops reading the video. Without cues the
// clusters are walked from the first, which on a film of tens of GB on a NAS
// takes minutes, and HolyArrs kills a plugin 5 s after asking it to stop.
func TestReadingStopsWhenCancelled(t *testing.T) {
	b := cuelessMKV(filmMs)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const stopAt = 2000
	r := &countReads{r: bytes.NewReader(b), after: func(n int) {
		if n == stopAt {
			cancel()
		}
	}}
	m, err := media.OpenMKV(r, int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	cues := film(39, filmMs)
	rig := newRig(t, newFakeAV(cues, 1, 2500), cues)
	rig.k.open = func(string) (video, io.Closer, error) { return mkvVideo{m}, io.NopCloser(nil), nil }
	rig.k.check(ctx, rig.c, rig.loc)
	if late := r.n - stopAt; r.n < stopAt || late > 1000 {
		t.Errorf("%d more reads after the check was cancelled at read %d", late, stopAt)
	}
}
