package plugin

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Jobs a full queue dropped are counted, not listed, so a big import can't
// push every other row off the page. The count survives a restart and goes
// away by itself.
func TestQueueFullCounted(t *testing.T) {
	dir := t.TempDir()
	a, _ := testApp(t, readySettings(), dir)
	for i := range int64(maxPending + 3) {
		a.st.push(Job{TitleID: 42, FileID: i + 1, Path: "x.srt"})
	}
	if err := a.st.save(dir); err != nil {
		t.Fatal(err)
	}
	a, _ = testApp(t, readySettings(), dir)
	a.queue.probe = nil
	d := a.statusData().(statusData)
	if d.Queue.Dropped != 3 || time.Now().Unix()-d.Queue.DroppedAt > 60 || len(d.Syncs) != 0 {
		t.Errorf("status shows %+v, %d rows", d.Queue, len(d.Syncs))
	}
	a.st.DroppedAt -= int64(droppedShown / time.Second)
	if d := a.statusData().(statusData); d.Queue.Dropped != 0 || d.Queue.DroppedAt != 0 {
		t.Errorf("a week later: %+v", d.Queue)
	}
	if a.st.push(Job{TitleID: 43}); a.st.Dropped != 1 {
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
	if d := a.st.push(Job{TitleID: 900}); d == nil || d.TitleID != 2 {
		t.Errorf("dropped %+v, want title 2's", d)
	}
	if p := pendingOf(a); len(p) != maxPending || p[0] != running || p[1].TitleID != 3 || p[maxPending-1].TitleID != 900 {
		t.Errorf("%d waiting, first %+v", len(p), p[0])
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
