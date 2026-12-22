package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
	ctx, cancel := context.WithTimeout(context.Background(), limit)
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
			t.Fatalf("%s was checked %d times, want %d; %d subtitles checked in all", sub, checked[sub], want, len(checked))
		}
	}
	if len(a.st.Pending) != 0 {
		t.Errorf("%d still waiting; log:\n%.2000s", len(a.st.Pending), log)
	}
}
