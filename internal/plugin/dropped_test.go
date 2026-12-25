package plugin

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// Jobs a full queue puts off wait on a list, which has a limit too. Those past
// it are counted, not listed, so a big import can't push every other row off
// the page. The count survives a restart and goes away by itself.
func TestQueueFullCounted(t *testing.T) {
	dir := t.TempDir()
	a, _ := testApp(t, readySettings(), dir)
	for i := range int64(maxPending + maxLater + 3) {
		if d := a.st.push(Job{TitleID: 42, FileID: i + 1, Path: "x.srt"}); (d != nil) != (i >= maxPending+maxLater) || d != nil && d.FileID != i-maxPending-maxLater+1 {
			t.Fatalf("push %d dropped %+v", i+1, d)
		}
	}
	if err := a.st.save(dir); err != nil {
		t.Fatal(err)
	}
	a, _ = testApp(t, readySettings(), dir)
	a.queue.probe = nil
	d := a.statusData().(statusData)
	if d.Queue.Dropped != 3 || d.Queue.Later != maxLater || time.Now().Unix()-d.Queue.DroppedAt > 60 || len(d.Syncs) != 0 {
		t.Errorf("status shows %+v, %d rows", d.Queue, len(d.Syncs))
	}
	a.st.DroppedAt -= int64(droppedShown / time.Second)
	if d := a.statusData().(statusData); d.Queue.Dropped != 0 || d.Queue.DroppedAt != 0 {
		t.Errorf("a week later: %+v", d.Queue)
	}
	if a.st.push(Job{TitleID: 43, FileID: 1}); a.st.Dropped != 1 {
		t.Errorf("counted on from the old ones: %d", a.st.Dropped)
	}
}

// A full queue drops the oldest job that waits, never one being checked: a
// stop would lose it, and it would be counted as dropped though it is done.
func TestQueueFullKeepsRunning(t *testing.T) {
	a, _ := testApp(t, readySettings(), t.TempDir())
	for i := range int64(maxPending) {
		a.st.push(Job{TitleID: i + 1, FileID: 1, Path: "x.srt"})
	}
	running, ok, _ := a.next()
	if !ok || running.TitleID != 1 {
		t.Fatalf("took %+v", running)
	}
	if d := a.st.push(Job{TitleID: 900}); d != nil || len(a.st.Later) != 1 || a.st.Later[0].TitleID != 2 {
		t.Errorf("dropped %+v, put off %+v, want title 2's put off", d, a.st.Later)
	}
	if p := pendingOf(a); len(p) != maxPending || p[0] != running || p[1].TitleID != 3 || p[maxPending-1].TitleID != 900 {
		t.Errorf("%d waiting, first %+v", len(p), p[0])
	}
}

// More new subtitles than the queue holds are all checked once, also over a
// restart: those put off come last, marked, and the mark stays on a retry.
func TestPutOffIsCheckedLater(t *testing.T) {
	const episodes = maxPending + 150
	dir := t.TempDir()
	a, _ := showApp(t, episodes, dir)
	a.retryWaits = []time.Duration{0, 0}
	var order []string
	late, cut := map[string]bool{}, true
	a.check = func(ctx context.Context, c Candidate, _ Located) error {
		order = append(order, c.SubRel)
		if late[c.SubRel] = c.Late; c.Late && cut {
			cut = false
			return errCutOff
		}
		return nil
	}
	event := func(id int64, i int) Job {
		_, sub := episodePaths(i)
		return Job{EventID: id, TitleID: 7, Kind: "episode", FileID: int64(i), Path: sub}
	}
	for i := 1; i <= episodes; i++ {
		a.st.push(event(int64(i), i))
	}
	if len(a.st.Later) != 150 || a.st.Dropped != 0 {
		t.Fatalf("%d put off, %d dropped", len(a.st.Later), a.st.Dropped)
	}
	// Episode 3 is saved anew: that check is as any other. Then 151 is put off.
	a.st.push(event(9000, 3))
	if len(a.st.Later) != 150 || a.st.Later[2].FileID != 4 || a.st.Later[149].FileID != 151 {
		t.Fatalf("put off after episode 3 came anew: %d, %+v", len(a.st.Later), a.st.Later[2])
	}
	for n := 0; runNext(a, time.Minute); n++ {
		if n == 400 {
			if err := a.st.save(dir); err != nil {
				t.Fatal(err)
			}
			saved, err := loadState(dir)
			if err != nil {
				t.Fatal(err)
			}
			saved.running = a.inFlight
			a.st = saved
		}
	}
	if len(order) != episodes+1 || len(late) != episodes || len(a.st.Later)+len(a.st.Pending) != 0 {
		t.Fatalf("%d checks of %d subtitles, %d and %d left", len(order), len(late), len(a.st.Pending), len(a.st.Later))
	}
	for i := 1; i <= episodes; i++ {
		_, sub := episodePaths(i)
		if want := i <= 151 && i != 3; late[sub] != want {
			t.Errorf("episode %d: marked %t, want %t", i, late[sub], want)
		}
	}
	if _, first := episodePaths(1); slices.Index(order, first) < maxPending-1 {
		t.Errorf("episode 1 came %d., before what was waiting", slices.Index(order, first)+1)
	}
}

// What was put off is left out when something newer covers it, or it is gone.
func TestPutOffIsLeftOut(t *testing.T) {
	a, log := showApp(t, 3, t.TempDir())
	checked := 0
	a.check = func(context.Context, Candidate, Located) error { checked++; return nil }
	_, one := episodePaths(1)
	gone := Job{TitleID: 7, FileID: 99, Path: "gone.srt", Manual: true, Late: true}
	a.st.Later = []Job{{TitleID: 7, FileID: 1, Path: one, Late: true}, gone, {TitleID: 8, FileID: 1, Path: one, Late: true}}
	a.st.push(Job{TitleID: 7, Manual: true}) // the whole title
	if len(a.st.Later) != 1 || a.st.Later[0].TitleID != 8 {
		t.Errorf("left %+v", a.st.Later)
	}
	a.st.Pending, a.st.Later = nil, []Job{gone}
	a.queueLaterLocked()
	for runNext(a, time.Minute) {
	}
	if s, _ := a.status.recent(); checked != 0 || len(s) != 0 || len(a.st.Pending)+len(a.st.Later) != 0 {
		t.Errorf("%d checked, rows %+v; log %s", checked, s, log)
	}
	// Pushed out while a newer check of the same subtitle waits.
	a.st.push(Job{EventID: 1, TitleID: 7, FileID: 1, Path: one})
	for i := range int64(maxPending - 1) {
		a.st.push(Job{EventID: i + 2, TitleID: 9, FileID: i + 1, Path: "x.srt"})
	}
	a.st.push(Job{EventID: 9000, TitleID: 7, FileID: 1, Path: one})
	if len(a.st.Later) != 0 || a.st.Dropped != 0 {
		t.Errorf("put off %+v, %d dropped", a.st.Later, a.st.Dropped)
	}
}

// A job that ends without a check has a row with the cause, when someone
// asked for it by hand or nothing tries it again.
func TestRunJobRowForUnchecked(t *testing.T) {
	const sub = "Tin Harbor (2016)/Tin Harbor (2016).en.srt"
	gone := Job{TitleID: 42, Kind: "movie", FileID: 311, Path: "Tin Harbor (2016)/Tin Harbor (2016).fr.srt", Manual: true}
	event := gone
	event.Manual, event.EventID = false, 9
	there := Job{TitleID: 42, Kind: "movie", FileID: 311, Path: sub, Manual: true}
	last := there
	last.Tries = maxRetries
	busy := fmt.Errorf("%w (10m0s)", errASRTimeout)
	for name, tc := range map[string]struct {
		job           Job
		noFolder      bool
		check         error
		outcome, file string // no outcome: no row
		note          string
		retries       int
	}{
		"asked for, gone":         {job: gone, outcome: "left alone", file: "Tin Harbor (2016).fr.srt", note: "no present subtitle Tin Harbor (2016).fr.srt"},
		"an event's, gone":        {job: event},
		"asked for, not approved": {job: there, noFolder: true, outcome: "left alone", file: "Tin Harbor (2016).en.srt", note: "approve the folders"},
		"title refused":           {job: Job{TitleID: 43, Manual: true}, outcome: "failed", file: "title 43", note: "404"},
		"tried again":             {job: there, check: busy, outcome: "failed", file: "Tin Harbor (2016).en.srt", note: "no answer within the upload time limit", retries: 1},
		"last try":                {job: last, check: busy, outcome: "failed", file: "Tin Harbor (2016).en.srt", note: "not tried again, after 2 retries: whisper", retries: 1},
	} {
		t.Run(name, func(t *testing.T) {
			a, log := testApp(t, readySettings(), t.TempDir())
			a.check = func(context.Context, Candidate, Located) error { return tc.check }
			if tc.noFolder {
				a.folders = nil
			}
			if r := a.runJob(context.Background(), tc.job); len(r) != tc.retries {
				t.Errorf("%d retries, want %d", len(r), tc.retries)
			}
			syncs, _ := a.status.recent()
			if tc.outcome == "" {
				if len(syncs) != 0 {
					t.Errorf("rows %+v", syncs)
				}
				return
			}
			if len(syncs) != 1 || syncs[0].Outcome != tc.outcome || syncs[0].File != tc.file || !strings.Contains(syncs[0].Note, tc.note) || strings.Contains(syncs[0].Note, "Tin Harbor (2016)/") {
				t.Errorf("rows %+v, want %s, %s, %q\n%s", syncs, tc.outcome, tc.file, tc.note, log)
			}
			if again := strings.Contains(syncs[0].Note, "not tried again"); again != (tc.job.Tries == maxRetries) {
				t.Errorf("note %q", syncs[0].Note)
			}
		})
	}
}

// HolyArrs away while a title is read: no row while the job is tried again,
// one row once it isn't.
func TestRunJobRowForTitleUnread(t *testing.T) {
	a, _ := testApp(t, readySettings(), t.TempDir())
	a.ha.Base = "http://127.0.0.1:1"
	for tries, rows := range []int{0, 0, 1} {
		if r := a.runJob(context.Background(), Job{TitleID: 42, Manual: true, Tries: tries}); len(r) != 1 {
			t.Errorf("try %d: %d retries", tries, len(r))
		}
		syncs, _ := a.status.recent()
		if len(syncs) != rows || rows == 1 && !strings.HasPrefix(syncs[0].Note, "not tried again, after 2 retries: ") {
			t.Errorf("try %d: rows %+v", tries, syncs)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the plugin stopping: the job stays queued
	a.runJob(ctx, Job{TitleID: 42, Manual: true, Tries: maxRetries})
	if syncs, _ := a.status.recent(); len(syncs) != 1 {
		t.Errorf("a stopped job has a row: %+v", syncs)
	}
}
