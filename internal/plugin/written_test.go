package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// writtenApp is an app with sync off and writing on, whose HolyArrs answers
// title 42's subtitles with code (200: Tin Harbor's written French subtitle,
// saved then, if given).
func writtenApp(t *testing.T, dataDir string, code *atomic.Int32, saved ...time.Time) (*app, *syncBuf) {
	t.Helper()
	whisper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusServiceUnavailable)
	}))
	t.Cleanup(whisper.Close)
	str := func(s string) *string { return &s }
	made := madeTranscribed
	files := []FileView{{FileID: 311, RelativePath: "Tin Harbor (2016)/Tin Harbor (2016).mkv", Subtitles: []SubRow{
		{ID: 4, Language: "fr", Place: "beside", State: "present", RelativePath: str("Tin Harbor (2016)/Tin Harbor (2016).fr.srt"), Made: &made},
	}}}
	if len(saved) > 0 {
		files[0].Subtitles[0].SavedAt = &saved[0]
	}
	ha := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/titles/42/subtitles" {
			if c := int(code.Load()); c != http.StatusOK {
				http.Error(w, `{"error":"busy"}`, c)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"files": files})
			return
		}
		http.Error(w, `{"error":"no such route"}`, http.StatusNotFound)
	}))
	t.Cleanup(ha.Close)
	h, err := newHolyArrs(ha.URL, "tok")
	if err != nil {
		t.Fatal(err)
	}
	set := readySettings()
	set.ASRURL, set.Sync, set.Transcribe = whisper.URL, false, true
	log := &syncBuf{}
	a, err := newApp(dataDir, set, h, []Folder{{"movies", t.TempDir()}}, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("log:\n%s", log.String())
		}
	})
	return a, log
}

const movieFrLine = `{"event":"library.subtitle","id":5121,"payload":{"event_kind":"subtitle_saved","movie":{"id":42},"data":{"file_id":311,"language":"fr","path":"Tin Harbor (2016)/Tin Harbor (2016).fr.srt","score":85}}}` + "\n"

// runNote runs noteWritten until stop is called.
func runNote(a *app) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); a.noteWritten(ctx) }()
	return func() { cancel(); <-done }
}

func (a *app) writtenNow() []Job {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]Job(nil), a.st.Written...)
}

// An event that comes after a newer one is saved at once too: a crash would
// lose it, as its id counts as handled at the next start.
func TestWrittenLateEventSaved(t *testing.T) {
	dir := t.TempDir()
	a, _ := writtenApp(t, dir, &atomic.Int32{})
	a.handleLine([]byte(movieFrLine))
	a.handleLine([]byte(movieLine))
	if st, err := loadState(dir); err != nil || len(st.Written) != 2 || st.Highest != 5121 {
		t.Errorf("%v, saved %+v; want both events waiting", err, st)
	}
}

// An event still waiting at a stop is in state.json and is noted after the
// next start, even though its event id is already handled.
func TestWrittenSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	var code atomic.Int32
	code.Store(http.StatusOK)
	a, _ := writtenApp(t, dir, &code)
	a.reports.putWrite(&writeReport{FileID: 311, Language: "fr", Lines: 8})
	a.handleLine([]byte(movieFrLine)) // noteWritten isn't running: the plugin stops here
	st, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Written) != 1 || st.Highest != 5121 {
		t.Fatalf("saved state: highest %d, written %+v", st.Highest, st.Written)
	}

	b, _ := writtenApp(t, dir, &code)
	b.handleLine([]byte(movieFrLine)) // HolyArrs sending it again changes nothing
	if w := b.writtenNow(); len(w) != 1 {
		t.Fatalf("after the start: %+v", w)
	}
	stop := runNote(b)
	defer stop()
	waitFor(t, "the written report's ids", func() bool {
		r, ok := b.reports.getWrite(311, "fr")
		return ok && r.TitleID == 42 && r.SubtitleID == 4
	})
	waitFor(t, "the queue to empty", func() bool { return len(b.writtenNow()) == 0 })
	stop()
	if st, _ := loadState(dir); len(st.Written) != 0 {
		t.Errorf("still saved: %+v", st.Written)
	}
}

// A check of the whole title can take the place of a written subtitle's own
// event, when the queue is full. It notes the ids too.
func TestWrittenNotedByTitleCheck(t *testing.T) {
	var code atomic.Int32
	code.Store(http.StatusOK)
	a, log := writtenApp(t, t.TempDir(), &code)
	a.check = func(context.Context, Candidate, Located) error { return nil }
	a.reports.putWrite(&writeReport{FileID: 311, Language: "fr", Lines: 8})
	a.runJob(context.Background(), Job{TitleID: 42, Manual: true})
	if r, ok := a.reports.getWrite(311, "fr"); !ok || r.TitleID != 42 || r.SubtitleID != 4 {
		t.Errorf("report %+v\n%s", r, log)
	}
}

// The file as a check of the whole title finds it is the one this plugin wrote
// only when it has the time of HolyArrs's save: a person may have repaired it
// since, also the same day, and writing it again would throw that away. The
// subtitle's own event comes when HolyArrs saves the file, but it may have waited
// behind other checks for as long.
func TestWrittenRepairedBeforeTitleCheck(t *testing.T) {
	event := Job{EventID: 5121, TitleID: 42, FileID: 311, Path: "Tin Harbor (2016)/Tin Harbor (2016).fr.srt"}
	for _, c := range []struct {
		name  string
		saved time.Duration // HolyArrs's save, after the subtitle was written; 0: it gives none
		file  time.Duration // the file's time, after that
		job   Job
		ours  bool
	}{
		{"as saved", 3 * time.Hour, -2 * time.Second, Job{TitleID: 42, Manual: true}, true},
		{"as saved days later", 5 * 24 * time.Hour, -2 * time.Second, Job{TitleID: 42, Manual: true}, true},
		{"repaired the same day", 3 * time.Hour, time.Hour, Job{TitleID: 42, Manual: true}, false},
		{"repaired days later", 3 * time.Hour, 5 * 24 * time.Hour, Job{TitleID: 42, Manual: true}, false},
		{"an older one copied over it", 3 * time.Hour, -5 * time.Hour, Job{TitleID: 42, Manual: true}, false},
		{"no time of the save", 0, 0, Job{TitleID: 42, Manual: true}, false},
		{"its own event", 3 * time.Hour, -2 * time.Second, event, true},
		{"its own event, repaired while that waited", 3 * time.Hour, time.Hour, event, false},
		{"its own event at once, the clocks apart", 6 * 24 * time.Hour, -5 * time.Hour, event, true},
		{"its own event, no time of the save", 0, 0, event, true},
	} {
		var code atomic.Int32
		code.Store(http.StatusOK)
		now := time.Now()
		wrote := now.Add(-6 * 24 * time.Hour)
		var saved []time.Time
		if c.saved != 0 {
			saved = append(saved, wrote.Add(c.saved))
		}
		a, _ := writtenApp(t, t.TempDir(), &code, saved...)
		a.check = func(context.Context, Candidate, Located) error { return nil }
		lib := a.folders[0].Path
		video, rel := "Tin Harbor (2016)/Tin Harbor (2016).mkv", event.Path
		touch(t, filepath.Join(lib, video))
		writeSRT(t, filepath.Join(lib, rel), film(3, filmMs))
		row, at := SubRow{ID: 4, RelativePath: &rel}, wrote.Add(c.saved+c.file)
		if len(saved) > 0 {
			row.SavedAt = &saved[0]
		}
		if err := os.Chtimes(filepath.Join(lib, rel), at, at); err != nil {
			t.Fatal(err)
		}
		a.reports.now = func() time.Time { return wrote }
		a.reports.putWrite(&writeReport{FileID: 311, Language: "fr", Lines: 8})
		a.reports.now = func() time.Time { return now }
		a.runJob(context.Background(), c.job)
		r, _ := a.reports.getWrite(311, "fr")
		if r.SubtitleID != 4 {
			t.Fatalf("%s: report %+v", c.name, r)
		}
		err := a.asChecked(*writeEntryOf("w311-fr.json", r), nil, video, &row)
		if (err == nil) != c.ours {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// A failed HolyArrs read keeps the event, to be tried again after a wait;
// a 404 too, since HolyArrs also answers it when its own read failed. It is
// dropped after writtenTries failed reads.
func TestWrittenReadFails(t *testing.T) {
	var code atomic.Int32
	code.Store(http.StatusServiceUnavailable)
	a, log := writtenApp(t, t.TempDir(), &code)
	a.reports.putWrite(&writeReport{FileID: 311, Language: "fr", Lines: 8})
	stop := runNote(a)
	defer stop()
	start := time.Now().UnixMilli()
	a.handleLine([]byte(movieFrLine))
	waitFor(t, "a retry", func() bool { w := a.writtenNow(); return len(w) == 1 && w[0].Tries == 1 })
	w := a.writtenNow()[0]
	if d := w.NotBefore - start; d < writtenWait.Milliseconds() || d > writtenWait.Milliseconds()+5000 {
		t.Errorf("tried again in %d ms", d)
	}
	if !strings.Contains(log.String(), "trying again in 30s") {
		t.Errorf("log:\n%s", log.String())
	}

	// Due again, and HolyArrs answers: noted.
	code.Store(http.StatusOK)
	a.mu.Lock()
	a.st.Written[0].NotBefore = 0
	a.mu.Unlock()
	a.written <- struct{}{}
	waitFor(t, "the queue to empty", func() bool { return len(a.writtenNow()) == 0 })
	if r, _ := a.reports.getWrite(311, "fr"); r.SubtitleID != 4 {
		t.Errorf("report %+v", r)
	}

	code.Store(http.StatusNotFound)
	a.handleLine([]byte(strings.Replace(movieFrLine, `"id":5121`, `"id":5122`, 1)))
	waitFor(t, "a retry after a 404", func() bool { w := a.writtenNow(); return len(w) == 1 && w[0].Tries == 1 })

	// The last allowed failure drops it.
	code.Store(http.StatusServiceUnavailable)
	a.mu.Lock()
	a.st.addWritten(Job{EventID: 5123, TitleID: 42, Kind: "movie", FileID: 311, Path: "Tin Harbor (2016)/Tin Harbor (2016).fr.srt", Tries: writtenTries - 1})
	a.mu.Unlock()
	a.written <- struct{}{}
	waitFor(t, "the last drop", func() bool { return len(a.writtenNow()) == 0 })
	if l := log.String(); !strings.Contains(l, "dropped after 8 tries") || strings.Contains(l, "retry ") {
		t.Errorf("log:\n%s", l)
	}
}

func TestStateWrittenQueue(t *testing.T) {
	var s State
	for i := range writtenQueue {
		if d := s.addWritten(Job{EventID: int64(i + 1), FileID: int64(i + 1), Path: "a.srt"}); d != nil {
			t.Fatalf("dropped %+v at %d", d, i)
		}
	}
	// A later event for a waiting subtitle takes its place, at the end.
	if d := s.addWritten(Job{EventID: 100, FileID: 1, Path: "a.srt"}); d != nil || len(s.Written) != writtenQueue || s.Written[writtenQueue-1].EventID != 100 {
		t.Fatalf("dropped %+v, queue %d", d, len(s.Written))
	}
	// Past the cap the oldest goes.
	if d := s.addWritten(Job{EventID: 101, FileID: 999, Path: "a.srt"}); d == nil || d.FileID != 2 {
		t.Errorf("dropped %+v", d)
	}

	s = State{Written: []Job{{FileID: 1, NotBefore: 5000}, {FileID: 2, NotBefore: 3000}}}
	if _, ok, wait := s.nextWritten(1000); ok || wait != 2*time.Second {
		t.Errorf("ok %v wait %s", ok, wait)
	}
	if j, ok, _ := s.nextWritten(4000); !ok || j.FileID != 2 {
		t.Errorf("next %+v %v", j, ok)
	}
	if _, ok, _ := s.nextWritten(3000 - writtenMaxWait.Milliseconds() - 1); !ok {
		t.Error("the clock was put back: still waiting")
	}
	// A later event that took the place of one being read stays, whether
	// that read worked or not.
	old, later := Job{EventID: 1, FileID: 3, Path: "a.srt"}, Job{EventID: 2, FileID: 3, Path: "a.srt"}
	for _, retry := range []*Job{nil, {EventID: 1, FileID: 3, Path: "a.srt", Tries: 1}} {
		q := State{Written: []Job{old}}
		q.addWritten(later)
		if q.doneWritten(old, retry); len(q.Written) != 1 || q.Written[0] != later {
			t.Errorf("the later event: %+v", q.Written)
		}
	}
	// A retry replaces it in place; a finished one goes.
	r := s.Written[1]
	r.Tries = 1
	s.doneWritten(s.Written[1], &r)
	if s.Written[1].Tries != 1 {
		t.Errorf("retry %+v", s.Written)
	}
	s.doneWritten(s.Written[0], nil)
	if len(s.Written) != 1 || s.Written[0].FileID != 2 {
		t.Errorf("left %+v", s.Written)
	}
}
