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

func TestLabeler(t *testing.T) {
	ctx := context.Background()
	ft := &fakeTitle{row: siteRow(), kind: "show", version: "Main",
		episodes: []EpisodeInfo{{ID: 77, Season: 1, Episode: 4, Name: "Undertow"}}}
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	var logged []string
	l := newLabeler(ft.server(t), func() time.Time { return now }, func(f string, a ...any) { logged = append(logged, f) })
	// An episode's file: the show, the episode, and no "Main" for the only
	// Version. A file the title doesn't have: the show alone.
	if got := l.label(ctx, 7, 70, "", ""); got != "Film · S01E04 · Undertow" {
		t.Errorf("episode: %q", got)
	}
	if got := l.label(ctx, 7, 0, "", ""); got != "Film" {
		t.Errorf("no file: %q", got)
	}
	// A row from before 2.1, with no file id: its file name's SxxEyy finds
	// the episode; one the show doesn't have keeps the show's name.
	if got := l.label(ctx, 7, 0, "Film (2023) - S01E04 - Undertow [WEBRip-1080p]-GRP.en.hi.srt", ""); got != "Film · S01E04 · Undertow" {
		t.Errorf("by SxxEyy: %q", got)
	}
	if got := l.label(ctx, 7, 0, "Film.s1e4.mkv", ""); got != "Film · S01E04 · Undertow" {
		t.Errorf("by s1e4: %q", got)
	}
	// Two Versions of the episode: an old row finds its own video by its
	// file name, Version and all; one matching neither has the SxxEyy only.
	ft.version, ft.extra = "Main", []FileView{{FileID: 71, ItemID: 77, VersionLabel: "4K", RelativePath: "Film/Film - S01E04 - 2160p.mkv"}}
	now = now.Add(labelTTL)
	for f, want := range map[string]string{
		"Film.en.srt":                     "Film · S01E04 · Undertow · Main",
		"Film - S01E04 - 2160p.en.hi.srt": "Film · S01E04 · Undertow · 4K",
		"Film - S01E04 - 2160p.mkv":       "Film · S01E04 · Undertow · 4K",
		"Other - S01E04 - x.srt":          "Film · S01E04 · Undertow",
		"Filmx.en.srt":                    "Film",
	} {
		if got := l.label(ctx, 7, 0, f, ""); got != want {
			t.Errorf("%s: %q, want %q", f, got, want)
		}
	}
	// The same file name in two folders names neither; SxxEyy decides.
	ft.extra = []FileView{{FileID: 72, ItemID: 76, RelativePath: "Other/Film.mkv"}}
	now = now.Add(labelTTL)
	if got := l.label(ctx, 7, 0, "Film.en.srt", ""); got != "Film" {
		t.Errorf("same name twice: %q", got)
	}
	// An ambiguous longer name doesn't fall back to a shorter one it starts
	// with: "Film.x.en.srt" is Film.x's, not Film's.
	ft.extra = []FileView{{FileID: 72, ItemID: 76, RelativePath: "A/Film.x.mkv"}, {FileID: 73, ItemID: 76, RelativePath: "B/Film.x.mkv"}}
	now = now.Add(labelTTL)
	if got := l.label(ctx, 7, 0, "Film.x.en.srt", ""); got != "Film" {
		t.Errorf("ambiguous longer name: %q", got)
	}
	if got := l.label(ctx, 7, 0, "Film.en.srt", ""); got != "Film · S01E04 · Undertow · Main" {
		t.Errorf("shorter name still: %q", got)
	}
	ft.version, ft.extra = "", nil
	// Numbers two episodes share name neither.
	ft.episodes = append(ft.episodes, EpisodeInfo{ID: 78, Season: 1, Episode: 5, Name: "Leeway"}, EpisodeInfo{ID: 79, Season: 1, Episode: 5, Name: "Extra"})
	now = now.Add(labelTTL)
	if got := l.label(ctx, 7, 0, "Film - S01E05 - Leeway.srt", ""); got != "Film" {
		t.Errorf("shared numbers: %q", got)
	}
	ft.episodes = ft.episodes[:1]
	now = now.Add(labelTTL)
	for _, f := range []string{"Film - S02E01 - Other.srt", "Movie.S01E045x.srt", "Prefix1S01E04.srt"} {
		if got := l.label(ctx, 7, 0, f, ""); got != "Film" {
			t.Errorf("%s: %q", f, got)
		}
	}
	// Kept a while: HolyArrs isn't asked again.
	gets := ft.gets.Load()
	ft.kind = "movie"
	if got := l.label(ctx, 7, 70, "", ""); got != "Film · S01E04 · Undertow" || ft.gets.Load() != gets {
		t.Errorf("kept: %q, %d reads", got, ft.gets.Load()-gets)
	}
	// Read again later: a movie is named by its title.
	now = now.Add(labelTTL)
	if got := l.label(ctx, 7, 70, "", ""); got != "Film" {
		t.Errorf("movie: %q", got)
	}
	// HolyArrs failing: no label, and asked again after a minute.
	ft.kind = "fail"
	now = now.Add(labelTTL)
	if got := l.label(ctx, 7, 70, "", ""); got != "" || len(logged) == 0 || !strings.Contains(logged[len(logged)-1], "reading its name") {
		t.Errorf("failed: %q, %v", got, logged)
	}
	ft.kind = "movie"
	now = now.Add(labelFailTTL)
	if got := l.label(ctx, 7, 70, "", ""); got != "Film" {
		t.Errorf("after the failure: %q", got)
	}
	// The files not read: the title's name, read again after a minute.
	ft.kind, ft.filesFail = "show", true
	now = now.Add(labelTTL)
	if got := l.label(ctx, 7, 70, "", ""); got != "Film" {
		t.Errorf("no files: %q", got)
	}
	ft.filesFail = false
	now = now.Add(labelFailTTL)
	if got := l.label(ctx, 7, 70, "", ""); got != "Film · S01E04 · Undertow" {
		t.Errorf("files again: %q", got)
	}
	if got := (*labeler)(nil).label(ctx, 7, 70, "", ""); got != "" {
		t.Errorf("nil: %q", got)
	}
}

// The cut comes from the file's name, and stands once.
func TestLabelCut(t *testing.T) {
	for _, c := range []struct{ kind, version, video, want string }{
		{"movie", "", "Film (1994) {tmdb-1} {edition-Director's Cut} [Bluray-1080p]-GRP.mkv", "Film · Director's Cut"},
		{"movie", "", "Film (1994) {edition-10th Anniversary Edition} [Bluray-1080p]-GRP.mkv", "Film · 10th Anniversary Edition"},
		{"movie", "", "Film (1994) - Directors Cut [Bluray-1080p]-GRP.mkv", "Film · Director's Cut"},
		{"movie", "", "Film (1994) [Unrated][Bluray-1080p]-GRP.mkv", "Film · Unrated"},
		{"movie", "", "Uncut (1994) [Bluray-1080p]-GRP.mkv", "Film"},
		{"movie", "", "Uncut.mkv", "Film"},
		{"movie", "", "Film (1994) - Extendedly [Bluray-1080p]-GRP.mkv", "Film"},
		{"movie", "Directors Cut", "Film (1994) {edition-Director's Cut}.mkv", "Film · Directors Cut"},
		{"movie", "4K", "Film (1994) - Extended [Remux-2160p].mkv", "Film · 4K · Extended"},
		{"movie", "Extended", "Film (1994) {edition-Extended Edition}.mkv", "Film · Extended Edition"},
		{"movie", "4K", "Film (1994) {edition-4K Extended}.mkv", "Film · 4K Extended"},
		{"show", "", "Film (2023) - S01E04 - The Final Cut [WEBDL-1080p]-GRP.mkv", "Film · S01E04 · The Final Cut"},
		{"show", "", "Film (2023) - S01E04 - The Final Cut {edition-Final Cut} [WEBDL-1080p]-GRP.mkv", "Film · S01E04 · The Final Cut · Final Cut"},
		{"show", "", "Film (2023) - S01E05 - Uncut {edition-Extended} [WEBDL-1080p]-GRP.mkv", "Film · Extended"},
	} {
		ft := &fakeTitle{row: siteRow(), kind: c.kind, version: c.version, video: "Film/" + c.video}
		if c.kind == "show" && strings.Contains(c.video, "S01E04") {
			ft.episodes = []EpisodeInfo{{ID: 77, Season: 1, Episode: 4, Name: "The Final Cut"}}
		}
		if c.version != "" {
			ft.extra = []FileView{{FileID: 71, VersionID: 2, VersionLabel: "Other", RelativePath: "Film/Other.mkv"}}
		}
		l := newLabeler(ft.server(t), time.Now, t.Logf)
		if got := l.label(context.Background(), 7, 70, "", ""); got != c.want {
			t.Errorf("%s: %q, want %q", c.video, got, c.want)
		}
	}
}

// HD, 4K and another cut in HD: the title page and the labels tell all three
// apart.
func TestLabelThreeCopies(t *testing.T) {
	hd, uhd, cut := "Film/Film (1994) [Bluray-1080p].en.srt", "Film/Film (1994) [Remux-2160p].en.srt", "Film/Film (1994) {edition-Director's Cut} [Bluray-1080p].en.srt"
	sub := func(id int64, p string) []SubRow {
		return []SubRow{{ID: id, Language: "en", Place: "beside", State: "present", RelativePath: &p}}
	}
	video := func(p string) string { return strings.TrimSuffix(p, ".en.srt") + ".mkv" }
	row := siteRow()
	row.RelativePath = &hd
	a, ft, _ := oneRig(t, row)
	ft.kind, ft.version, ft.video = "movie", "Main", video(hd)
	ft.extra = []FileView{
		{FileID: 71, VersionID: 2, VersionLabel: "4K", RelativePath: video(uhd), Subtitles: sub(711, uhd)},
		{FileID: 72, VersionID: 3, VersionLabel: "Second", RelativePath: video(cut), Subtitles: sub(721, cut)}}
	var got []string
	for _, x := range a.menuList(context.Background(), 7).Rows {
		got = append(got, x.Label)
	}
	if s := strings.Join(got, ", "); s != "4K, Main, Second · Director's Cut" {
		t.Errorf("the title page: %s", s)
	}
	l := newLabeler(ft.server(t), time.Now, t.Logf)
	for f, want := range map[string]string{hd: "Film · Main", uhd: "Film · 4K", cut: "Film · Second · Director's Cut"} {
		if got := l.label(context.Background(), 7, 0, filepath.Base(f), ""); got != want {
			t.Errorf("%s: %q, want %q", f, got, want)
		}
	}
}

func TestVersionCount(t *testing.T) {
	if n := versionCount([]FileView{{VersionLabel: "Main"}, {VersionLabel: "Main"}}); n != 1 {
		t.Errorf("one: %d", n)
	}
	if n := versionCount([]FileView{{VersionLabel: "Main"}, {VersionLabel: "4K"}}); n != 2 {
		t.Errorf("two: %d", n)
	}
}

// The status page's recent syncs and a report are named by the labeler.
func TestStatusAndReportLabels(t *testing.T) {
	ctx := context.Background()
	a, ft, _ := oneRig(t, siteRow())
	a.queue.probe = nil
	ft.kind, ft.episodes = "show", []EpisodeInfo{{ID: 77, Season: 1, Episode: 4, Name: "Undertow"}}
	a.status.addSync(syncEntry{At: 1, TitleID: 7, FileID: 70, SubtitleID: 700, Language: "en", File: "Film.en.srt", Outcome: "left alone"})
	d := a.statusData().(statusData)
	if len(d.Syncs) != 1 || d.Syncs[0].Label != "Film · S01E04 · Undertow" {
		t.Errorf("syncs: %+v", d.Syncs)
	}
	a.reports.put(&syncReport{SubtitleID: 700, TitleID: 7, FileID: 70, Language: "en", File: "Film.en.srt", Outcome: "left alone"})
	f := a.pages.ask(ctx, "report-700.js")
	if f.Status != 200 || !strings.Contains(string(f.Body), `"label":"Film · S01E04 · Undertow"`) {
		t.Errorf("report: %d %s", f.Status, f.Body)
	}
	// A transcription is named once its written report knows the title.
	a.status.addMake(makeEntry{At: 2, File: "Film.mkv", FileID: 70, Language: "en", Outcome: "written"})
	if d := a.statusData().(statusData); len(d.Makes) != 1 || d.Makes[0].Label != "" {
		t.Errorf("unsaved make: %+v", d.Makes)
	}
	a.reports.putWrite(&writeReport{FileID: 70, TitleID: 7, Language: "en", File: "Film.mkv"})
	if d := a.statusData().(statusData); len(d.Makes) != 1 || d.Makes[0].Label != "Film · S01E04 · Undertow" {
		t.Errorf("saved make: %+v", d.Makes)
	}
	if f := a.pages.ask(ctx, "report-write-70-en.js"); !strings.Contains(string(f.Body), `"label":"Film · S01E04 · Undertow"`) {
		t.Errorf("written report: %s", f.Body)
	}
	// Only served: the saved report has no label.
	if r, ok := a.reports.get(700); !ok || r.Label != "" {
		t.Errorf("saved: %+v", r)
	}
}

// With sync off and writing on, a saved subtitle's event still reaches
// noteWritten, so a written report learns its ids; with sync on, the sync
// job does that and there is no queue.
func TestWrittenNotedWithSyncOff(t *testing.T) {
	set := readySettings()
	set.Sync, set.Transcribe = false, true
	a, log := testApp(t, set, t.TempDir())
	if a.written == nil {
		t.Fatal("no queue with sync off")
	}
	a.handleLine([]byte(movieLine))
	if w := a.st.Written; len(w) != 1 || w[0].TitleID != 42 || w[0].FileID != 311 || w[0].Path != "Tin Harbor (2016)/Tin Harbor (2016).en.srt" {
		t.Errorf("queued %+v; log:\n%s", w, log.String())
	}
	select {
	case <-a.written:
	default:
		t.Error("noteWritten not woken")
	}
	if len(a.st.Pending) != 0 {
		t.Errorf("a sync job was queued: %+v", a.st.Pending)
	}
	// With sync on, one waiting from before is still noted; with none
	// waiting there is nothing to run.
	set.Sync = true
	if b, _ := testApp(t, set, a.dataDir); b.written == nil || len(b.st.Written) != 1 {
		t.Errorf("sync on: noted %v, waiting %+v", b.written != nil, b.st.Written)
	}
	if b, _ := testApp(t, set, t.TempDir()); b.written != nil {
		t.Error("a queue with sync on")
	}
}

// noteWritten, with sync off, only reads HolyArrs and subtitle text: it
// records the written subtitle's ids and compares it with a person's
// subtitle, and never calls the Whisper server or opens the video.
func TestNoteWrittenNoServer(t *testing.T) {
	var whisperHits atomic.Int32
	whisper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		whisperHits.Add(1)
		http.Error(w, "no", http.StatusServiceUnavailable)
	}))
	t.Cleanup(whisper.Close)
	str := func(s string) *string { return &s }
	made := madeTranscribed
	files := []FileView{{FileID: 311, RelativePath: "Tin Harbor (2016)/Tin Harbor (2016).mkv", Subtitles: []SubRow{
		{ID: 3, Language: "nl", Place: "beside", State: "present", RelativePath: str("Tin Harbor (2016)/Tin Harbor (2016).nl.srt")},
		{ID: 4, Language: "fr", Place: "beside", State: "present", RelativePath: str("Tin Harbor (2016)/Tin Harbor (2016).fr.srt"), Made: &made},
	}}}
	ha := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/titles/42/subtitles" {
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
	lib := t.TempDir()
	if err := os.MkdirAll(filepath.Join(lib, "Tin Harbor (2016)"), 0o755); err != nil {
		t.Fatal(err)
	}
	// An empty video: locating checks it is there, and anything that read
	// its audio would fail on it.
	touch(t, filepath.Join(lib, "Tin Harbor (2016)/Tin Harbor (2016).mkv"))
	for src, rel := range map[string]string{"ref_written.srt": "Tin Harbor (2016).fr.srt", "ref_reference.srt": "Tin Harbor (2016).nl.srt"} {
		b, err := os.ReadFile(filepath.Join("testdata", src))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(lib, "Tin Harbor (2016)", rel), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	set := readySettings()
	set.ASRURL, set.Sync, set.Transcribe = whisper.URL, false, true
	log := &syncBuf{}
	a, err := newApp(t.TempDir(), set, h, []Folder{{"movies", lib}}, log)
	if err != nil {
		t.Fatal(err)
	}
	a.reports.putWrite(&writeReport{FileID: 311, Language: "fr", Lines: 8})
	before := whisperHits.Load()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	a.mu.Lock()
	a.st.addWritten(Job{EventID: 1, TitleID: 42, FileID: 311, Path: "Tin Harbor (2016)/Tin Harbor (2016).fr.srt", Kind: "movie"})
	a.mu.Unlock()
	go func() { defer close(done); a.noteWritten(ctx) }()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("log:\n%s", log.String())
		}
	})
	waitFor(t, "the written report's ids and reference", func() bool {
		r, ok := a.reports.getWrite(311, "fr")
		return ok && r.TitleID == 42 && r.SubtitleID == 4 && r.Ref != nil
	})
	cancel()
	<-done
	if n := whisperHits.Load() - before; n != 0 {
		t.Errorf("the Whisper server was called %d times", n)
	}
	if !strings.Contains(log.String(), "written report compared with Tin Harbor (2016).nl.srt") {
		t.Errorf("no reference check in the log:\n%s", log.String())
	}
}
