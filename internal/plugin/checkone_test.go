package plugin

import (
	"context"
	"strings"
	"testing"
	"time"
)

// oneRig is an app whose fake HolyArrs has title 7 with one video (file 70)
// and one subtitle (700).
func oneRig(t *testing.T, row SubRow) (*app, *fakeTitle, *time.Time) {
	t.Helper()
	ft := &fakeTitle{row: row}
	a, err := newApp(t.TempDir(), readySettings(), ft.server(t), nil, &syncBuf{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	a.clock = func() time.Time { return now }
	return a, ft, &now
}

func TestMenuList(t *testing.T) {
	ctx := context.Background()
	a, _, _ := oneRig(t, siteRow())
	l := a.menuList(ctx, 7)
	if l.Error != "" || len(l.Rows) != 1 {
		t.Fatalf("list: %+v", l)
	}
	// A movie's only video needs no label.
	if r := l.Rows[0]; r.ID != 700 || !r.OK || r.Label != "" || r.Video != "Film.mkv" || r.File != "Film.en.srt" || r.Language != "en" || r.Waits {
		t.Errorf("row: %+v", r)
	}
	// Queued: listed, but its button waits.
	a.st.Pending = []Job{{TitleID: 7, FileID: 70, Path: "Film/Film.en.srt", Manual: true}}
	if r := a.menuList(ctx, 7).Rows[0]; r.OK || r.Why != "queued or being checked" || !r.Waits {
		t.Errorf("queued row: %+v", r)
	}
	// The whole title queued: the same.
	a.st.Pending = []Job{{TitleID: 7, Manual: true}}
	if r := a.menuList(ctx, 7).Rows[0]; r.OK || r.Why != "queued or being checked" {
		t.Errorf("title queued: %+v", r)
	}
	// Queued from the page 4 minutes ago and done: waits out the 10 minutes.
	a.st.Pending = nil
	a.st.MenuSubQueued = map[int64]int64{700: a.clock().Add(-4 * time.Minute).UnixMilli()}
	if r := a.menuList(ctx, 7).Rows[0]; r.OK || !r.Waits || !strings.Contains(r.Why, "queued from this page 4 minutes ago") {
		t.Errorf("recently queued: %+v", r)
	}
	// Already synced once: listed with why.
	row := siteRow()
	row.Sync = map[string]any{"offset_ms": 900}
	a, _, _ = oneRig(t, row)
	if r := a.menuList(ctx, 7).Rows[0]; r.OK || r.Waits || r.Why != "its timing was already changed once" {
		t.Errorf("synced row: %+v", r)
	}
	// A file that was already beside the video.
	row = siteRow()
	row.Origin = "found"
	a, _, _ = oneRig(t, row)
	if r := a.menuList(ctx, 7).Rows[0]; r.OK || r.Waits || r.Why != "it was already beside the video, so HolyArrs didn't save it" {
		t.Errorf("found row: %+v", r)
	}
	// A title HolyArrs doesn't have.
	if l := a.menuList(ctx, 8); l.Error == "" || len(l.Rows) != 0 {
		t.Errorf("unknown title: %+v", l)
	}
}

// A show's rows are named by episode, and fall back to the video's file
// name when the episode list can't be read.
func TestMenuListShow(t *testing.T) {
	ctx := context.Background()
	a, ft, _ := oneRig(t, siteRow())
	ft.kind = "show"
	ft.episodes = []EpisodeInfo{{ID: 76, Season: 1, Episode: 3}, {ID: 77, Season: 1, Episode: 4, Name: "Undertow"}}
	// One Version: its name tells nothing apart, so it's left out.
	ft.version = "Main"
	if r := a.menuList(ctx, 7).Rows[0]; !r.OK || r.Label != "S01E04 · Undertow" || r.Video != "Film.mkv" || r.season != 1 || r.episode != 4 {
		t.Errorf("episode row: %+v", r)
	}
	ft.episodes = []EpisodeInfo{{ID: 77, Season: 2, Episode: 10}}
	if r := a.menuList(ctx, 7).Rows[0]; r.Label != "S02E10" {
		t.Errorf("no name: %+v", r)
	}
	// No episode match, one Version ("Main"): named by the video's file,
	// never left blank or "Main".
	ft.episodes = nil
	if r := a.menuList(ctx, 7).Rows[0]; !r.OK || r.Label != "Film.mkv" {
		t.Errorf("no episode, one Version: %+v", r)
	}
	// Not a movie or show, or not known which: nothing listed.
	for _, k := range []string{"artist", "fail"} {
		ft.kind = k
		if l := a.menuList(ctx, 7); l.Error == "" || len(l.Rows) != 0 {
			t.Errorf("%s: %+v", k, l)
		}
	}
}

func TestMenuCheckOne(t *testing.T) {
	ctx := context.Background()
	a, _, now := oneRig(t, siteRow())
	if got := a.menuCheckOne(ctx, 7, 700); got.State != "queued" {
		t.Fatalf("first: %+v", got)
	}
	want := Job{TitleID: 7, FileID: 70, Path: "Film/Film.en.srt", SubtitleID: 700, Manual: true}
	if len(a.st.Pending) != 1 || a.st.Pending[0] != want || a.st.Pending[0].wholeTitle() {
		t.Errorf("queued %+v, want %+v", a.st.Pending, want)
	}
	// Asked again within the gap: already, with when.
	*now = now.Add(3 * time.Minute)
	if got := a.menuCheckOne(ctx, 7, 700); got.State != "already" || !strings.Contains(got.Text, "3 minutes ago") {
		t.Errorf("again: %+v", got)
	}
	// After the gap but still queued: already, not queued twice.
	*now = now.Add(10 * time.Minute)
	if got := a.menuCheckOne(ctx, 7, 700); got.State != "already" || len(a.st.Pending) != 1 {
		t.Errorf("still queued: %+v, %d queued", got, len(a.st.Pending))
	}
	// A whole-title check waiting covers it too.
	a.st.Pending = []Job{{TitleID: 7, Manual: true}}
	*now = now.Add(11 * time.Minute)
	if got := a.menuCheckOne(ctx, 7, 700); got.State != "already" {
		t.Errorf("title queued: %+v", got)
	}
	// Running, though no longer waiting: already.
	a.st.Pending = nil
	a.inFlight[want] = true
	*now = now.Add(11 * time.Minute)
	if got := a.menuCheckOne(ctx, 7, 700); got.State != "already" {
		t.Errorf("running: %+v", got)
	}
	delete(a.inFlight, want)
	*now = now.Add(11 * time.Minute)
	if got := a.menuCheckOne(ctx, 7, 700); got.State != "queued" {
		t.Errorf("after: %+v", got)
	}
	// Gone, or not one that can be checked.
	if got := a.menuCheckOne(ctx, 7, 701); got.State != "unknown" || !strings.Contains(got.Text, "no such subtitle") {
		t.Errorf("unknown subtitle: %+v", got)
	}
	row := siteRow()
	made := madeTranscribed
	row.Made = &made
	b, _, _ := oneRig(t, row)
	if got := b.menuCheckOne(ctx, 7, 700); got.State != "unknown" || !strings.Contains(got.Text, "written from the audio") || len(b.st.Pending) != 0 {
		t.Errorf("written: %+v", got)
	}
	// Not a movie or show.
	c, ft, _ := oneRig(t, siteRow())
	ft.kind = "artist"
	if got := c.menuCheckOne(ctx, 7, 700); got.State != "unknown" || !strings.Contains(got.Text, "movie's or show's") || len(c.st.Pending) != 0 {
		t.Errorf("artist: %+v", got)
	}
	// Sync off.
	b.set.Sync = false
	if got := b.menuCheckOne(ctx, 7, 700); got.State != "off" {
		t.Errorf("sync off: %+v", got)
	}
}

// The hour's limit is shared with the whole-title button.
func TestMenuCheckOneLimit(t *testing.T) {
	ctx := context.Background()
	a, _, now := oneRig(t, siteRow())
	for i := range menuPerHour {
		a.st.MenuAsks = append(a.st.MenuAsks, now.Add(-time.Duration(i)*time.Minute).UnixMilli())
	}
	if got := a.menuCheckOne(ctx, 7, 700); got.State != "limited" || len(a.st.Pending) != 0 {
		t.Errorf("limit: %+v", got)
	}
	*now = now.Add(time.Hour)
	if got := a.menuCheckOne(ctx, 7, 700); got.State != "queued" {
		t.Errorf("an hour later: %+v", got)
	}
}

func TestCheckOnePageAsks(t *testing.T) {
	a, _, _ := oneRig(t, siteRow())
	ctx := context.Background()
	for path, want := range map[string]string{
		"check-list-7.js":  `whisperCheckList({"title":7,"rows":[{"id":700`,
		"check-7-700.js":   `whisperCheckOneAnswer({"subtitle":700,"state":"queued"`,
		"check-list-07.js": "",
		"check-7-0700.js":  "",
		"check-7-x.js":     "",
	} {
		f := a.pages.ask(ctx, path)
		switch {
		case want == "" && f.Status != 404:
			t.Errorf("%s: %d, want 404", path, f.Status)
		case want != "" && (f.Status != 200 || !strings.HasPrefix(string(f.Body), want)):
			t.Errorf("%s: %d %s", path, f.Status, f.Body)
		}
	}
	// The whole title's button is unchanged.
	if f := a.pages.ask(ctx, "check-7.js"); f.Status != 200 || !strings.HasPrefix(string(f.Body), "whisperCheckAnswer(") {
		t.Errorf("check-7.js: %d %s", f.Status, f.Body)
	}
}
