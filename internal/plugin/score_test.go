package plugin

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"whisper-subtitles/internal/media"
)

func TestTimingPoints(t *testing.T) {
	for _, c := range []struct{ ms, want float64 }{
		{0, 0}, {150, 0}, {-150, 0}, {300, 10}, {650, 25}, {1000, 40}, {-1500, 50}, {2000, 60}, {30000, 60},
	} {
		if got := timingPoints(c.ms); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("timingPoints(%v) = %v, want %v", c.ms, got, c.want)
		}
	}
}

// With word timings a window up to fitPreRollMs early counts as only
// fitMinShiftWordsMs off, as the sync leaves those alone; with phrase
// timings the first scorePhraseNoiseMs off count for nothing.
func TestWindowOff(t *testing.T) {
	for _, c := range []struct {
		ms    int64
		words bool
		want  float64
	}{
		{200, true, 200}, {500, true, 300}, {650, true, 300}, {800, true, 450}, {-500, true, -500},
		{200, false, 0}, {-700, false, 400}, {1300, false, 1000},
	} {
		if got := windowOff(c.ms, c.words); got != c.want {
			t.Errorf("windowOff(%d, %v) = %v, want %v", c.ms, c.words, got, c.want)
		}
	}
}

// scoreRep is a report with one measured window per error, all agreeing
// unless far from the first.
func scoreRep(timing string, errs ...int64) *syncReport {
	rep := &syncReport{Timing: timing, Confidence: &reportSure{LangWindows: len(errs)}}
	for i, e := range errs {
		rep.Windows = append(rep.Windows, reportWindow{StartMs: int64(i) * 300_000, EndMs: int64(i)*300_000 + 120_000,
			State: "measured", ErrMs: e, Agrees: abs64(e-errs[0]) <= fitInlierTolMs})
	}
	return rep
}

func repeat(n int, e int64) []int64 {
	out := make([]int64, n)
	for i := range out {
		out[i] = e
	}
	return out
}

func TestScoreSync(t *testing.T) {
	lines := func(rep *syncReport, measured, in1000 int) *syncReport {
		rep.LinesMeasured, rep.LinesIn1000 = measured, in1000
		return rep
	}
	half := append(repeat(6, 0), repeat(6, 3500)...)
	for _, c := range []struct {
		name  string
		rep   *syncReport
		score int
		sure  string
		why   string
	}{
		{"in sync", lines(scoreRep("words", repeat(12, 0)...), 400, 400), 100, "high", ""},
		{"left 2.5 s late", lines(scoreRep("words", repeat(12, -2500)...), 400, 0), 20, "high", "about 2.5 s late"},
		{"0.5 s early, as people time them", lines(scoreRep("words", repeat(12, 500)...), 400, 400), 90, "high", "still 0.5 s off at 0:00"},
		{"1 s early with phrases", scoreRep("phrases", repeat(12, 1000)...), 73, "high", "about 1.0 s early"},
		// Half the video 3.5 s off: half the timing points, 20 for the
		// lines, 10 for the windows that disagree; the reason names the
		// furthest window, not one shift.
		{"a part off", lines(scoreRep("words", half...), 400, 200), 40, "high", "still 3.5 s off at 30:00"},
		{"few windows matched", lines(scoreRep("words", repeat(5, 0)...), 100, 100), 100, "medium", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := scoreSync(c.rep)
			if s.Score != c.score || s.Sure != c.sure || s.Why != c.why || s.Version != scoreVersion {
				t.Errorf("got %d %s %q (%+v), want %d %s %q", s.Score, s.Sure, s.Why, s.Parts, c.score, c.sure, c.why)
			}
		})
	}
	// The 5 windows still count as 8 heard in the language: sure.
	rep := scoreRep("words", repeat(5, 0)...)
	rep.Confidence.LangWindows = 8
	if s := scoreSync(rep); s.Sure != "medium" {
		t.Errorf("5 matched of 8 heard: sure %s, want medium (6 must match)", s.Sure)
	}
	rep = scoreRep("words", repeat(6, 0)...)
	rep.Confidence.LangWindows = 8
	if s := scoreSync(rep); s.Sure != "high" {
		t.Errorf("6 matched of 8 heard: sure %s, want high", s.Sure)
	}
}

func TestScoreSyncParts(t *testing.T) {
	rep := scoreRep("words", repeat(12, 0)...)
	rep.Unconfirmed = 14 // at most scoreBreaksMax
	rep.Fit = &reportFit{Judged: true, Flags: []string{integEndsEarly}, Uncovered: 4, Tail: 2}
	s := scoreSync(rep)
	// 10 for the break, 40 for ending early, 10 for 2 stretches before the end.
	if s.Score != 40 || s.Why != "ends early" {
		t.Errorf("got %d %q (%+v), want 40, ends early", s.Score, s.Why, s.Parts)
	}
	rep.Fit = &reportFit{Judged: true, Flags: []string{integNoMatch, integSparseTxt}, Speech: 9}
	if s := scoreSync(rep); s.Score != 0 || s.Sure != "high" || s.Why != "doesn't match the speech" {
		t.Errorf("no match: got %d %s %q", s.Score, s.Sure, s.Why)
	}
	rep.Fit.Speech = 5
	if s := scoreSync(rep); s.Score != 0 || s.Sure != "medium" {
		t.Errorf("no match on 5 speech windows: got %d %s", s.Score, s.Sure)
	}
	// In sync but for a part: listed for a refresh, not to be turned down,
	// and never lower than the rest already makes it.
	if scorePartOffMost >= refreshBelow || scorePartOffMost < refreshActBelow {
		t.Errorf("a subtitle with a part off scores up to %d", scorePartOffMost)
	}
	rep.Fit, rep.PartOff = nil, true
	if s := scoreSync(rep); s.Score != scorePartOffMost || s.Why != "only part of it is in sync" {
		t.Errorf("a part off: got %d %q (%+v)", s.Score, s.Why, s.Parts)
	}
	rep.Fit = &reportFit{Judged: true, Flags: []string{integEndsEarly}}
	if s := scoreSync(rep); s.Score != 50 || s.Why != "ends early" {
		t.Errorf("a part off, ending early: got %d %q (%+v), want 50", s.Score, s.Why, s.Parts)
	}
	rep.PartOff = false
	// Not judged: the flags don't count.
	rep.Fit = &reportFit{Judged: false, Flags: []string{integEndsEarly}}
	rep.Unconfirmed = 1
	if s := scoreSync(rep); s.Score != 99 || s.Why != "1 line unsure at a break" {
		t.Errorf("unjudged: got %d %q %+v", s.Score, s.Why, s.Parts)
	}
}

func TestScoreSyncNone(t *testing.T) {
	for name, rep := range map[string]*syncReport{
		"3 windows":  scoreRep("words", 0, 0, 0),
		"forced":     {Timing: "words", Forced: true, Windows: scoreRep("words", repeat(12, -2500)...).Windows},
		"no windows": {Timing: "words"},
		// Another episode, which shares the opening song.
		"2 of 5 matched": {Timing: "words", Windows: append(scoreRep("words", 0, 0).Windows, reportWindow{State: "no match"},
			reportWindow{State: "no match"}, reportWindow{State: "no match"})},
		"none matched": {Timing: "words", Windows: []reportWindow{{State: "no match"}, {State: "no match"}, {State: "no match"},
			{State: "no match"}, {State: "language"}}},
	} {
		if s := scoreSync(rep); s.Sure != "none" || s.Why == "" {
			t.Errorf("%s: got %+v, want no score", name, s)
		}
	}
}

func TestScoreWrite(t *testing.T) {
	rep := &writeReport{DurationMs: 3_600_000, Chunks: make([]writeChunk, 40),
		Counts: map[string]int{"lowercase": 2, "run-on": 20, "stretched": 0},
		Ref:    &writeRef{Dropouts: []int64{0, 30_000, 60_000}}}
	s := scoreWrite(rep)
	// 4 for the streams, 15 (at most) for 20 lines run together, 6 for 3 dropouts.
	if s.Score != 75 || s.Sure != "high" || s.Why != "20 lines run together" {
		t.Errorf("got %d %s %q %+v", s.Score, s.Sure, s.Why, s.Parts)
	}
	// A 10-minute video counts as half an hour.
	rep = &writeReport{DurationMs: 600_000, Chunks: make([]writeChunk, 7), Counts: map[string]int{"lowercase": 1}}
	if s := scoreWrite(rep); s.Score != 96 || s.Why != "1 stream with no capital or punctuation" {
		t.Errorf("short video: got %d %q", s.Score, s.Why)
	}
	rep.Chunks = rep.Chunks[:3]
	if s := scoreWrite(rep); s.Sure != "none" {
		t.Errorf("3 chunks: got %+v, want no score", s)
	}
}

// The index keeps each report's score; the refresh list is the newest
// report of each subtitle scoring under refreshBelow and sure enough,
// lowest first.
// A Japanese subtitle 2.1.0 said doesn't match the speech (score 0, sure) is
// scored again from its saved report: no score, so the refresh list can't
// turn it down. An English one keeps its score.
func TestOldUnspacedScores(t *testing.T) {
	dir := t.TempDir()
	s := newReportStore(dir, t.Logf)
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	save := func(name string, v any) {
		b, err := json.Marshal(v)
		if err == nil {
			err = os.WriteFile(name, b, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	old := reportIndex{Version: 1, Schema: indexSchema, Entries: map[string]*indexEntry{}}
	for i, lang := range []string{"ja", "zh-TW", "en"} {
		rep := &syncReport{SubtitleID: int64(i + 1), TitleID: 7, FileID: int64(i + 1), File: "Film.srt", Language: lang, Kind: "site", Timing: "words",
			Fit:   &reportFit{Judged: true, Flags: []string{integNoMatch}, Speech: 12},
			Score: &fitScore{Sure: "high", Why: integNoMatch, Version: 1}}
		name := fmt.Sprintf("%d.json", i+1)
		save(filepath.Join(s.dir, name), rep)
		old.Entries[name] = syncEntryOf(name, rep)
	}
	save(filepath.Join(dir, reportIndexName), old)
	list, _ := s.refreshList(refreshMax)
	if len(list) != 0 { // nor the English one: it may follow the original (rescore)
		t.Errorf("listed: %+v", list)
	}
	// Judged since, in the wrong script for its language: scored as any other.
	rep, _ := s.get(1)
	s.put(rep)
	if list, _ := s.refreshList(refreshMax); len(list) != 1 || list[0].action() != "turn down" {
		t.Errorf("listed after a new check: %+v", list)
	}
}

func TestRefreshList(t *testing.T) {
	dir := t.TempDir()
	s := newReportStore(dir, t.Logf)
	at := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { at = at.Add(time.Minute); return at }
	score := 97
	put := func(id, title int64, file, outcome string, errs ...int64) {
		rep := scoreRep("words", errs...)
		rep.SubtitleID, rep.TitleID, rep.File, rep.Language, rep.Outcome, rep.Kind, rep.HolyArrsScore = id, title, file, "en", outcome, "site", &score
		s.put(rep)
	}
	put(1, 10, "a.en.srt", "left alone", repeat(12, -2500)...) // 40
	put(2, 11, "b.en.srt", "synced", repeat(12, 0)...)         // 100: not listed
	put(3, 12, "c.en.srt", "left alone", repeat(12, 1500)...)  // 57
	put(4, 13, "d.en.srt", "failed", repeat(12, -2500)...)     // failed: not listed
	put(5, 14, "e.en.srt", "left alone", repeat(3, -2500)...)  // no score
	put(6, 15, "f.en.srt", "left alone", repeat(12, -2500)...)
	put(7, 15, "f.en.srt", "synced", repeat(12, 0)...) // f again, newer and fine: not listed
	put(8, 16, "g.en.srt", "turned down", repeat(12, -2500)...)
	s.putWrite(&writeReport{FileID: 30, File: "h.mkv", Language: "en", DurationMs: 3_600_000, Chunks: make([]writeChunk, 40),
		Counts: map[string]int{"run-on": 30, "lowercase": 30, "stretched": 30}}) // 55
	// Another video with the same file name: its own entry.
	s.putWrite(&writeReport{FileID: 31, File: "h.mkv", Language: "en", DurationMs: 3_600_000, Chunks: make([]writeChunk, 40),
		Counts: map[string]int{"run-on": 30, "lowercase": 30, "stretched": 4}}) // 62

	want := []string{"1.json/40", "w30-en.json/55", "3.json/57", "w31-en.json/62"}
	check := func(s *reportStore, when string) {
		t.Helper()
		list, total := s.refreshList(refreshMax)
		var got []string
		for _, e := range list {
			got = append(got, e.Key+"/"+itoa(e.Score))
		}
		if strings.Join(got, " ") != strings.Join(want, " ") || total != len(want) {
			t.Errorf("%s: list %v (of %d), want %v", when, got, total, want)
		}
		if want[0] == "1.json/40" && (list[0].Kind != "site" || list[0].HolyArrs == nil || *list[0].HolyArrs != 97 || list[0].Why != "about 2.5 s late" ||
			list[0].TitleID != 10 || list[0].Sure != "high") {
			t.Errorf("%s: first entry %+v", when, list[0])
		}
	}
	check(s, "as saved")
	if l, n := s.refreshList(1); len(l) != 1 || n != 4 {
		t.Errorf("capped at 1: %d of %d", len(l), n)
	}
	// A new store reads the index back.
	check(newReportStore(dir, t.Logf), "read back")
	// An index from older weights, or none, is worked out again.
	p := filepath.Join(dir, reportIndexName)
	if err := os.WriteFile(p, []byte(`{"version":0,"entries":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	check(newReportStore(dir, t.Logf), "older version")
	if err := os.WriteFile(p, []byte(`{"version":1,"schema":2,"entries":{"1.json":null}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	check(newReportStore(dir, t.Logf), "an entry missing")
	if err := os.WriteFile(p, []byte(`{"version":1,"schema":1,"entries":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	check(newReportStore(dir, t.Logf), "an older schema")
	if err := os.WriteFile(p, []byte(`{"version":1,"entries":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	check(newReportStore(dir, t.Logf), "no schema (written by #62)")
	os.Remove(p)
	check(newReportStore(dir, t.Logf), "no index")
	if _, err := os.Stat(p); err != nil {
		t.Errorf("index not written again: %v", err)
	}
	// A report dropped is dropped from the list.
	s.remove(1)
	want = want[1:]
	check(s, "after remove")
	// Its file already gone, a report still leaves the index.
	os.Remove(filepath.Join(s.dir, "3.json"))
	s.remove(3)
	want = []string{"w30-en.json/55", "w31-en.json/62"}
	check(s, "after remove of a missing file")
	if l, _ := newReportStore(t.TempDir(), t.Logf).refreshList(10); l == nil || len(l) != 0 {
		t.Errorf("empty store: %#v, want an empty list", l)
	}
}

// Pruning a report drops it from the index too.
func TestRefreshListPruned(t *testing.T) {
	dir := t.TempDir()
	s := newReportStore(dir, t.Logf)
	at := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { return at }
	rep := scoreRep("words", repeat(12, -2500)...)
	rep.SubtitleID, rep.File = 1, "old.en.srt"
	s.put(rep)
	old := time.Now().Add(-time.Hour) // pruning goes by the files' own times
	os.Chtimes(filepath.Join(s.dir, "1.json"), old, old)
	for i := range reportsKeep {
		os.WriteFile(filepath.Join(s.dir, itoa(1000+i)+".json"), []byte(`{}`), 0o600)
	}
	rep = scoreRep("words", repeat(12, 0)...)
	rep.SubtitleID, rep.File = 2, "new.en.srt"
	s.put(rep)
	if _, ok := s.index.Entries["1.json"]; ok {
		t.Error("pruned report still in the index")
	}
	if _, ok := s.index.Entries["2.json"]; !ok {
		t.Error("new report missing from the index")
	}
}

// A report saved before scores (or with older weights) is scored when read.
func TestReportScoredOnRead(t *testing.T) {
	s := newReportStore(t.TempDir(), t.Logf)
	rep := scoreRep("words", repeat(12, -2500)...)
	rep.SubtitleID = 9
	b, _ := json.Marshal(rep)
	os.MkdirAll(s.dir, 0o700)
	os.WriteFile(filepath.Join(s.dir, "9.json"), b, 0o600)
	got, ok := s.get(9)
	if !ok {
		t.Fatal("report 9 not read back")
	}
	if got.Score == nil || got.Score.Score != 40 || got.Score.Parts[0].Part != "timing" {
		t.Errorf("read back: %+v", got.Score)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// Saves at once leave the index matching the reports kept.
func TestRefreshIndexConcurrent(t *testing.T) {
	s := newReportStore(t.TempDir(), t.Logf)
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			rep := scoreRep("words", repeat(12, -2500)...)
			rep.SubtitleID, rep.File = int64(i+1), "s"+itoa(i)+".en.srt"
			s.put(rep)
			if i%4 == 0 {
				s.putWrite(&writeReport{FileID: int64(i + 1), File: "v.mkv", Language: "en", Chunks: make([]writeChunk, 5)})
			}
		})
	}
	wg.Wait()
	ents, _ := os.ReadDir(s.dir)
	if len(ents) != 50 || len(s.index.Entries) != 50 {
		t.Errorf("%d reports, %d in the index, want 50", len(ents), len(s.index.Entries))
	}
	for _, e := range ents {
		if _, ok := s.index.Entries[e.Name()]; !ok {
			t.Errorf("%s not in the index", e.Name())
		}
	}
}

// The plugin stopped after a second check's report was saved, or one was removed,
// and before the index was: the next start has it as the reports are.
func TestIndexBehindAfterAStop(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, reportIndexName)
	s := newReportStore(dir, t.Logf)
	rep := func(id, off int64) *syncReport {
		r := scoreRep("words", repeat(12, off)...)
		r.SubtitleID, r.TitleID, r.FileID, r.Outcome = id, 7, 70, "left alone"
		return r
	}
	s.put(rep(700, -2500))
	s.put(rep(701, -2500))
	s.noteGone(7, []FileView{{FileID: 70, Subtitles: []SubRow{{ID: 701, State: "present"}}}})
	was, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s.put(rep(700, 0))
	if err := os.WriteFile(path, was, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, reportsDirName, "701.json")); err != nil {
		t.Fatal(err)
	}
	for _, start := range []string{"the next start", "the one after it"} {
		s = newReportStore(dir, t.Logf)
		if e, ok := s.entry("700.json"); !ok || e.Score != 100 || !e.Gone {
			t.Errorf("%s: %+v, want the newer score, and still gone", start, e)
		}
		if _, ok := s.entry("701.json"); ok {
			t.Errorf("%s: one without its report is still there", start)
		}
	}
	// Both written in one second, on a disk that keeps no smaller times: read
	// once more, for the report may be the newer one.
	s.put(rep(700, -2500))
	was, _ = os.ReadFile(path)
	s.put(rep(700, 0))
	if err := os.WriteFile(path, was, 0o600); err != nil {
		t.Fatal(err)
	}
	second := time.Now().Truncate(time.Second)
	for _, p := range []string{path, filepath.Join(dir, reportsDirName, "700.json")} {
		if err := os.Chtimes(p, second, second); err != nil {
			t.Fatal(err)
		}
	}
	if e, ok := newReportStore(dir, t.Logf).entry("700.json"); !ok || e.Score != 100 {
		t.Errorf("saved in the same second: %+v, want the newer score", e)
	}
	// Reports that can't be seen, as on a disk that is off, stay in the index.
	reports := filepath.Join(dir, reportsDirName)
	if err := os.RemoveAll(reports); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reports, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := newReportStore(dir, t.Logf).entry("700.json"); !ok {
		t.Error("the index was emptied")
	}
}

// An update that scores differently works the index out again. A bad subtitle
// HolyArrs replaced before it doesn't come back on the refresh list.
func TestGoneAfterAnUpdate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, reportIndexName)
	s := newReportStore(dir, t.Logf)
	for id := range int64(2) {
		rep := scoreRep("words", repeat(12, -2500)...)
		rep.SubtitleID, rep.TitleID, rep.FileID, rep.File, rep.Kind, rep.Outcome = 700+id, 7, 70, fmt.Sprintf("%d.srt", id), "site", "left alone"
		s.put(rep)
	}
	s.noteGone(7, []FileView{{FileID: 70, Subtitles: []SubRow{{ID: 701, State: "present"}}}})
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	older := strings.Replace(string(b), fmt.Sprintf(`"version":%d`, scoreVersion), `"version":6`, 1)
	if older == string(b) {
		t.Fatal("the index has no version")
	}
	if err := os.WriteFile(path, []byte(older), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, start := range []string{"the update", "the next start"} {
		if list, _ := newReportStore(dir, t.Logf).refreshList(refreshMax); len(list) != 1 || list[0].Key != "701.json" {
			t.Errorf("%s: listed %+v, want 701 alone", start, list)
		}
	}
}

// Five places with two matched lines each can agree by chance and outvote three
// sound ones. The score stays, but it isn't sure enough to turn anything down.
func TestScoreThinPlacesNotSure(t *testing.T) {
	for thin, want := range map[int]string{5: "medium", 0: "high"} {
		rep := scoreRep("words", repeat(8, -9000)...)
		rep.Kind, rep.Outcome, rep.SubtitleID, rep.LinesMeasured = "site", "left alone", 5, 22
		if thin > 0 {
			rep.LinesIn1000 = 12 // those of the sound ones
		}
		for i := range rep.Windows {
			w := &rep.Windows[i]
			if w.Anchors, w.Agrees = 4, true; i < thin {
				w.Anchors = 2
			} else if thin > 0 {
				w.ErrMs, w.Agrees = 0, false
			}
		}
		s := scoreSync(rep)
		rep.Score = s
		if act := syncEntryOf("5.json", rep).action(); s.Sure != want || s.Score >= refreshActBelow || (act == "turn down") != (want == "high") {
			t.Errorf("%d thin places: %+v, action %q", thin, s, act)
		}
	}
}

// A window with one matched line, minutes from where it was said: a phrase
// said twice in a film, not a subtitle still minutes off there.
func TestScoreOneFalseMatch(t *testing.T) {
	cues := film(21, filmMs)
	st := media.WindowStarts(filmMs)
	in := func(ms int64) bool { return ms >= st[7]-5000 && ms < st[7]+media.WindowMs }
	said, first, later := otherLanguage(cues), -1, -1
	for i, c := range cues {
		switch {
		case !in(c.StartMs):
			said[i].Text = c.Text
			if later < 0 && c.StartMs > st[7]+400_000 {
				later = i
			}
		case first < 0 && c.StartMs > st[7]+30_000:
			first = i
		}
	}
	score := func() *fitScore {
		return scoreSync(buildReport(Candidate{Language: "en", SubRel: "Film.en.srt"}, cues, plainWindows(said, filmMs, asSaid), filmMs, nil, nil, nil))
	}
	before := score()
	said[first].Text = cues[later].Text
	if after := score(); after.Score < before.Score-2 {
		t.Errorf("one line said a second time takes the score from %d (%q) to %d (%q)", before.Score, before.Why, after.Score, after.Why)
	}
}

// Windows with one or two matched lines don't make a score by themselves, however
// they agree. With three sound ones beside them they count as before.
func TestScoreThinWindows(t *testing.T) {
	for _, c := range []struct {
		anchors []int
		scored  bool
	}{{[]int{2, 1, 2, 1, 1}, false}, {[]int{11, 4, 1, 1}, false}, {[]int{3, 3, 3, 1, 2}, true}, {[]int{0, 0, 0, 0}, true}} {
		rep := scoreRep("words", repeat(len(c.anchors), 1100)...)
		for i, n := range c.anchors {
			rep.Windows[i].Anchors = n
		}
		s, plain := scoreSync(rep), scoreSync(scoreRep("words", repeat(len(c.anchors), 1100)...))
		if got := s.Sure != "none"; got != c.scored || got && s.Score != plain.Score {
			t.Errorf("%v: %+v", c.anchors, s)
		}
	}
}

// 2.1.5 (version 4) scored a good Japanese subtitle with tags on each line 0,
// or a Chinese one with English under it. The report doesn't say which it was.
func TestRescoreUnspaced(t *testing.T) {
	for _, c := range []struct {
		lang    string
		version int
		scored  bool
	}{{"ja", 4, false}, {"ja", 5, false}, {"zh-TW", 5, false}, {"ja", 6, true}, {"ko", 5, true}} {
		rep := &syncReport{Language: c.lang, Timing: "words", Fit: &reportFit{Judged: true, Flags: []string{integNoMatch}, Speech: 12, Match: 1},
			Score: &fitScore{Sure: "high", Why: integNoMatch, Version: c.version}}
		s := rep.Score
		if s.Version != scoreVersion {
			s = rescore(rep)
		}
		if got := s.Sure != "none"; got != c.scored {
			t.Errorf("%s, version %d: scored %t, want %t (%s)", c.lang, c.version, got, c.scored, s.Why)
		}
	}
}
