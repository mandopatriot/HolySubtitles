package plugin

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func fixtureLines(t *testing.T) [][]byte {
	t.Helper()
	b, err := os.ReadFile("testdata/events.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Split(bytes.TrimSpace(b), []byte("\n"))
}

func TestReadEventFixtures(t *testing.T) {
	lines := fixtureLines(t)
	var s State
	type want struct {
		job  *Job
		skip string // part of the skip reason; "" for a job
	}
	wants := []want{
		{job: &Job{EventID: 5120, TitleID: 42, Kind: "movie", FileID: 311, Path: "Tin Harbor (2016)/Tin Harbor (2016).en.srt"}},
		{job: &Job{EventID: 5121, TitleID: 77, Kind: "episode", FileID: 902, Path: "Night Ferry (2023)/Season 01/Night Ferry (2023) - S01E01.en.srt"}},
		{skip: "subtitle_failed"},
		{skip: "subtitle_site_paused"},
		{skip: "test event"},
		{skip: "after id 4100"},
	}
	if len(lines) != len(wants) {
		t.Fatalf("%d fixture lines, want %d", len(lines), len(wants))
	}
	for i, w := range wants {
		j, err := s.readEvent(lines[i])
		if w.job != nil {
			if err != nil || j == nil || *j != *w.job {
				t.Errorf("line %d: got %+v, %v; want %+v", i, j, err, *w.job)
			}
			continue
		}
		if j != nil || !errors.Is(err, errSkip) || !strings.Contains(err.Error(), w.skip) {
			t.Errorf("line %d: got %+v, %v; want a skip naming %q", i, j, err, w.skip)
		}
	}
	if s.Highest != 5123 {
		t.Errorf("highest = %d, want 5123 (test and missed lines never move it)", s.Highest)
	}
}

func TestReadEventDuplicatesAndOrder(t *testing.T) {
	lines := fixtureLines(t)
	s := State{Highest: 5120, HighestAt: time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC).UnixMilli()}
	if j, err := s.readEvent(lines[0]); j != nil || !errors.Is(err, errSkip) {
		t.Errorf("id at highest: got %+v, %v; want skip", j, err)
	}
	if j, err := s.readEvent(lines[1]); j == nil || err != nil {
		t.Errorf("id above highest: got %+v, %v; want a job", j, err)
	}
	if j, err := s.readEvent(lines[1]); j != nil || !errors.Is(err, errSkip) {
		t.Errorf("same line again: got %+v, %v; want skip", j, err)
	}
	if j, err := s.readEvent(lines[0]); j != nil || !errors.Is(err, errSkip) {
		t.Errorf("older id after newer: got %+v, %v; want skip", j, err)
	}
}

// savedAt is a line for a subtitle saved in the minute given.
func savedAt(id, minute int) []byte {
	return fmt.Appendf(nil, `{"event":"library.subtitle","id":%d,"at":"2026-12-22T23:00:00Z","payload":{"event_kind":"subtitle_saved","at":"2026-12-22T10:%02d:00.5Z","movie":{"id":1},"data":{"file_id":%d,"path":"a.srt"}}}`, id, minute, id)
}

// HolyArrs hands each event over on its own, so one can arrive after a later
// one, and after a restore its ids go back. Neither is lost, and none is
// handled twice.
func TestReadEventOrderAndRestore(t *testing.T) {
	dir := t.TempDir()
	type line struct {
		id, minute int
		job        bool
	}
	for i, run := range [][]line{
		{{5001, 1, true}, {5003, 3, true}, {5002, 2, true}, {5003, 3, false}, {5002, 2, false}},
		// The plugin starts again, and some lines are sent once more.
		{{5002, 2, false}, {5003, 3, false}, {5004, 4, true}},
		// A backup from before is put back.
		{{3002, 12, true}, {3001, 11, true}, {3003, 13, true}, {3002, 12, false}},
		{{3003, 13, false}, {3004, 14, true}},
	} {
		s, err := loadState(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range run {
			if j, err := s.readEvent(savedAt(l.id, l.minute)); (j != nil) != l.job || !l.job && !errors.Is(err, errSkip) {
				t.Errorf("run %d, event %d: got %+v, %v; want a job: %t", i+1, l.id, j, err, l.job)
			}
		}
		if err := s.save(dir); err != nil {
			t.Fatal(err)
		}
	}
}

// A HolyArrs whose events don't say when they were stored: known ids are
// skipped and a new one is taken, as ever. Only a restore isn't noticed.
func TestReadEventWithoutTime(t *testing.T) {
	line := func(id int) []byte {
		return fmt.Appendf(nil, `{"event":"library.subtitle","id":%d,"payload":{"event_kind":"subtitle_saved","movie":{"id":1},"data":{"file_id":1,"path":"a.srt"}}}`, id)
	}
	for _, s := range []State{{Highest: 5000}, {Highest: 5000, HighestAt: time.Now().UnixMilli()}} {
		for _, c := range []struct {
			id   int
			want bool
		}{{4999, false}, {5000, false}, {5002, true}, {5001, true}, {5002, false}, {3000, false}, {5003, true}} {
			if j, err := s.readEvent(line(c.id)); (j != nil) != c.want || !c.want && !errors.Is(err, errSkip) {
				t.Errorf("event %d: %+v, %v; want a job: %v", c.id, j, err, c.want)
			}
		}
		if s.Highest != 5003 {
			t.Errorf("highest %d", s.Highest)
		}
	}
}

// A long run forgets the oldest ids it saw, but not that it saw them, and a
// late one is still new.
func TestReadEventLongRun(t *testing.T) {
	s := &State{}
	const late = maxSeen - 10
	for id := 1; id <= 2*maxSeen; id++ {
		if id == late {
			continue
		}
		if j, err := s.readEvent(savedAt(id, 1)); j == nil {
			t.Fatalf("event %d: %v", id, err)
		}
		if len(s.seen) > maxSeen {
			t.Fatalf("%d ids remembered after event %d", len(s.seen), id)
		}
		if id != maxSeen+10 {
			continue
		}
		if j, _ := s.readEvent(savedAt(late, 1)); j == nil {
			t.Error("an event that came late was skipped")
		}
		for _, again := range []int{1, 2000, late, id} {
			if j, _ := s.readEvent(savedAt(again, 1)); j != nil {
				t.Errorf("event %d was taken twice", again)
			}
		}
	}
}

// A state.json from before the event's time was kept has its own time.
func TestReadEventOldState(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(dir+"/state.json", []byte(`{"highest": 5000}`), 0o600)
	saved := time.Date(2026, 12, 22, 10, 30, 0, 0, time.UTC)
	os.Chtimes(dir+"/state.json", saved, saved)
	s, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if j, err := s.readEvent(savedAt(4999, 29)); j != nil || !errors.Is(err, errSkip) {
		t.Errorf("an event from before the update: %+v, %v; want skip", j, err)
	}
	if j, err := s.readEvent(savedAt(3000, 31)); j == nil {
		t.Errorf("an event after a restore: %v; want a job", err)
	}
}

func TestReadEventBadLines(t *testing.T) {
	for _, line := range []string{
		`not json`,
		`{"id":7}`,
		`{"event":"library.subtitle","payload":{"event_kind":"subtitle_saved"}}`,
		`{"event":"library.subtitle","id":9,"payload":{"event_kind":"subtitle_saved","data":{"file_id":1,"path":"a.srt"}}}`,
		`{"event":"library.subtitle","id":10,"payload":{"event_kind":"subtitle_saved","movie":{"id":1},"show":{"id":2},"data":{"file_id":1,"path":"a.srt"}}}`,
		`{"event":"library.subtitle","id":11,"payload":{"event_kind":"subtitle_saved","movie":{"id":1},"data":{"file_id":1}}}`,
		`{"event":"library.subtitle","id":12,"payload":{"event_kind":"subtitle_saved","movie":{"id":1},"data":{"file_id":1,"path":"/abs/a.srt"}}}`,
	} {
		var s State
		j, err := s.readEvent([]byte(line))
		if j != nil || err == nil || errors.Is(err, errSkip) {
			t.Errorf("%s: got %+v, %v; want a bad line error", line, j, err)
		}
	}
	var s State
	if j, err := s.readEvent([]byte("  \n")); j != nil || err != nil {
		t.Errorf("blank line: got %+v, %v", j, err)
	}
}

func TestStatePersists(t *testing.T) {
	dir := t.TempDir()
	s, err := loadState(dir)
	if err != nil || s.Highest != 0 || len(s.Pending) != 0 {
		t.Fatalf("fresh state = %+v, %v", s, err)
	}
	lines := fixtureLines(t)
	j, _ := s.readEvent(lines[0])
	s.push(*j)
	s.CheckTitlesDone = "42"
	if err := s.save(dir); err != nil {
		t.Fatal(err)
	}
	// A restart: HolyArrs replays the same line during catch-up.
	s2, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if s2.Highest != 5120 || s2.CheckTitlesDone != "42" || len(s2.Pending) != 1 || s2.Pending[0] != *j {
		t.Errorf("reloaded = %+v", s2)
	}
	if j2, err := s2.readEvent(lines[0]); j2 != nil || !errors.Is(err, errSkip) {
		t.Errorf("replayed line after restart: got %+v, %v; want skip", j2, err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("data folder has %d files, want only state.json", len(entries))
	}
}

func TestStateBadFile(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(dir+"/state.json", []byte("{broken"), 0o600)
	if _, err := loadState(dir); err == nil {
		t.Error("a broken state.json must be reported, not silently reset")
	}
	// The plugin says so, keeps the file and starts.
	a, log := testApp(t, readySettings(), dir)
	if b, err := os.ReadFile(dir + "/state.json.bad"); err != nil || string(b) != "{broken" || a.st.Highest != 0 || !strings.Contains(log.String(), "state.json is damaged") {
		t.Errorf("kept %q (%v), state %+v, log %s", b, err, a.st, log)
	}
}

func TestStateQueue(t *testing.T) {
	var s State
	a := Job{EventID: 1, TitleID: 1, FileID: 1, Path: "a.srt"}
	if d := s.push(a); d != nil || len(s.Pending) != 1 {
		t.Fatal("first push")
	}
	if d := s.push(a); d != nil || len(s.Pending) != 1 {
		t.Error("the same job twice must stay one job")
	}
	for i := 2; i <= maxPending; i++ {
		s.push(Job{EventID: int64(i), TitleID: 1})
	}
	d := s.push(Job{EventID: maxPending + 1, TitleID: 1})
	late := a
	late.Late = true
	if d != nil || len(s.Later) != 1 || s.Later[0] != late || len(s.Pending) != maxPending {
		t.Errorf("over %d jobs: dropped %+v, put off %+v, %d waiting; want the oldest put off", maxPending, d, s.Later, len(s.Pending))
	}
	s.done(Job{EventID: 2, TitleID: 1})
	if len(s.Pending) != maxPending-1 || s.Pending[0].EventID != 3 {
		t.Errorf("done: %d waiting, first %+v", len(s.Pending), s.Pending[0])
	}
}
