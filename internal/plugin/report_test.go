package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestFixedAt(t *testing.T) {
	cases := []struct {
		fix  SyncFix
		ms   int64
		want int64
	}{
		{SyncFix{}, 60_000, 60_000},
		{SyncFix{OffsetMS: 2500}, 60_000, 62_500},
		{SyncFix{OffsetMS: -1200}, 60_000, 58_800},
		// The frame rate first, then the shift, as HolyArrs applies them.
		{SyncFix{FromFPS: 25, ToFPS: 23.976, OffsetMS: 100}, 6_000_000, 6_256_356},
		// A break goes by the line's own time.
		{SyncFix{OffsetMS: -1000, Breaks: []SyncBreak{{FromMS: 600_000, OffsetMS: 3500}, {FromMS: 1_200_000, OffsetMS: 1500}}}, 599_999, 598_999},
		{SyncFix{OffsetMS: -1000, Breaks: []SyncBreak{{FromMS: 600_000, OffsetMS: 3500}, {FromMS: 1_200_000, OffsetMS: 1500}}}, 600_000, 603_500},
		{SyncFix{OffsetMS: -1000, Breaks: []SyncBreak{{FromMS: 600_000, OffsetMS: 3500}, {FromMS: 1_200_000, OffsetMS: 1500}}}, 1_300_000, 1_301_500},
	}
	for _, c := range cases {
		if got := fixedAt(c.fix, c.ms); got != c.want {
			t.Errorf("%+v at %d: %d, want %d", c.fix, c.ms, got, c.want)
		}
	}
}

// A subtitle 2.5 s early, synced by +2.5 s, reads close to 0 in every
// window and line; the same subtitle with no fix reads 2.5 s early
// everywhere, and its lines are listed, furthest first.
func TestBuildReportShift(t *testing.T) {
	cues := film(31, filmMs)
	wins := hearWords(cues, filmMs, 1, 2500, "en", 31)
	c := Candidate{SubtitleID: 700, TitleID: 7, FileID: 70, Language: "en", SubRel: "Film/Film.en.srt"}
	r := fitSubtitle(cues, "en", wins)
	if !r.Sync {
		t.Fatalf("fit %s", r)
	}
	fix := SyncFix{OffsetMS: r.OffsetMs}
	rep := buildReport(c, cues, wins, filmMs, &r, &fix, nil)
	if rep.Timing != "words" || rep.Fix == nil || rep.File != "Film.en.srt" || rep.DurationMs != filmMs || len(rep.Windows) != len(wins) {
		t.Fatalf("report %+v", rep)
	}
	for i, w := range rep.Windows {
		if w.State != "measured" || abs64(w.ErrMs) > 60 || !w.Agrees || w.Anchors == 0 {
			t.Errorf("window %d: %+v", i, w)
		}
	}
	if rep.LinesMeasured < 100 || float64(rep.LinesIn300) < 0.95*float64(rep.LinesMeasured) || rep.LinesIn1000 != rep.LinesMeasured {
		t.Errorf("lines: %d measured, %d in 0.3 s, %d in 1 s", rep.LinesMeasured, rep.LinesIn300, rep.LinesIn1000)
	}
	if rep.Confidence == nil || rep.Confidence.Inliers != r.Inliers || rep.Confidence.NeedInliers != fitMinInliers || rep.Confidence.NeedFitAfter != fitMinFitShare {
		t.Errorf("confidence %+v", rep.Confidence)
	}
	if want := int64(len(wins)) * 90_000; rep.HeardMs != want {
		t.Errorf("heard %d ms, want %d", rep.HeardMs, want)
	}

	raw := buildReport(c, cues, wins, filmMs, &r, nil, nil)
	for i, w := range raw.Windows {
		if abs64(w.ErrMs-2500) > 60 {
			t.Errorf("unfixed window %d: %+v", i, w)
		}
	}
	if raw.LinesIn300 != 0 || len(raw.Lines) != reportLinesMax || raw.Fix != nil {
		t.Fatalf("unfixed: %d in 0.3 s, %d listed", raw.LinesIn300, len(raw.Lines))
	}
	for i := 1; i < len(raw.Lines); i++ {
		a, b := raw.Lines[i-1], raw.Lines[i]
		if abs64(a.ErrMs) < abs64(b.ErrMs) || abs64(a.ErrMs) == abs64(b.ErrMs) && a.AtMs > b.AtMs {
			t.Fatalf("lines not furthest first: %+v then %+v", a, b)
		}
	}
	if l := raw.Lines[0]; l.ErrMs < 2000 || l.Text == "" {
		t.Errorf("first line %+v: a 2.5 s early line starts before the speech (positive)", l)
	}
}

// With phrase timings, windows are measured but lines aren't.
func TestBuildReportPhrases(t *testing.T) {
	cues := film(32, filmMs)
	wins := hear(cues, filmMs, 1, 0, "en", 32)
	rep := buildReport(Candidate{SubtitleID: 1, Language: "en"}, cues, wins, filmMs, nil, nil, nil)
	if rep.Timing != "phrases" || rep.LinesMeasured != 0 || len(rep.Lines) != 0 {
		t.Errorf("phrases: timing %s, %d lines measured", rep.Timing, rep.LinesMeasured)
	}
	n := 0
	for _, w := range rep.Windows {
		if w.State == "measured" {
			n++
		}
	}
	if n < 10 {
		t.Errorf("%d windows measured", n)
	}
}

// Lost windows, windows in another language and windows that matched no
// line each say so, and only windows heard in the language count as heard.
func TestBuildReportWindowStates(t *testing.T) {
	cues := film(33, filmMs)
	wins := hearWords(cues, filmMs, 1, 0, "en", 33)
	wins[0].Err = errors.New("lost")
	wins[1].Tr.Language = "fr"
	wins[2].Tr.Probability = 0.5
	wins[3].Tr.Segments = []Segment{{Start: 1, End: 3, Text: "nothing like any line at all here"}}
	rep := buildReport(Candidate{SubtitleID: 1, Language: "en"}, cues, wins, filmMs, nil, nil, nil)
	got := []string{rep.Windows[0].State, rep.Windows[1].State, rep.Windows[2].State, rep.Windows[3].State, rep.Windows[4].State}
	if fmt.Sprint(got) != "[lost language language no match measured]" {
		t.Errorf("states %v", got)
	}
	if want := int64(len(wins)-3) * 90_000; rep.HeardMs != want {
		t.Errorf("heard %d ms, want %d", rep.HeardMs, want)
	}
}

// A subtitle whose language isn't in the audio is checked by the voice: each
// window with one counts as heard, nothing is measured, and no timings are
// named, not even for a scene in the subtitle's language. Any other report is
// saved without the mark, as older versions did.
func TestBuildReportByVoice(t *testing.T) {
	cues := film(33, filmMs)
	wins := hearWords(cues, filmMs, 1, 2500, "ja", 33)
	wins[0].Err = errors.New("lost")
	wins[1].Tr.Segments = nil
	wins[2].Tr.Segments = []Segment{{Start: 1, End: 3, Text: "hardly a word"}}
	wins[3].Tr.Language = "en"
	c := Candidate{SubtitleID: 1, Language: "en"}
	rep := buildReport(c, cues, wins, filmMs, nil, &SyncFix{OffsetMS: 2500}, &integrity{byVoice: true, OtherVersion: "why"})
	for i, w := range rep.Windows {
		want := map[int]string{0: "lost", 1: "no voice", 2: "no voice"}[i]
		if want == "" {
			want = "voice"
		}
		if w.State != want || w.Anchors != 0 {
			t.Errorf("window %d: %+v, want %s", i, w, want)
		}
	}
	if want := int64(len(wins)-3) * 90_000; rep.HeardMs != want || rep.LinesMeasured != 0 || len(rep.Lines) != 0 {
		t.Errorf("heard %d ms, want %d; %d lines measured", rep.HeardMs, want, rep.LinesMeasured)
	}
	saved := func(rep *syncReport) string {
		b, err := json.Marshal(rep)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if s := saved(rep); !strings.Contains(s, `"by_voice":true`) || strings.Contains(s, `"timing"`) {
		t.Errorf("saved as %s", s)
	}
	if s := saved(buildReport(c, cues, wins, filmMs, nil, nil, &integrity{})); strings.Contains(s, "by_voice") || !strings.Contains(s, `"timing":"words"`) || !strings.Contains(s, `"state":"language"`) {
		t.Errorf("one checked by its words is saved as %s", s)
	}
}

func TestHeardSpanOverlap(t *testing.T) {
	ws := []reportWindow{{StartMs: 0, EndMs: 90_000, State: "measured"}, {StartMs: 60_000, EndMs: 150_000, State: "no match"},
		{StartMs: 100_000, EndMs: 120_000, State: "measured"}, {StartMs: 300_000, EndMs: 390_000, State: "lost"}, {StartMs: 400_000, EndMs: 490_000, State: "measured"}}
	if got := heardSpan(ws); got != 240_000 {
		t.Errorf("heard %d, want 240000", got)
	}
}

func TestExcerpt(t *testing.T) {
	if got := excerpt("[MUSIC]  Hello\nthere,   you "); got != "Hello there, you" {
		t.Errorf("%q", got)
	}
	long := strings.Repeat("é", 100)
	if got := excerpt(long); len([]rune(got)) != reportExcerpt || !strings.HasSuffix(got, "…") {
		t.Errorf("%d runes: %q", len([]rune(got)), got)
	}
}

// A report replaces the subtitle's earlier one, reads back, and only the
// newest reportsKeep stay.
func TestReportStore(t *testing.T) {
	dir := t.TempDir()
	s := newReportStore(dir, t.Logf)
	at := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { return at }
	s.put(&syncReport{SubtitleID: 7, Outcome: "synced", Windows: []reportWindow{{State: "measured", ErrMs: 20}}})
	s.put(&syncReport{SubtitleID: 7, Outcome: "left alone"})
	got, ok := s.get(7)
	if !ok || got.Outcome != "left alone" || got.At != at.Unix() {
		t.Fatalf("got %+v %v", got, ok)
	}
	if _, ok := s.get(8); ok {
		t.Error("a report for a subtitle never checked")
	}
	s.put(nil)
	s.put(&syncReport{})
	if ents, _ := os.ReadDir(s.dir); len(ents) != 1 {
		t.Errorf("%d files after an empty put", len(ents))
	}
	// reportsKeep + 5 reports, saved a second apart: the oldest 5 go.
	for i := range reportsKeep + 5 {
		p := filepath.Join(s.dir, strconv.Itoa(1000+i)+".json")
		if err := os.WriteFile(p, []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
		mt := at.Add(time.Duration(i) * time.Second)
		os.Chtimes(p, mt, mt)
	}
	os.Chtimes(filepath.Join(s.dir, "7.json"), at.Add(-time.Hour), at.Add(-time.Hour))
	s.prune()
	ents, _ := os.ReadDir(s.dir)
	if len(ents) != reportsKeep {
		t.Fatalf("%d kept, want %d", len(ents), reportsKeep)
	}
	for _, gone := range []string{"7.json", "1000.json", "1004.json"} {
		if _, err := os.Stat(filepath.Join(s.dir, gone)); err == nil {
			t.Errorf("%s kept", gone)
		}
	}
}

// When a check's report can't be saved, the subtitle's earlier one goes: the
// status page would show it as the new check's. In a folder that's read only its
// file stays, but no link leads there. Another subtitle's report isn't touched,
// nor the index file: where that can't be saved either it would be removed, and
// with it which subtitles are gone and the names of written ones.
func TestReportNotSaved(t *testing.T) {
	for _, readOnly := range []bool{false, true} {
		if readOnly && os.Geteuid() == 0 {
			t.Skip("root writes to a folder that's read only")
		}
		dir := t.TempDir()
		s := newReportStore(dir, t.Logf)
		s.put(&syncReport{SubtitleID: 7, Outcome: "synced"})
		s.put(&syncReport{SubtitleID: 8, TitleID: 9, Outcome: "synced"})
		s.loadIndex().Keys = map[string]string{"w5-en.json": "a name"}
		s.noteGone(9, nil)
		index := func() string {
			b, err := os.ReadFile(filepath.Join(dir, reportIndexName))
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
		before := index()
		next := &syncReport{SubtitleID: 7, Outcome: "left alone"}
		if readOnly {
			if err := os.Chmod(s.dir, 0o500); err != nil {
				t.Fatal(err)
			}
			defer os.Chmod(s.dir, 0o700)
		} else {
			next.Fit = &reportFit{Match: math.NaN()} // no JSON holds it, so it isn't saved
		}
		s.put(next)
		if s.has(7) || !s.has(8) {
			t.Errorf("read only %v: the page links 7 %v, 8 %v", readOnly, s.has(7), s.has(8))
		}
		if _, ok := s.get(7); ok != readOnly {
			t.Errorf("read only %v: the earlier report is there: %v", readOnly, ok)
		}
		if index() != before {
			t.Errorf("read only %v: the index file was saved: %s", readOnly, index())
		}
		if err := os.Chmod(s.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		again := newReportStore(dir, t.Logf) // a restart
		if e, _ := again.entry("8.json"); again.has(7) != readOnly || !e.Gone || again.loadIndex().Keys["w5-en.json"] != "a name" {
			t.Errorf("read only %v, after a restart: %s", readOnly, index())
		}
		s.put(&syncReport{SubtitleID: 7, Outcome: "left alone"})
		if rep, ok := s.get(7); !ok || rep.Outcome != "left alone" || !s.has(7) {
			t.Errorf("read only %v, saved again: %+v %v", readOnly, rep, ok)
		}
	}
}

// Many checks push out no report of a written subtitle, nor the other way round.
func TestReportGroups(t *testing.T) {
	s := newReportStore(t.TempDir(), t.Logf)
	old := time.Now().Add(-time.Hour)
	file := func(name string, at time.Time) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(s.dir, name), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		os.Chtimes(filepath.Join(s.dir, name), at, at)
		s.index.Entries[name] = &indexEntry{Key: name}
	}
	there := func(when, want string) {
		t.Helper()
		var got []string
		for _, n := range []string{"1.json", "w70-en.json", "3.json"} {
			if _, err := os.Stat(filepath.Join(s.dir, n)); err == nil {
				got = append(got, n)
			}
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s: %v", when, got)
		}
	}
	s.put(&syncReport{SubtitleID: 1, Kind: "site"})
	os.Chtimes(filepath.Join(s.dir, "1.json"), old, old)
	file("w70-en.json", old.Add(-time.Hour))
	for i := range reportsKeep - 1 {
		file(strconv.Itoa(10_000+i)+".json", time.Now())
	}
	s.mu.Lock()
	gone := s.prune()
	s.mu.Unlock()
	if len(gone) != 0 {
		t.Errorf("at the limit: %v gone", gone)
	}
	s.put(&syncReport{SubtitleID: 3, Kind: "site"})
	there("checks over the limit", "w70-en.json 3.json")
	for i := range reportsKeep {
		file(fmt.Sprintf("w%d-en.json", 1000+i), time.Now())
	}
	s.put(&syncReport{SubtitleID: 3, Kind: "site"})
	there("written ones too", "3.json")
	if n := len(s.index.Entries); n != 2*reportsKeep {
		t.Errorf("%d in the index", n)
	}
}

// Every outcome of a check that heard its windows carries a report: a
// sync with its fix, and a misfit with the integrity check's numbers.
func TestCheckReports(t *testing.T) {
	cues := film(21, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 2500), cues)
	out := &syncOutcome{}
	if err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc); err != nil {
		t.Fatal(err)
	}
	rep := out.Report
	if rep == nil || rep.Fix == nil || abs64(rep.Fix.OffsetMS-2500) > 30 || len(rep.Windows) != 12 || rep.DurationMs != filmMs || rep.Fit == nil || len(rep.Fit.Flags) != 0 {
		t.Fatalf("sync report %+v", rep)
	}
	r = newRig(t, newFakeAV(cues, 1, 2500), halfway(cues))
	out = &syncOutcome{}
	err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
	if !errors.Is(err, errRule) || out.Report == nil || out.Report.Fix != nil || out.Report.Fit == nil || fmt.Sprint(out.Report.Fit.Flags) != "[ends early]" {
		t.Fatalf("misfit: %v, report %+v", err, out.Report)
	}
}

// runJob saves the check's report with the status entry's outcome and
// clipped, scrubbed note; a check that ended before it heard anything
// drops the subtitle's older report.
func TestRunJobSavesReport(t *testing.T) {
	a, _ := testApp(t, readySettings(), t.TempDir())
	long := strings.Repeat("why ", 200) + "http://whisper.test:9000"
	a.check = func(ctx context.Context, c Candidate, loc Located) error {
		outcomeOf(ctx).Report = &syncReport{SubtitleID: c.SubtitleID, Windows: []reportWindow{{State: "measured"}}}
		return fmt.Errorf("%w: %s", errRule, long)
	}
	j := Job{TitleID: 42, FileID: 311, Path: "Tin Harbor (2016)/Tin Harbor (2016).en.srt", Kind: "movie"}
	a.runJob(context.Background(), j)
	rep, ok := a.reports.get(9001)
	if !ok || rep.TitleID != 42 || rep.Outcome != "left alone" || len(rep.Windows) != 1 {
		t.Fatalf("saved %+v %v", rep, ok)
	}
	if len([]rune(rep.Note)) > statusNoteMax || strings.Contains(rep.Note, "whisper.test") {
		t.Errorf("note %d runes, scrubbed? %q", len([]rune(rep.Note)), rep.Note)
	}
	if fi, err := os.Stat(a.reports.dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("reports folder %v %v", fi.Mode().Perm(), err)
	}
	a.check = func(ctx context.Context, c Candidate, loc Located) error {
		return fmt.Errorf("%w: no audio track", errRule)
	}
	a.runJob(context.Background(), j)
	if _, ok := a.reports.get(9001); ok {
		t.Error("an older report kept after a check that heard nothing")
	}
}

// A row links to its report only while one is kept: a check that ended
// before it heard anything has none, and older ones are removed.
func TestStatusReportLinks(t *testing.T) {
	a, _ := testApp(t, readySettings(), t.TempDir())
	a.queue.probe = nil
	for _, id := range []int64{700, 701, 0} {
		a.status.addSync(syncEntry{At: 1, TitleID: 42, SubtitleID: id, Language: "en", File: "Film.en.srt", Outcome: "failed"})
	}
	a.reports.put(&syncReport{SubtitleID: 700, TitleID: 42, Language: "en", File: "Film.en.srt"})
	links := func() string {
		s := []int64{}
		for _, x := range a.statusData().(statusData).Syncs {
			s = append(s, x.SubtitleID)
		}
		return fmt.Sprint(s)
	}
	if got := links(); got != "[0 0 700]" {
		t.Errorf("rows link to %s, want only 700's", got)
	}
	a.reports.remove(700)
	if got := links(); got != "[0 0 0]" {
		t.Errorf("with the report gone: %s", got)
	}
}

// A refused frame-rate change isn't used to match lines: with no fix, a
// subtitle made for 25 fps is measured as it is, drifting along the video.
func TestBuildReportNoFixNoScale(t *testing.T) {
	cues := film(34, filmMs)
	ntsc := 24000.0 / 1001
	sub := moved(cues, func(_ int, ms int64) int64 { return int64(math.Round(float64(ms) * ntsc / 25)) })
	wins := hearWords(cues, filmMs, 1, 0, "en", 34)
	r := fitSubtitle(sub, "en", wins)
	if r.k == 1 || r.k == 0 {
		t.Fatalf("fit found no frame rate: %s", r)
	}
	rep := buildReport(Candidate{SubtitleID: 1, Language: "en"}, sub, wins, filmMs, &r, nil, nil)
	var first, last *reportWindow
	for i := range rep.Windows {
		if rep.Windows[i].State == "measured" {
			if first == nil {
				first = &rep.Windows[i]
			}
			last = &rep.Windows[i]
		}
	}
	if first == nil || last == first || last.ErrMs < first.ErrMs+60_000 {
		t.Errorf("unfixed 25 fps subtitle: first window %+v, last %+v; want the error to grow by minutes", first, last)
	}
}

// report-<id>.js answers with that subtitle's report (or null), and
// report-title-<id>.js with a title's newest; only plain ids are asked.
func TestPageReports(t *testing.T) {
	dir := t.TempDir()
	s := newReportStore(dir, t.Logf)
	at := time.Unix(1_800_000_000, 0)
	for i, r := range []syncReport{{SubtitleID: 52, TitleID: 7, Outcome: "synced", Lines: []reportLine{{Text: `</script><b>"x"</b>`}}},
		{SubtitleID: 53, TitleID: 7, Outcome: "left alone"}, {SubtitleID: 60, TitleID: 8}} {
		s.now = func() time.Time { return at.Add(time.Duration(i) * time.Minute) }
		r := r
		s.put(&r)
	}
	p := newPageServer(nil, func() any { return statusData{} }, t.Logf)
	p.reports = s
	f := p.ask(context.Background(), "report-52.js")
	body := string(f.Body)
	if f.Status != 200 || f.Type != typeJS || !strings.HasPrefix(body, "whisperReport({") || strings.ContainsAny(body, "<>") || !strings.Contains(body, `"subtitle_id":52`) {
		t.Fatalf("report-52.js: %d %q", f.Status, body)
	}
	if f := p.ask(context.Background(), "report-99.js"); f.Status != 200 || string(f.Body) != "whisperReport(null, 99);\n" {
		t.Errorf("no report: %d %q", f.Status, f.Body)
	}
	f = p.ask(context.Background(), "report-title-7.js")
	i52, i53 := strings.Index(string(f.Body), `"subtitle_id":52`), strings.Index(string(f.Body), `"subtitle_id":53`)
	if body := string(f.Body); f.Status != 200 || !strings.HasPrefix(body, "whisperTitleReports([{") || i52 < 0 || i53 < 0 || i53 > i52 || strings.Contains(body, `"subtitle_id":60`) {
		t.Errorf("report-title-7.js: newest first, only title 7: %q", body)
	}
	if f := p.ask(context.Background(), "report-title-9.js"); string(f.Body) != "whisperTitleReports([]);\n" {
		t.Errorf("title with none: %q", f.Body)
	}
	for _, bad := range []string{"report-0.js", "report-052.js", "report-5a.js", "report-.js", "report-1234567890123.js", "report-52.js.js", "x/report-52.js", "report-title-07.js", "report-title-.js"} {
		if f := p.ask(context.Background(), bad); f.Status != http.StatusNotFound {
			t.Errorf("%q answered %d", bad, f.Status)
		}
	}
	if f := p.ask(context.Background(), reportJS); f.Status != 200 || f.Type != typeJS || !bytes.Equal(f.Body, reportScript) {
		t.Errorf("report.js: %d", f.Status)
	}
	// Without a store, a report ask is still a script, with nothing in it.
	p.reports = nil
	if f := p.ask(context.Background(), "report-52.js"); string(f.Body) != "whisperReport(null, 52);\n" {
		t.Errorf("no store: %q", f.Body)
	}
}

// report.js writes text only with textContent and fetches nothing; the pages
// load report files only from plain numbers.
func TestReportScriptsSafe(t *testing.T) {
	for name, src := range map[string]string{"report.js": string(reportScript), "status.js": string(statusScript), "check.js": string(checkScript)} {
		for _, risky := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "fetch(", "XMLHttpRequest", "location.href ="} {
			if strings.Contains(src, risky) {
				t.Errorf("%s uses %s", name, risky)
			}
		}
	}
	if !strings.Contains(string(statusScript), "Number.isSafeInteger(x.subtitle_id) && x.subtitle_id > 0") || !strings.Contains(string(statusScript), "loadReport('report/' + id, 'report-' + id + '.js', b)") ||
		!strings.Contains(string(statusScript), "s.setAttribute('src', file);") || strings.Count(string(statusScript), "loadReport(") != 3 {
		t.Error("status.js must load report-<id>.js from a checked number only")
	}
	if !strings.Contains(string(checkScript), "rs.setAttribute('src', 'report-title-' + id + '.js');") {
		t.Error("check.js must load report-title-<id>.js from the checked id")
	}
	// The pages load report.js; the inline page for older HolyArrs, which can
	// load no files, doesn't.
	if !bytes.Contains(statusPage, []byte(`<script src="report.js"></script>`)) || !bytes.Contains(checkPage, []byte(`<script src="report.js"></script>`)) || bytes.Contains(statusInlinePage, []byte("report.js")) {
		t.Error("report.js is loaded by the status and check pages only")
	}
}

// A frame-rate fix needs more agreeing windows, and the report says so; a
// check that never got to a fit has no confidence numbers at all.
func TestBuildReportNeeds(t *testing.T) {
	cues := film(35, filmMs)
	wins := hearWords(cues, filmMs, 1, 0, "en", 35)
	r := FitResult{LangWindows: 12, Usable: 12, Inliers: 12, FromFPS: 25, ToFPS: 23.976, k: 25 / 23.976}
	if rep := buildReport(Candidate{SubtitleID: 1, Language: "en"}, cues, wins, filmMs, &r, &SyncFix{FromFPS: 25, ToFPS: 23.976}, nil); rep.Confidence == nil || rep.Confidence.NeedInliers != fitMinInliersFPS {
		t.Errorf("frame rate: %+v", rep.Confidence)
	}
	if rep := buildReport(Candidate{SubtitleID: 1, Language: "en"}, cues, wins, filmMs, nil, nil, nil); rep.Confidence != nil {
		t.Errorf("no fit: %+v", rep.Confidence)
	}
}

// A title's page reads that title's reports only, not all that are kept.
func TestReportsForTitleReadsNoOthers(t *testing.T) {
	s := newReportStore(t.TempDir(), t.Logf)
	s.put(&syncReport{SubtitleID: 1, TitleID: 7})
	s.put(&syncReport{SubtitleID: 2, TitleID: 8})
	// Were the other title's file read, it would show up here.
	if err := os.WriteFile(filepath.Join(s.dir, "2.json"), []byte(`{"subtitle_id":2,"title_id":7}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.forTitle(7, 10); len(got) != 1 || got[0].SubtitleID != 1 {
		t.Errorf("read %d reports, want the title's own one", len(got))
	}
}

// Reports saved in the same second come out newest first on a title page.
func TestReportsForTitleSameSecond(t *testing.T) {
	s := newReportStore(t.TempDir(), t.Logf)
	at := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { return at }
	s.put(&syncReport{SubtitleID: 90, TitleID: 7})
	s.put(&syncReport{SubtitleID: 10, TitleID: 7})
	p90, p10 := filepath.Join(s.dir, "90.json"), filepath.Join(s.dir, "10.json")
	os.Chtimes(p90, at, at)
	os.Chtimes(p10, at, at.Add(500*time.Millisecond))
	got := s.forTitle(7, 10)
	if len(got) != 2 || got[0].SubtitleID != 10 {
		ids := []int64{}
		for _, r := range got {
			ids = append(ids, r.SubtitleID)
		}
		t.Errorf("order %v; want [10 90] (10 saved later)", ids)
	}
}
