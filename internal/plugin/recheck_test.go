package plugin

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRecordSyncCap(t *testing.T) {
	if maxSynced != 5000 || defRecheckSynced {
		t.Fatal("5000 remembered, re-checks off by default")
	}
	var s State
	for i := range int64(maxSynced + 3) {
		s.recordSync(SyncedRow{SubtitleID: i + 1, TitleID: 7})
	}
	if len(s.Synced) != maxSynced || s.Synced[0].SubtitleID != 4 || s.Synced[maxSynced-1].SubtitleID != maxSynced+3 {
		t.Fatalf("%d kept, first %d", len(s.Synced), s.Synced[0].SubtitleID)
	}
	files := []FileView{{Subtitles: []SubRow{{ID: 3}, {ID: 4}, {ID: maxSynced + 3}}}}
	if o := s.ours(files); o[3] || !o[4] || !o[maxSynced+3] {
		t.Error("ours")
	}
}

// HolyArrs gives the id of a deleted subtitle out again, as after a film was
// deleted or a backup put back. A subtitle a person synced isn't the plugin's
// because an old sync of its own had that id.
func TestOursReusedID(t *testing.T) {
	at := time.Date(2026, 12, 22, 10, 0, 0, 123456789, time.UTC)
	rel := "Film/Film.en.srt"
	for _, c := range []struct {
		name     string
		file     int64
		kept, is time.Time
		want     int
	}{
		{"the row it synced", 70, at, at, 1},
		{"a sync of an older version", 70, time.Time{}, at, 1},
		{"made after the update, an older version had the id", 70, time.Time{}, time.Now().Add(time.Hour), 0},
		{"on another file", 71, at, at, 0},
		{"another version's, on another file", 71, time.Time{}, at, 0},
		{"on the file that got the old one's id", 70, at, at.Add(time.Hour), 0},
	} {
		set := readySettings()
		set.RecheckSynced = true
		a, _ := testApp(t, set, t.TempDir())
		a.recordSync(SyncedRow{SubtitleID: 700, TitleID: 7, FileID: 70, Path: rel, CreatedAt: c.kept})
		var err error
		if a.st, err = loadState(a.dataDir); err != nil {
			t.Fatal(err)
		}
		files := []FileView{{FileID: c.file, RelativePath: "Film/Film.mkv", Subtitles: []SubRow{{ID: 700, CreatedAt: c.is, FileID: c.file, Language: "en",
			Place: "beside", State: "present", RelativePath: &rel, Origin: "fetched", Sync: map[string]any{"offset_ms": 2500.0}}}}}
		if picked, skipped := pickForTitle(files, a.set, a.ours(files)); len(picked) != c.want {
			t.Errorf("%s: picked %+v, skipped %q, want %d picked", c.name, picked, skipped, c.want)
		}
	}
}

// A synced row may be checked again only when this plugin synced it and
// recheck_synced is on.
func TestCheckRowRecheck(t *testing.T) {
	rel := "Film/Film.en.srt"
	r := SubRow{ID: 9, Place: "beside", State: "present", RelativePath: &rel, Origin: "fetched", Sync: map[string]any{"offset_ms": 2500.0}}
	set := defaults()
	ours := map[int64]bool{9: true}
	if err := checkRow(r, "movie", set, true, ours); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "turn on Check subtitles this plugin synced again") {
		t.Errorf("ours, off: %v", err)
	}
	set.RecheckSynced = true
	if err := checkRow(r, "movie", set, true, ours); err != nil {
		t.Errorf("ours, on: %v", err)
	}
	if err := checkRow(r, "movie", set, true, nil); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "already changed once") {
		t.Errorf("a person's sync, on: %v", err)
	}
	files := []FileView{{FileID: 70, RelativePath: "Film/Film.mkv", Subtitles: []SubRow{r}}}
	if c, err := pickForEvent(files, Job{TitleID: 7, FileID: 70, Path: rel, Manual: true, Again: true}, set, ours); err != nil || !c.Again {
		t.Errorf("re-check job: %+v %v", c, err)
	}
}

// A re-check is of the row this plugin synced. Another subtitle at its path by
// then isn't checked in its place, as if a person had asked, whether the job
// knows the row or, from an older version, doesn't.
func TestRecheckOfReplacedSubtitle(t *testing.T) {
	files := titleFiles(t)
	score := 100 // a new download, trusted by its score
	files[0].Subtitles[0].Score = &score
	set := defaults()
	set.RecheckSynced = true
	j := Job{TitleID: 42, FileID: 311, Path: "Tin Harbor (2016)/Tin Harbor (2016).en.srt", Manual: true, Again: true}
	for _, id := range []int64{0, 8000} {
		j.SubtitleID = id
		if c, err := pickForEvent(files, j, set, map[int64]bool{8000: true}); !errors.Is(err, errRule) {
			t.Errorf("re-check of subtitle %d picked %+v, %v", id, c, err)
		}
	}
	a, _ := testApp(t, readySettings(), t.TempDir())
	a.st.recordSync(SyncedRow{SubtitleID: 8000, TitleID: 42, FileID: 311, Path: j.Path})
	a.set.RecheckSynced = true
	a.queueRechecks()
	if p := a.st.Pending; len(p) != 1 || p[0] != j {
		t.Errorf("queued %+v, want %+v", p, j)
	}
}

// A sync is recorded with the new row's id; a re-check of a synced row
// syncs it again, and a row synced by someone since it was read is left.
func TestCheckRecordsAndRechecks(t *testing.T) {
	cues := film(21, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 2500), cues)
	var got []SyncedRow
	r.k.synced = func(s SyncedRow) { got = append(got, s) }
	r.ft.row.CreatedAt = time.Date(2026, 12, 22, 10, 0, 0, 123456789, time.UTC)
	if err := r.run(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != (SyncedRow{SubtitleID: 701, TitleID: 7, FileID: 70, Path: "Film/Film.en.srt", CreatedAt: r.ft.row.CreatedAt}) {
		t.Errorf("recorded %+v", got)
	}

	r = newRig(t, newFakeAV(cues, 1, 2500), cues)
	r.ft.row.Sync = map[string]any{"offset_ms": 1000.0}
	if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "changed since it was read") {
		t.Errorf("not a re-check: %v", err)
	}
	r.noSync(t)
	r.c.Again = true
	if err := r.run(); err != nil {
		t.Fatalf("re-check: %v\n%s", err, r.log)
	}
	r.syncBody(t)

	// Checked only: nothing is synced, so nothing is recorded.
	r = newRig(t, newFakeAV(cues, 1, 2500), cues)
	r.k.checkOnly = true
	got = nil
	r.k.synced = func(s SyncedRow) { got = append(got, s) }
	if err := r.run(); err != nil || len(got) != 0 {
		t.Errorf("check only: %v, recorded %v", err, got)
	}
}

// Switching recheck_synced on queues each synced subtitle once; switching it
// off and on again queues them again.
func TestQueueRechecks(t *testing.T) {
	dir := t.TempDir()
	set := readySettings()
	a, log := testApp(t, set, dir)
	a.st.recordSync(SyncedRow{SubtitleID: 701, TitleID: 42, FileID: 311, Path: "Tin Harbor (2016)/Tin Harbor (2016).en.srt"})
	a.st.recordSync(SyncedRow{SubtitleID: 702, TitleID: 42, FileID: 311, Path: "Tin Harbor (2016)/Tin Harbor (2016).nl.vtt"})
	a.queueRechecks()
	if len(a.st.Pending) != 0 || a.st.RecheckQueued {
		t.Fatal("queued with the setting off")
	}
	a.set.RecheckSynced = true
	a.queueRechecks()
	a.queueRechecks()
	if len(a.st.Pending) != 2 || !a.st.Pending[0].Again || !a.st.Pending[0].Manual || a.st.Pending[1].Path != "Tin Harbor (2016)/Tin Harbor (2016).nl.vtt" {
		t.Fatalf("pending %+v", a.st.Pending)
	}
	if !strings.Contains(log.String(), "recheck_synced: queued 2 subtitles") || !strings.Contains(a.st.Pending[0].String(), "(re-check)") {
		t.Errorf("log %s / %s", log, a.st.Pending[0])
	}
	// Kept over a restart: the state file has the list and the flag.
	b, _ := testApp(t, set, dir)
	if len(b.st.Synced) != 2 || !b.st.RecheckQueued {
		t.Errorf("after a restart: %+v", b.st)
	}
	a.set.RecheckSynced = false
	a.queueRechecks()
	if a.st.RecheckQueued {
		t.Error("off again: still marked queued")
	}
	a.st.Pending = nil
	a.set.RecheckSynced = true
	a.queueRechecks()
	if len(a.st.Pending) != 2 {
		t.Errorf("on again: %d queued", len(a.st.Pending))
	}
}

// More synced rows than the queue holds are queued in batches as it
// empties, none lost; rows the re-checks create are not checked again; and a
// title waiting for a check_titles run is not queued row by row too.
func TestQueueRechecksBatches(t *testing.T) {
	if recheckBatch != 250 {
		t.Fatal("re-checks fill half the queue")
	}
	a, log := testApp(t, readySettings(), t.TempDir())
	for i := range int64(600) {
		a.st.recordSync(SyncedRow{SubtitleID: 1000 + i, TitleID: 100 + i, FileID: 1, Path: "x.srt"})
	}
	a.st.push(Job{TitleID: 105, Manual: true}) // a check_titles run for title 105
	a.set.RecheckSynced = true
	a.queueRechecks()
	if n := len(a.st.Pending); n != recheckBatch {
		t.Fatalf("first batch: %d pending", n)
	}
	if !strings.Contains(log.String(), "more as the queue empties") {
		t.Errorf("log %s", log)
	}
	seen := map[int64]int{}
	for len(a.st.Pending) > 0 {
		j := a.st.Pending[0]
		if j.Again {
			seen[j.TitleID]++
			// A re-check that syncs again records a new row.
			a.st.recordSync(SyncedRow{SubtitleID: 9000 + j.TitleID, TitleID: j.TitleID, FileID: 1, Path: "x.srt"})
		}
		a.finish(j, false, nil)
	}
	if len(seen) != 599 || seen[105] != 0 {
		t.Errorf("%d titles re-checked, title 105 %d times; want 599 and 0", len(seen), seen[105])
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("title %d re-checked %d times", id, n)
		}
	}
	if a.st.RecheckNext != a.st.RecheckEnd || !a.st.RecheckQueued {
		t.Errorf("done: next %d end %d queued %v", a.st.RecheckNext, a.st.RecheckEnd, a.st.RecheckQueued)
	}
}

// A check_titles list longer than the queue is queued in batches as it
// empties, also over a restart: every title is checked once, and what waited
// before it is not pushed out.
func TestQueueCheckTitlesBatches(t *testing.T) {
	dir, set := t.TempDir(), readySettings()
	for i := range int64(600) {
		set.CheckTitles = append(set.CheckTitles, 100+i)
	}
	set.CheckTitlesRaw = "100 to 699"
	a, _ := testApp(t, set, dir)
	event := Job{EventID: 1, TitleID: 42, FileID: 311, Path: "x.srt"}
	a.st.push(event)
	a.queueCheckTitles()
	if p := pendingOf(a); len(p) != recheckBatch || p[0] != event || a.st.Dropped != 0 {
		t.Fatalf("first batch: %d waiting, first %+v, %d dropped", len(p), p[0], a.st.Dropped)
	}
	seen := map[int64]int{}
	for n := 0; len(a.st.Pending) > 0; n++ {
		if n == 300 {
			a, _ = testApp(t, set, dir) // a restart halfway
			a.queueCheckTitles()
		}
		j := a.st.Pending[0]
		seen[j.TitleID]++
		a.finish(j, false, nil)
	}
	if len(seen) != 601 || a.st.Dropped != 0 {
		t.Errorf("%d titles checked, %d dropped; want 601 and none", len(seen), a.st.Dropped)
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("title %d checked %d times", id, n)
		}
	}
	// A list an older version took up is done, and has no count left.
	a.st = State{CheckTitlesDone: set.CheckTitlesRaw}
	if a.queueCheckTitles(); len(a.st.Pending) != 0 {
		t.Errorf("%d titles queued again after an update", len(a.st.Pending))
	}
}
