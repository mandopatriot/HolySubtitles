package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// showApp is an app with title 7 in its one folder: a show of n episodes
// (files 1 to n), each with one subtitle (rows 1001 to 1000+n).
func showApp(t *testing.T, n int, dir string) (*app, *syncBuf) {
	t.Helper()
	lib := t.TempDir()
	type row map[string]any
	var files []row
	for i := 1; i <= n; i++ {
		video, sub := episodePaths(i)
		touch(t, filepath.Join(lib, video))
		touch(t, filepath.Join(lib, sub))
		files = append(files, row{"file_id": i, "item_id": i, "relative_path": video, "subtitles": []row{{
			"ID": 1000 + i, "file_id": i, "language": "en", "place": "beside", "relative_path": sub,
			"score": 60, "origin": "fetched", "state": "present"}}})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/titles/7/subtitles" {
			http.Error(w, `{"error":"no such Title"}`, http.StatusNotFound)
			return
		}
		json.NewEncoder(w).Encode(row{"files": files})
	}))
	t.Cleanup(srv.Close)
	ha, err := newHolyArrs(srv.URL, "tok")
	if err != nil {
		t.Fatal(err)
	}
	log := &syncBuf{}
	a, err := newApp(dir, readySettings(), ha, []Folder{{"shows", lib}}, log)
	if err != nil {
		t.Fatal(err)
	}
	return a, log
}

func episodePaths(i int) (video, sub string) {
	name := fmt.Sprintf("Show/Show S01E%04d", i)
	return name + ".mkv", name + ".en.srt"
}

// runNext runs the next due job as a worker does, with the time limit given.
func runNext(a *app, limit time.Duration) bool {
	j, ok, _ := a.next()
	if !ok {
		return false
	}
	ctx, cancel := withJobClock(context.Background(), limit)
	again := a.runJob(ctx, j)
	cancel()
	a.finish(j, false, again)
	return true
}

// A long show cut off at the time limit leaves more subtitles than the queue
// holds. None of them is dropped, and neither is the new subtitle waiting
// behind the show.
func TestLongTitleLosesNothing(t *testing.T) {
	const episodes = 601
	dir := t.TempDir()
	a, log := showApp(t, episodes, dir)
	a.retryWaits = []time.Duration{0, 0}
	checked := map[string]int{}
	a.check = func(ctx context.Context, c Candidate, _ Located) error {
		if len(checked) == 0 {
			<-ctx.Done()
		}
		checked[c.SubRel]++
		return ctx.Err()
	}
	a.st.push(Job{TitleID: 7, Manual: true})
	_, sub := episodePaths(episodes)
	event := Job{EventID: 5, TitleID: 7, Kind: "episode", FileID: episodes, Path: sub}
	a.st.push(event)
	runNext(a, time.Second)
	// A restart in between loses nothing either.
	saved, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	saved.running = a.inFlight
	a.st = saved
	for i := 0; i < 2*episodes && runNext(a, time.Minute); i++ {
	}
	for i := 1; i <= episodes; i++ {
		_, sub := episodePaths(i)
		want := 1
		if i == 1 || i == episodes { // cut off and tried again; the event
			want = 2
		}
		if checked[sub] != want {
			t.Fatalf("%s was checked %d times, want %d; %d subtitles checked in all; dropped %d", sub, checked[sub], want, len(checked), a.st.Dropped)
		}
	}
	if a.st.Dropped != 0 || len(a.st.Pending) != 0 {
		t.Errorf("dropped %d, %d still waiting; log:\n%.2000s", a.st.Dropped, len(a.st.Pending), log)
	}
}

// A title that HolyArrs or a folder kept from being read twice still gets
// its long check: what the time limit cuts off then is tried again by itself.
func TestTitleReadLateTriesEachSubtitle(t *testing.T) {
	a, log := showApp(t, 3, t.TempDir())
	a.retryWaits = []time.Duration{0, 0}
	checked := map[string]int{}
	a.check = func(ctx context.Context, c Candidate, _ Located) error {
		if len(checked) == 0 {
			<-ctx.Done()
		}
		checked[c.SubRel]++
		return ctx.Err()
	}
	a.st.push(Job{TitleID: 7, Manual: true, Tries: maxRetries})
	for i := 0; i < 20 && runNext(a, 300*time.Millisecond); i++ {
	}
	for i := 1; i <= 3; i++ {
		if _, sub := episodePaths(i); checked[sub] == 0 || i == 1 && checked[sub] != 2 {
			t.Errorf("%s was checked %d times; log:\n%s", sub, checked[sub], log)
		}
	}
	if s, _ := a.status.recent(); len(s) != 4 || strings.Contains(s[3].Note, "not tried again") {
		t.Errorf("status rows %+v", s)
	}
}

// HolyArrs failing at the turn down, as while it restarts, doesn't decide:
// the check is tried again, as for a sync. Its refusal does.
func TestTurnDownWhileHolyArrsFails(t *testing.T) {
	for status, again := range map[int]bool{http.StatusServiceUnavailable: true, http.StatusConflict: false} {
		r := misfitRig(t, halfway)
		r.k.turnDown, r.ft.turnDownErr = true, status
		err := r.run()
		if err == nil || !strings.Contains(err.Error(), "turning it down failed") {
			t.Fatalf("%d: %v", status, err)
		}
		if stoppedByLimit(context.Background(), err) != again {
			t.Errorf("%d: tried again %t, want %t: %v", status, !again, again, err)
		}
	}
}

// HolyArrs moves a title's videos to another Library folder first, and their
// subtitles once all of those are there. A check that starts or ends in
// between is tried again; the file's place decides nothing.
func TestTitleBeingMoved(t *testing.T) {
	a, log := showApp(t, 2, t.TempDir())
	from, to := a.folders[0].Path, t.TempDir()
	touch(t, filepath.Join(to, "Other/Other.mkv"))
	a.folders = append(a.folders, Folder{"more_shows", to})
	var checked []string
	a.check = func(_ context.Context, _ Candidate, loc Located) error {
		checked = append(checked, loc.Folder)
		return nil
	}
	video, sub := episodePaths(1)
	move := func(rel string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(to, "Show"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(from, rel), filepath.Join(to, rel)); err != nil {
			t.Fatal(err)
		}
	}
	move(video)
	one := Job{EventID: 5, TitleID: 7, Kind: "episode", FileID: 1, Path: sub}
	if again := a.runJob(context.Background(), one); len(again) != 1 || again[0] != one {
		t.Errorf("an event: tried again %+v; log:\n%s", again, log)
	}
	if again := a.runJob(context.Background(), Job{TitleID: 7, Manual: true}); len(again) != 1 || again[0].Path != sub {
		t.Errorf("a title: tried again %+v, want only %s", again, sub)
	}
	move(sub)
	if again := a.runJob(context.Background(), one); len(again) != 0 {
		t.Errorf("after the move: tried again %+v", again)
	}
	if fmt.Sprint(checked) != "[shows more_shows]" { // episode 2, then 1
		t.Errorf("checked in %v; log:\n%s", checked, log)
	}

	cues := film(21, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 2500), cues)
	r.av.onCall = func(int) error { os.Remove(r.loc.Sub); return nil } // moved during its check
	if err := r.run(); !stoppedByLimit(context.Background(), err) {
		t.Errorf("moved during its check: not tried again: %v", err)
	}
	if err := r.run(); !stoppedByLimit(context.Background(), err) {
		t.Errorf("moved as its check starts: not tried again: %v", err)
	}
	r.noSync(t)
}
