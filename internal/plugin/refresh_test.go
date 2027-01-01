package plugin

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOfferKeyGen(t *testing.T) {
	k := offerKey{Track: 2, Lang: "en", Size: 1000, MTime: 1700000000}
	if k.String() != "v1:t2:en:1000:1700000000" || k.base() != k.String() {
		t.Errorf("v1: %s, base %s", k, k.base())
	}
	k.Gen = 3
	if k.String() != "v2:t2:en:1000:1700000000:g3" || k.base() != "v1:t2:en:1000:1700000000" {
		t.Errorf("v2: %s, base %s", k, k.base())
	}
	got, err := parseKey(k.String())
	if err != nil || got != k {
		t.Errorf("parse %s: %+v %v", k, got, err)
	}
	for _, bad := range []string{"v2:t2:en:1000:1700000000", "v2:t2:en:1000:1700000000:g0", "v1:t2:en:1000:1700000000:g1"} {
		if _, err := parseKey(bad); err == nil {
			t.Errorf("%s read as a key", bad)
		}
	}
}

func TestRefreshAction(t *testing.T) {
	for _, c := range []struct {
		e    indexEntry
		want string
	}{
		{indexEntry{Kind: "site", Score: 20, Sure: "high"}, "turn down"},
		{indexEntry{Kind: "written", Score: 39, Sure: "high"}, "write again"},
		{indexEntry{Kind: "site", Score: 40, Sure: "high"}, ""},
		{indexEntry{Kind: "site", Score: 10, Sure: "medium"}, ""},
		{indexEntry{Kind: "chosen", Score: 10, Sure: "high"}, ""},
		{indexEntry{Kind: "machine", Score: 10, Sure: "high"}, ""},
		{indexEntry{Kind: "site", Score: 10, Sure: "high", Outcome: "turned down"}, ""},
		{indexEntry{Kind: "written", Score: 10, Sure: "high", Outcome: "written again"}, ""},
		{indexEntry{Kind: "site", Score: 10, Sure: "high", Outcome: "failed"}, ""},
	} {
		if got := c.e.action(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.e, got, c.want)
		}
	}
}

// fingerprint is the SHA256 a report of the file p holds.
func fingerprint(t *testing.T, p string) string {
	t.Helper()
	_, sum, err := readSub(p)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sum)
}

// refreshRig is an app with one title (7), video (70) and subtitle (700) in
// a fake HolyArrs, their files, and a report scoring 20 for the subtitle.
func refreshRig(t *testing.T, set Settings, row SubRow, written bool) (*app, *fakeTitle) {
	t.Helper()
	ft := &fakeTitle{row: row}
	if written && set.ASRURL == "" {
		set.ASRURL, set.Transcribe = "http://whisper.test:9000", true
	}
	lib := t.TempDir()
	touch(t, filepath.Join(lib, "Film/Film.mkv"))
	writeSRT(t, filepath.Join(lib, "Film/Film.en.srt"), film(3, filmMs))
	a, err := newApp(t.TempDir(), set, ft.server(t), []Folder{{"movies", lib}}, &syncBuf{})
	if err != nil {
		t.Fatal(err)
	}
	sum := fingerprint(t, filepath.Join(lib, "Film/Film.en.srt"))
	a.clock = func() time.Time { return time.Unix(1_800_000_000, 0) }
	a.queue.probe = func(context.Context) error { return nil } // the server answers
	// Of equal scores the newest goes first, by the second: one time for all.
	saved := time.Now()
	a.reports.now = func() time.Time { return saved }
	if written {
		a.reports.putWrite(&writeReport{FileID: 70, TitleID: 7, SubtitleID: 700, SHA256: sum, File: "Film.mkv", Language: "en", DurationMs: 3_600_000,
			Chunks: make([]writeChunk, 40), Counts: map[string]int{"run-on": 50, "lowercase": 50, "stretched": 50},
			Ref: &writeRef{Dropouts: make([]int64, 20)}})
	} else {
		rep := scoreRep("words", repeat(12, -2500)...)
		rep.SubtitleID, rep.TitleID, rep.FileID, rep.File, rep.Language, rep.Kind, rep.Outcome = 700, 7, 70, "Film.en.srt", "en", "site", "left alone"
		rep.LinesMeasured = 300 // none within a second: 20 off, score 20
		rep.SHA256 = sum
		rep.Video, _ = stampOf(filepath.Join(lib, "Film/Film.mkv"))
		a.reports.put(rep)
	}
	return a, ft
}

func siteRow() SubRow {
	rel, key := "Film/Film.en.srt", "site-key"
	return SubRow{ID: 700, FileID: 70, Language: "en", Place: "beside", RelativePath: &rel, Origin: "fetched", State: "present", SiteKey: &key}
}

func TestRefreshTurnDown(t *testing.T) {
	ctx := context.Background()
	a, ft := refreshRig(t, Settings{}, siteRow(), false)
	if ans := a.refresh(ctx, "700"); ans.State != "off" {
		t.Errorf("setting off: %+v", ans)
	}
	a.set.RefreshList, a.set.CheckOnly = true, true
	if ans := a.refresh(ctx, "700"); ans.State != "would" || !strings.Contains(ans.Text, "would turn down Film.en.srt") || len(ft.turnDowns) != 0 {
		t.Errorf("check only: %+v, %d turned down", ans, len(ft.turnDowns))
	}
	a.set.CheckOnly = false
	ans := a.refresh(ctx, "all")
	if ans.State != "done" || len(ft.turnDowns) != 1 || !strings.Contains(ft.turnDowns[0], "fit score 20 of 100") {
		t.Fatalf("turn down: %+v, %v", ans, ft.turnDowns)
	}
	// Its status row names the video, so the page can label it.
	if s, _ := a.status.recent(); len(s) == 0 || s[len(s)-1].FileID != 70 && s[0].FileID != 70 {
		t.Errorf("status rows: %+v", s)
	}
	if l, _ := a.reports.refreshList(10); len(l) != 0 {
		t.Errorf("still listed: %+v", l)
	}
	if s, _ := a.status.recent(); len(s) != 1 || s[0].Outcome != "turned down" {
		t.Errorf("status: %+v", s)
	}
	if len(a.st.RefreshActs) != 1 {
		t.Errorf("%d actions counted", len(a.st.RefreshActs))
	}
	// Read back from the files, it stays off the list.
	if l, _ := newReportStore(a.dataDir, t.Logf).refreshList(10); len(l) != 0 {
		t.Errorf("listed again after a restart: %+v", l)
	}
	if ans := a.refresh(ctx, "700"); ans.State != "refused" || len(ft.turnDowns) != 1 {
		t.Errorf("again: %+v", ans)
	}
}

// HolyArrs waits 10 s for the answer: once it has been slow, no further
// subtitle is started, and the page says so.
func TestRefreshStopsInTime(t *testing.T) {
	for _, c := range []struct {
		perCall time.Duration
		last    int64
		want    string
	}{{0, 702, "2 subtitles were replaced or removed since the check and left the list."}, {refreshStart, 702, "so 2 more weren't started; press again for them."}, {refreshStart, 701, "so 1 more wasn't started; press again for it."}} {
		a, ft := refreshRig(t, Settings{RefreshList: true}, siteRow(), false)
		for id := int64(701); id <= c.last; id++ { // no longer there
			rep := scoreRep("words", repeat(12, -2500)...)
			rep.SubtitleID, rep.TitleID, rep.FileID, rep.File, rep.Language, rep.Kind, rep.Outcome = id, id, id-630, "Film.en.srt", "en", "site", "left alone"
			rep.LinesMeasured = 300
			rep.SHA256, rep.Video = "a file", fileStamp{Size: 1, ModMs: 1}
			a.reports.put(rep)
		}
		at := a.clock()
		a.clock = func() time.Time { at = at.Add(c.perCall); return at }
		ans := a.refresh(context.Background(), "all")
		if strings.Count(ans.Text, "Film.en.srt") != 1 || !strings.Contains(ans.Text, c.want) || len(ft.turnDowns) > 1 {
			t.Errorf("%v a call: %+v", c.perCall, ans)
		}
	}
}

// goneReport is a report scoring 0 of a subtitle of title that HolyArrs no
// longer has.
func goneReport(a *app, id, title int64) {
	rep := scoreRep("words", repeat(12, -4000)...)
	rep.SubtitleID, rep.TitleID, rep.FileID, rep.File, rep.Language, rep.Kind, rep.Outcome = id, title, id-630, fmt.Sprintf("Old %d.en.srt", id), "en", "site", "left alone"
	rep.Fit = &reportFit{Judged: true, Flags: []string{integNoMatch}, Speech: 20}
	a.reports.put(rep)
}

// Subtitles that are gone since their check don't keep a press from the
// lowest that is still there, and leave the list, also after a restart. A
// title that is gone takes its subtitles with it.
func TestRefreshPastGone(t *testing.T) {
	a, ft := refreshRig(t, Settings{RefreshList: true}, siteRow(), false)
	for id := int64(801); id <= 804; id++ {
		goneReport(a, id, 7)
	}
	goneReport(a, 805, 404)
	ans := a.refresh(context.Background(), "all")
	if ans.State != "done" || len(ft.turnDowns) != 1 || !strings.Contains(ans.Text, "Turned down Film.en.srt") || !strings.Contains(ans.Text, "5 subtitles were replaced or removed") {
		t.Errorf("%+v, turned down %v", ans, ft.turnDowns)
	}
	for _, s := range []*reportStore{a.reports, newReportStore(a.dataDir, t.Logf)} {
		if l, n := s.refreshList(10); n != 0 {
			t.Errorf("still listed: %+v", l)
		}
	}
	// Only gone ones left: refused, and said why.
	goneReport(a, 806, 7)
	if ans := a.refresh(context.Background(), "all"); ans.State != "refused" || !strings.Contains(ans.Text, "1 subtitle was replaced or removed") {
		t.Errorf("only gone ones: %+v", ans)
	}
	// HolyArrs failing says nothing about what is there.
	goneReport(a, 807, 7)
	ft.filesFail = true
	if ans := a.refresh(context.Background(), "all"); ans.State != "failed" {
		t.Errorf("HolyArrs failing: %+v", ans)
	}
	if _, n := a.reports.refreshList(10); n != 1 {
		t.Errorf("%d listed after HolyArrs failed, want 1", n)
	}
}

// A subtitle that matched little of the speech in 2.1.4 or before may be a
// right one that follows the original: its old score has no button and turns
// nothing down until it is checked again. One that matched but is late keeps
// its score.
func TestRefreshOldScore(t *testing.T) {
	for name, tc := range map[string]struct {
		fit   reportFit
		stays bool
	}{
		"nothing matched":        {fit: reportFit{Judged: true, Match: 0.02, Speech: 20, Flags: []string{integNoMatch}}},
		"a fifth matched":        {fit: reportFit{Judged: true, Match: 0.2, Speech: 20}},
		"most matched, but late": {fit: reportFit{Judged: true, Match: 0.8, Speech: 20}, stays: true},
		"the fit wasn't judged":  {stays: true},
	} {
		a, ft := refreshRig(t, Settings{RefreshList: true}, siteRow(), false)
		rep, _ := a.reports.get(700)
		rep.Fit = &tc.fit
		a.reports.put(rep)
		if _, n := a.reports.refreshList(10); n != 1 {
			t.Fatalf("%s: checked now, %d listed", name, n)
		}
		// As 2.1.4 left it: the same report and index under its version.
		dir := filepath.Dir(a.reports.dir)
		for _, f := range []string{filepath.Join(a.reports.dir, "700.json"), filepath.Join(dir, reportIndexName)} {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			now := []byte(fmt.Sprintf(`"version":%d`, scoreVersion))
			if !bytes.Contains(b, now) {
				t.Fatalf("%s has no version: %s", f, b)
			}
			if err := os.WriteFile(f, bytes.ReplaceAll(b, now, []byte(`"version":4`)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		a.reports = newReportStore(a.dataDir, t.Logf)
		ans := a.refresh(context.Background(), "all")
		if done := ans.State == "done" && len(ft.turnDowns) == 1; done != tc.stays {
			t.Errorf("%s: %+v, turned down %v", name, ans, ft.turnDowns)
		}
		if rep, _ := a.reports.get(700); !tc.stays && (rep.Score.Sure != "none" || !strings.Contains(rep.Score.Why, "Check it again")) {
			t.Errorf("%s: score %+v", name, rep.Score)
		}
	}
}

// Older reports, which don't say what the files held, score lower than one
// checked now, and HolyArrs is slow: that one still gets its turn at the first
// press. The older ones are named without a question each, and one of them that
// is gone leaves the list when there is time to ask.
func TestRefreshPastOlderReports(t *testing.T) {
	for _, c := range []struct {
		perCall     time.Duration
		least, most int // of the older ones, still listed
	}{{0, 0, 0}, {200 * time.Millisecond, 1, 39}, {refreshStart, 40, 40}} {
		a, ft := refreshRig(t, Settings{RefreshList: true}, siteRow(), false)
		for id := int64(901); id <= 940; id++ {
			goneReport(a, id, id) // each of another title, all gone
		}
		at := a.clock()
		a.clock = func() time.Time { at = at.Add(c.perCall); return at }
		ans := a.refresh(context.Background(), "all")
		if ans.State != "done" || len(ft.turnDowns) != 1 || !strings.Contains(ans.Text, "Turned down Film.en.srt") || strings.Contains(ans.Text, "press again") {
			t.Errorf("%v a call: %+v, %d turned down", c.perCall, ans, len(ft.turnDowns))
		}
		if slow := strings.Contains(ans.Text, "Check it again first") && strings.Contains(ans.Text, "more were left as they are too"); slow != (c.least > 0) {
			t.Errorf("%v a call: %+v", c.perCall, ans)
		}
		if _, n := a.reports.refreshList(100); n < c.least || n > c.most {
			t.Errorf("%v a call: %d still listed, want %d to %d", c.perCall, n, c.least, c.most)
		}
	}
}

// Subtitles that only HolyArrs's answer and their files rule out, such as ones
// another program changed, or that it fails to turn down every time, score lower
// than one that can be refreshed, and HolyArrs is slow: the next press goes on
// with the ones after them.
func TestRefreshGoesOnAfterRefused(t *testing.T) {
	for want, n := range map[string]int64{"its file changed since its check": 40, "turning it down: ": 3} {
		a, ft := refreshRig(t, Settings{RefreshList: true}, siteRow(), false)
		lib := a.folders[0].Path
		for id := int64(901); id < 901+n; id++ {
			dir := fmt.Sprintf("Film %d", id)
			row, sub := siteRow(), dir+"/Film.en.srt"
			row.ID, row.FileID, row.RelativePath = id, id-630, &sub
			ft.extra = append(ft.extra, FileView{FileID: id - 630, RelativePath: dir + "/Film.mkv", Subtitles: []SubRow{row}})
			touch(t, filepath.Join(lib, dir, "Film.mkv"))
			writeSRT(t, filepath.Join(lib, sub), film(4, filmMs))
			goneReport(a, id, 7)
			rep, _ := a.reports.get(id)
			rep.SHA256, rep.Video = "another text", fileStamp{Size: 1, ModMs: 1}
			if n == 3 { // as checked, but the fake HolyArrs turns down only 700
				rep.SHA256 = fingerprint(t, filepath.Join(lib, sub))
				rep.Video, _ = stampOf(filepath.Join(lib, dir, "Film.mkv"))
			}
			a.reports.put(rep)
		}
		at := a.clock()
		a.clock = func() time.Time { at = at.Add(200 * time.Millisecond); return at }
		for press := 1; press <= 2; press++ {
			ans := a.refresh(context.Background(), "all")
			if done := len(ft.turnDowns) == 1; done != (press == 2) || !done && !strings.Contains(ans.Text, want) {
				t.Fatalf("%s, press %d: %+v", want, press, ans)
			}
		}
		// None is left out for good.
		if ans := a.refresh(context.Background(), "all"); !strings.Contains(ans.Text, want) {
			t.Errorf("%s, only those left: %+v", want, ans)
		}
	}
}

// One answer tells what is gone of a whole title: no other of its rows is asked
// for, so they leave the list at once, however slow HolyArrs is.
func TestRefreshGoneOfOneTitle(t *testing.T) {
	for _, perCall := range []time.Duration{0, refreshStart} {
		a, ft := refreshRig(t, Settings{RefreshList: true}, siteRow(), false)
		for id := int64(901); id <= 940; id++ {
			goneReport(a, id, 7)
		}
		at := a.clock()
		a.clock = func() time.Time { at = at.Add(perCall); return at }
		ans := a.refresh(context.Background(), "all")
		if ans.State != "done" || len(ft.turnDowns) != 1 || !strings.Contains(ans.Text, "40 subtitles were replaced or removed") || strings.Contains(ans.Text, "Check it again") || strings.Contains(ans.Text, "slow") {
			t.Errorf("%v a call: %+v, %d turned down", perCall, ans, len(ft.turnDowns))
		}
		if n := ft.gets.Load(); n != 1 {
			t.Errorf("%v a call: the title was read %d times, want once", perCall, n)
		}
		if l, n := a.reports.refreshList(100); n != 0 {
			t.Errorf("%v a call: still listed: %+v", perCall, l)
		}
	}
}

// Subtitles that can't be refreshed don't take the turns of those that can.
func TestRefreshPastRefused(t *testing.T) {
	a, ft := refreshRig(t, Settings{RefreshList: true}, siteRow(), false)
	for id := int64(901); id <= 905; id++ {
		goneReport(a, id, 7)
		rep, _ := a.reports.get(id)
		rep.TitleID = 0 // HolyArrs was never seen saving it
		a.reports.put(rep)
	}
	ans := a.refresh(context.Background(), "all")
	if ans.State != "done" || len(ft.turnDowns) != 1 || !strings.Contains(ans.Text, "2 more were left as they are too") {
		t.Errorf("%+v, turned down %v", ans, ft.turnDowns)
	}
	if ans := a.refresh(context.Background(), "all"); ans.State != "refused" || len(ft.turnDowns) != 1 {
		t.Errorf("only those left: %+v", ans)
	}
	// Where HolyArrs failed on one, one that is refused doesn't hide it.
	a, ft = refreshRig(t, Settings{RefreshList: true}, siteRow(), false)
	goneReport(a, 901, 7)
	rep, _ := a.reports.get(901)
	rep.TitleID = 0
	a.reports.put(rep)
	ft.filesFail = true
	if ans := a.refresh(context.Background(), "all"); ans.State != "failed" || len(ft.turnDowns) != 0 {
		t.Errorf("one failed, one refused: %+v", ans)
	}
}

// Whatever HolyArrs does next with the title takes a replaced subtitle off
// the list, though the new one is trusted and not checked. One that is back,
// as after an undone sync, is listed again.
func TestReplacedLeavesList(t *testing.T) {
	score := 99
	row := siteRow()
	row.ID, row.Score = 705, &score
	a, ft := refreshRig(t, Settings{RefreshList: true, ThresholdMovies: 86, ThresholdMovies14: 97}, row, false)
	a.check = func(context.Context, Candidate, Located) error { t.Error("checked"); return nil }
	job := Job{EventID: 5, TitleID: 7, Kind: "movie", FileID: 70, Path: "Film/Film.en.srt"}
	if _, n := a.reports.refreshList(10); n != 1 {
		t.Fatalf("%d listed at first", n)
	}
	a.runJob(context.Background(), job)
	if l, n := a.reports.refreshList(10); n != 0 {
		t.Errorf("still listed: %+v", l)
	}
	ft.row.ID = 700
	a.runJob(context.Background(), job)
	if _, n := a.reports.refreshList(10); n != 1 {
		t.Errorf("%d listed with the subtitle back, want 1", n)
	}
}

func TestRefreshRefusals(t *testing.T) {
	ctx := context.Background()
	on := Settings{RefreshList: true}
	// Replaced since its check: another id now.
	row := siteRow()
	row.ID = 705
	a, ft := refreshRig(t, on, row, false)
	if ans := a.refresh(ctx, "700"); ans.State != "refused" || !strings.Contains(ans.Text, "replaced or removed") || len(ft.turnDowns) != 0 {
		t.Errorf("replaced: %+v", ans)
	}
	// Chosen by hand, though the report said a site's.
	row = siteRow()
	row.Origin = "by_hand"
	a, ft = refreshRig(t, on, row, false)
	if ans := a.refresh(ctx, "700"); ans.State != "refused" || len(ft.turnDowns) != 0 {
		t.Errorf("by hand: %+v", ans)
	}
	// The day's limit, kept in the state.
	a, ft = refreshRig(t, on, siteRow(), false)
	for i := range refreshPerDay {
		a.st.RefreshActs = append(a.st.RefreshActs, a.clock().Add(-time.Duration(i)*time.Hour).UnixMilli())
	}
	if ans := a.refresh(ctx, "700"); ans.State != "limited" || len(ft.turnDowns) != 0 {
		t.Errorf("limit: %+v", ans)
	}
	a.st.RefreshActs[0] = a.clock().Add(-25 * time.Hour).UnixMilli() // one falls out of the 24 hours
	a.st.RefreshActs[1] = a.clock().Add(time.Hour).UnixMilli()       // and one ahead of the clock isn't counted
	if ans := a.refresh(ctx, "700"); ans.State != "done" || len(ft.turnDowns) != 1 || len(a.st.RefreshActs) != refreshPerDay-1 {
		t.Errorf("after a day: %+v, %d counted", ans, len(a.st.RefreshActs))
	}
	// HolyArrs refuses the turn-down: failed, nothing counted.
	a, ft = refreshRig(t, on, siteRow(), false)
	ft.turnDownErr = 409
	if ans := a.refresh(ctx, "700"); ans.State != "failed" || len(a.st.RefreshActs) != 0 {
		t.Errorf("refused by HolyArrs: %+v", ans)
	}
}

// A subtitle HolyArrs synced since has a new id, but its report is still
// filed under the one it was checked by: the row links to that.
func TestRefreshRowLinksReport(t *testing.T) {
	a, ft := refreshRig(t, Settings{RefreshList: true}, siteRow(), false)
	rep, _ := a.reports.get(700)
	rep.SubtitleID, rep.NowID = 690, 700
	a.reports.put(rep)
	a.reports.remove(700)
	if ans := a.refresh(context.Background(), "690"); ans.State != "done" || len(ft.turnDowns) != 1 {
		t.Fatalf("answer %+v", ans)
	}
	if d := a.statusData().(statusData); len(d.Syncs) != 1 || d.Syncs[0].SubtitleID != 690 {
		t.Errorf("rows %+v, want one linking to 690", d.Syncs)
	}
}

// The second press on a button, or one on a page opened before, says what
// became of the subtitle, not that it couldn't be refreshed.
func TestRefreshPressedTwice(t *testing.T) {
	ctx := context.Background()
	made, key := madeTranscribed, "v1:t2:en:1000:1700000000"
	for _, c := range []struct {
		key, want string
		written   bool
	}{{"700", "Film.en.srt (en) was already turned down", false}, {"w70-en", "Film.mkv (en) was already turned down to be written again", true}} {
		row := siteRow()
		if c.written {
			row.Made, row.SiteKey = &made, &key
		}
		a, ft := refreshRig(t, Settings{RefreshList: true}, row, c.written)
		first, second := a.refresh(ctx, c.key), a.refresh(ctx, c.key)
		if first.State != "done" || second.State != "refused" || !strings.Contains(second.Text, c.want) || len(ft.turnDowns) != 1 {
			t.Errorf("%s: %+v, then %+v", c.key, first, second)
		}
	}
}

// The answer goes to the page as it is: the error of a call that HolyArrs
// didn't answer holds the address the plugin reaches it at.
func TestRefreshAnswerNoAddress(t *testing.T) {
	a, _ := refreshRig(t, Settings{RefreshList: true}, siteRow(), false)
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	a.ha.Base = gone.URL
	ans := a.refresh(context.Background(), "700")
	if ans.State != "failed" || !strings.Contains(ans.Text, "HolyArrs can't be reached") || strings.Contains(ans.Text, "127.0.0.1") {
		t.Errorf("answer %+v", ans)
	}
}

// A subtitle whose file changed since its check stays: a person repaired it
// or put another in its place, and its row in HolyArrs is the same. A report
// an older version saved has no fingerprint: a site's subtitle is to be
// checked again first, a written one, never checked again, goes by the
// file's time.
func TestRefreshAfterHandEdit(t *testing.T) {
	made, key := madeTranscribed, "v1:t2:en:1000:1700000000"
	for _, c := range []struct {
		name    string
		written bool
		old     bool          // the report has no fingerprint
		edit    bool          // the file holds something else now
		ago     time.Duration // the file's time before HolyArrs's save
		want    string        // in the answer; "" when it is refreshed
	}{
		{"as checked", false, false, false, time.Second, ""},
		{"repaired", false, false, true, -time.Hour, "its file changed since its check"},
		{"another copied over it", false, false, true, 1000 * time.Hour, "its file changed since its check"},
		{"old report", false, true, false, time.Second, "Check it again first"},
		{"written, as saved", true, false, false, time.Second, ""},
		{"written, repaired", true, false, true, time.Second, "its file changed since its check"},
		{"written, old report", true, true, false, time.Second, ""},
		{"written, old report, repaired before it", true, true, true, 2 * time.Minute, "its file changed since its check"},
		{"written, old report, repaired", true, true, true, -time.Hour, "its file changed since its check"},
		{"written, old report, another copied over it", true, true, true, 1000 * time.Hour, "its file changed since its check"},
	} {
		row := siteRow()
		saved := time.Now()
		if row.SavedAt = &saved; c.written {
			row.Made, row.SiteKey = &made, &key
		}
		a, ft := refreshRig(t, Settings{RefreshList: true}, row, c.written)
		if c.old && c.written {
			rep, _ := a.reports.getWrite(70, "en")
			rep.SHA256 = ""
			a.reports.putWrite(rep)
		} else if c.old {
			rep, _ := a.reports.get(700)
			rep.SHA256 = ""
			a.reports.put(rep)
		}
		sub := filepath.Join(a.folders[0].Path, "Film/Film.en.srt")
		if c.edit {
			writeSRT(t, sub, film(4, filmMs))
		}
		at := saved.Add(-c.ago)
		if err := os.Chtimes(sub, at, at); err != nil {
			t.Fatal(err)
		}
		ans := a.refresh(context.Background(), "all")
		if refused := ans.State == "refused" && len(ft.turnDowns) == 0; refused != (c.want != "") || !strings.Contains(ans.Text, c.want) {
			t.Errorf("%s: %+v, %d turned down", c.name, ans, len(ft.turnDowns))
		}
	}
	// The same subtitle beside another cut may fit it. One this plugin wrote
	// is written again from that cut's audio.
	for _, written := range []bool{false, true} {
		row := siteRow()
		if written {
			row.Made, row.SiteKey = &made, &key
		}
		a, ft := refreshRig(t, Settings{RefreshList: true}, row, written)
		if err := os.WriteFile(filepath.Join(a.folders[0].Path, "Film/Film.mkv"), []byte("another cut"), 0o644); err != nil {
			t.Fatal(err)
		}
		ans := a.refresh(context.Background(), "all")
		if written && len(ft.turnDowns) != 1 || !written && (ans.State != "refused" || !strings.Contains(ans.Text, "its video changed since its check") || len(ft.turnDowns) != 0) {
			t.Errorf("another video, written %v: %+v, %d turned down", written, ans, len(ft.turnDowns))
		}
	}
	// Another video has the same file: turned down, it would be gone from both.
	row := siteRow()
	row.Made, row.SiteKey = &made, &key
	a, ft := refreshRig(t, Settings{RefreshList: true}, row, true)
	for _, other := range []FileView{sharedFile(row), {FileID: 71, RelativePath: "Film/film.mp4"}} {
		ft.extra = []FileView{other}
		if ans := a.refresh(context.Background(), "all"); ans.State != "refused" || !strings.Contains(ans.Text, "another video has the same subtitle file") || len(ft.turnDowns) != 0 || a.gen(key) != 0 {
			t.Errorf("a written one, shared: %+v, gen %d", ans, a.gen(key))
		}
	}
	a, ft = refreshRig(t, Settings{RefreshList: true}, siteRow(), false)
	ft.extra = []FileView{sharedFile(siteRow())}
	if ans := a.refresh(context.Background(), "700"); ans.State != "refused" || !strings.Contains(ans.Text, "another video has the same subtitle file") || len(ft.turnDowns) != 0 {
		t.Errorf("a shared file: %+v", ans)
	}
	// HolyArrs never looked at the other video's subtitles.
	ft.extra = []FileView{{FileID: 71, RelativePath: "Film/film.mp4"}}
	if ans := a.refresh(context.Background(), "700"); ans.State != "refused" || len(ft.turnDowns) != 0 {
		t.Errorf("a shared file without a row: %+v", ans)
	}
	// It lies in another Library folder, with a file of its own there.
	for version, state := range map[int64]string{0: "refused", 2: "done"} {
		a, ft = refreshRig(t, Settings{RefreshList: true}, siteRow(), false)
		other := sharedFile(siteRow())
		other.VersionID = version
		ft.extra = []FileView{other}
		a.folders = append(a.folders, otherFolder(t, other))
		if ans := a.refresh(context.Background(), "700"); ans.State != state || len(ft.turnDowns) != int(version/2) || len(ft.other) != 0 {
			t.Errorf("in another folder, Version %d: %+v, %v", version, ans, ft.other)
		}
	}
	// Checked again between the press and its turn, and that check failed: its
	// report has the files' stamps of now, but it judged nothing.
	a, ft = refreshRig(t, Settings{RefreshList: true}, siteRow(), false)
	e, _ := a.reports.entry("700.json")
	newer, _ := a.reports.get(700)
	newer.Outcome = "failed"
	a.reports.put(newer)
	if _, err := a.refreshOne(context.Background(), e); !errors.Is(err, errRefreshRefused) || !strings.Contains(err.Error(), "checked again just now") || len(ft.turnDowns) != 0 {
		t.Errorf("checked again meanwhile: %v", err)
	}
	// One that may only run at another speed.
	for _, key := range []string{"700", "all"} {
		a, ft = refreshRig(t, Settings{RefreshList: true}, siteRow(), false)
		rep, _ := a.reports.get(700)
		rep.MaybeSpeed = speedMaybe
		a.reports.put(rep)
		if ans := a.refresh(context.Background(), key); ans.State != "refused" || !strings.Contains(ans.Text, "it may run at another speed than the video") || len(ft.turnDowns) != 0 {
			t.Errorf("another speed: %+v, %d turned down", ans, len(ft.turnDowns))
		}
	}
	// One whose sync was held back for a video of another length, which has a
	// file of its own by now.
	for _, key := range []string{"700", "all"} {
		a, ft = refreshRig(t, Settings{RefreshList: true}, siteRow(), false)
		rep, _ := a.reports.get(700)
		rep.Unsent = &unsentFix{Why: unsentShared, Ms: 2500}
		a.reports.put(rep)
		if ans := a.refresh(context.Background(), key); ans.State != "refused" || !strings.Contains(ans.Text, "it only needed a sync") || len(ft.turnDowns) != 0 {
			t.Errorf("a sync held back: %+v, %d turned down", ans, len(ft.turnDowns))
		}
	}
	// One checked by what was heard for another, and one whose video couldn't be
	// looked at then.
	for want, change := range map[string]func(*syncReport){
		"checked by what was heard of its video earlier. Check it again first": func(r *syncReport) { r.Kept = true },
		"size and time couldn't be read when it was checked":                   func(r *syncReport) { r.Rules, r.Video = checkRules, fileStamp{} },
	} {
		for _, key := range []string{"700", "all"} {
			a, ft = refreshRig(t, Settings{RefreshList: true}, siteRow(), false)
			rep, _ := a.reports.get(700)
			change(rep)
			a.reports.put(rep)
			if ans := a.refresh(context.Background(), key); ans.State != "refused" || !strings.Contains(ans.Text, want) || len(ft.turnDowns) != 0 {
				t.Errorf("%s: %+v, %d turned down", want, ans, len(ft.turnDowns))
			}
		}
	}
	// An earlier version didn't note the video.
	a, ft = refreshRig(t, Settings{RefreshList: true}, siteRow(), false)
	rep, _ := a.reports.get(700)
	rep.Video = fileStamp{}
	a.reports.put(rep)
	if ans := a.refresh(context.Background(), "700"); ans.State != "refused" || !strings.Contains(ans.Text, "Check it again first") || len(ft.turnDowns) != 0 {
		t.Errorf("no video noted: %+v", ans)
	}
	// Its folder is away: nobody can tell, so it stays.
	a, ft = refreshRig(t, Settings{RefreshList: true}, siteRow(), false)
	a.folders = []Folder{{"movies", t.TempDir()}}
	if ans := a.refresh(context.Background(), "700"); ans.State != "refused" || !strings.Contains(ans.Text, "can't be read") || len(ft.turnDowns) != 0 {
		t.Errorf("folder away: %+v", ans)
	}
}

// A check's report holds the fingerprint of the file it read, and after a
// sync that of the file HolyArrs wrote.
func TestReportFingerprint(t *testing.T) {
	cues := film(21, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 2500), cues)
	before := fingerprint(t, r.loc.Sub)
	for _, only := range []bool{true, false} {
		r.k.checkOnly = only
		r.ft.syncing = func() { writeSRT(t, r.loc.Sub, film(4, filmMs)) }
		out := &syncOutcome{}
		if err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc); err != nil {
			t.Fatal(err)
		}
		now := fingerprint(t, r.loc.Sub)
		if out.Report.SHA256 != now || only != (now == before) {
			t.Errorf("check only %v: fingerprint %q, the file's %q, before %q", only, out.Report.SHA256, now, before)
		}
	}
}

func TestRefreshWriteAgain(t *testing.T) {
	ctx := context.Background()
	row := siteRow()
	made, key := madeTranscribed, "v1:t2:en:1000:1700000000"
	row.Made, row.SiteKey = &made, &key
	a, ft := refreshRig(t, Settings{RefreshList: true}, row, true)
	ans := a.refresh(ctx, "w70-en")
	if ans.State != "done" || len(ft.turnDowns) != 1 || a.gen(key) != 1 {
		t.Fatalf("write again: %+v, gen %d", ans, a.gen(key))
	}
	// The next search offers generation 1, and a later write again 2.
	s := &searcher{gen: a.gen}
	k := offerKey{Track: 2, Lang: "en", Size: 1000, MTime: 1700000000}
	k.Gen = s.gen(k.base())
	if k.String() != "v2:t2:en:1000:1700000000:g1" {
		t.Errorf("offered %s", k)
	}
	// A turn-down HolyArrs refuses puts the generation back.
	a, ft = refreshRig(t, Settings{RefreshList: true}, row, true)
	ft.turnDownErr = 409
	if ans := a.refresh(ctx, "w70-en"); ans.State != "failed" || a.gen(key) != 0 {
		t.Errorf("refused: %+v, gen %d", ans, a.gen(key))
	}
	// One whose answer was lost may have been done: the old key stays spent.
	a, ft = refreshRig(t, Settings{RefreshList: true}, row, true)
	ft.turnDownErr = 502
	if ans := a.refresh(ctx, "w70-en"); ans.State != "failed" || a.gen(key) != 1 {
		t.Errorf("no answer: %+v, gen %d", ans, a.gen(key))
	}
	// Not saved by HolyArrs yet: no ids, nothing done.
	a, ft = refreshRig(t, Settings{RefreshList: true}, row, true)
	rep, _ := a.reports.getWrite(70, "en")
	rep.TitleID, rep.SubtitleID = 0, 0
	a.reports.putWrite(rep)
	if ans := a.refresh(ctx, "w70-en"); ans.State != "refused" || len(ft.turnDowns) != 0 {
		t.Errorf("not saved: %+v", ans)
	}
}

// Write again leaves a subtitle where nothing new would be written (writing
// is off), or a person chose it or changed its timing.
func TestWriteAgainGuards(t *testing.T) {
	made, key := madeTranscribed, "v1:t2:en:1000:1700000000"
	for name, c := range map[string]struct {
		set    Settings
		change func(*SubRow)
		button string
	}{
		"writing off":   {Settings{RefreshList: true, ASRURL: "http://whisper.test:9000"}, func(*SubRow) {}, ""},
		"chosen":        {Settings{RefreshList: true}, func(r *SubRow) { r.Origin = "by_hand" }, "write again"},
		"timed by hand": {Settings{RefreshList: true}, func(r *SubRow) { r.Sync = map[string]any{"offset_ms": 400.0} }, "write again"},
	} {
		row := siteRow()
		row.Made, row.SiteKey = &made, &key
		c.change(&row)
		a, ft := refreshRig(t, c.set, row, true)
		if d := a.statusData().(statusData); len(d.Refresh) != 1 || d.Refresh[0].Action != c.button {
			t.Errorf("%s: listed %+v, want button %q", name, d.Refresh, c.button)
		}
		for _, k := range []string{"w70-en", "all"} {
			if ans := a.refresh(context.Background(), k); ans.State != "refused" || len(ft.turnDowns) != 0 || a.gen(key) != 0 {
				t.Errorf("%s, %s: %+v after %d turn-downs", name, k, ans, len(ft.turnDowns))
			}
		}
	}
}

// With the Whisper server away nothing could take the place of the subtitle,
// so Write again leaves it. The page asks the server itself: with no upload
// waiting, nothing else notices that it went away or came back.
func TestWriteAgainServerAway(t *testing.T) {
	made, key := madeTranscribed, "v1:t2:en:1000:1700000000"
	row := siteRow()
	row.Made, row.SiteKey = &made, &key
	a, ft := refreshRig(t, Settings{RefreshList: true}, row, true)
	answer := errASRDown
	a.queue.probe = func(context.Context) error { return answer }
	for _, known := range []bool{false, true} {
		if known {
			a.queue.wentDown(errASRDown)
		}
		if ans := a.refresh(context.Background(), "w70-en"); ans.State != "refused" || !strings.Contains(ans.Text, "the Whisper server can't be reached") || len(ft.turnDowns) != 0 || a.gen(key) != 0 {
			t.Errorf("away, known %v: %+v, %d turned down, gen %d", known, ans, len(ft.turnDowns), a.gen(key))
		}
	}
	answer = nil
	if ans := a.refresh(context.Background(), "w70-en"); ans.State != "done" || len(ft.turnDowns) != 1 {
		t.Errorf("back: %+v, %d turned down", ans, len(ft.turnDowns))
	}
}

// After a damaged state.json the plugin still offers the next name for a
// subtitle written again: HolyArrs never takes the turned-down one.
func TestGenAfterDamagedState(t *testing.T) {
	made, key := madeTranscribed, "v1:t2:en:1000:1700000000"
	row := siteRow()
	row.Made, row.SiteKey = &made, &key
	a, _ := refreshRig(t, Settings{RefreshList: true}, row, true)
	rep, _ := a.reports.getWrite(70, "en")
	rep.Key = key
	a.reports.putWrite(rep)
	a.reports.putWrite(&writeReport{FileID: 71, Language: "nl", Key: "v2:t1:nl:5:6:g3"}) // written again before
	a.reports.putWrite(&writeReport{FileID: 72, Language: "nl", Key: "v1:t1:nl:7:8"})    // never
	if ans := a.refresh(context.Background(), "w70-en"); ans.State != "done" {
		t.Fatalf("write again: %+v", ans)
	}
	if err := os.WriteFile(filepath.Join(a.dataDir, stateFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, start := range []string{"damaged", "the start after"} {
		b, err := newApp(a.dataDir, a.set, a.ha, nil, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(b.gen(key), b.gen("v1:t1:nl:5:6"), b.gen("v1:t1:nl:7:8")); got != "1 3 0" {
			t.Errorf("%s: generations %s, want 1 3 0", start, got)
		}
	}
}

func TestRefreshPageAsk(t *testing.T) {
	a, _ := refreshRig(t, Settings{RefreshList: true, CheckOnly: true}, siteRow(), false)
	for path, want := range map[string]string{
		"refresh-700.js":    `"state":"would"`,
		"refresh-all.js":    `"state":"would"`,
		"refresh-w70-en.js": `"state":"refused"`,
		"refresh-0700.js":   "",
		"refresh-x.js":      "",
	} {
		f := a.pages.ask(context.Background(), path)
		switch {
		case want == "" && f.Status != 404:
			t.Errorf("%s: %d, want 404", path, f.Status)
		case want != "" && (f.Status != 200 || !strings.HasPrefix(string(f.Body), "whisperRefreshAnswer(") || !strings.Contains(string(f.Body), want)):
			t.Errorf("%s: %d %s", path, f.Status, f.Body)
		}
	}
	d := a.statusData().(statusData)
	if len(d.Refresh) != 1 || d.Refresh[0].Action != "turn down" || !d.Settings.Refresh {
		t.Errorf("status: %+v", d.Refresh)
	}
}

// Every check of the 42-title evaluation (testdata/score-eval.jsonl.gz: the
// subtitles as released and 11 shifted, frame-rate and break versions,
// words and phrases, two runs of the server's answers) scored as a
// site's subtitle: the ones the refresh actions would touch at the default
// thresholds are all far off. "Far off" is the evaluation's own measure,
// most lines over a second from where the released subtitle sits; for
// the titles whose release it couldn't place (unknown in the data), the
// audio's: the windows' median over a second off.
// And no subtitle left within 0.3 s, or a released one left alone a
// little early, is on the list at all.
func TestRefreshOnEvaluation(t *testing.T) {
	f, err := os.Open("testdata/score-eval.jsonl.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	type fit struct {
		J       bool
		F       []string
		S, U, T int
	}
	states := []string{"measured", "no match", "language", "lost"}
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	rows, touched, listedGood := 0, 0, 0
	for sc.Scan() {
		var r struct {
			Run, Title, Variant, Timing, Result string
			In1000                              float64
			Med                                 float64
			Unknown, NoConf                     bool
			W                                   [][3]int64
			Lang, LM, L1000, Unc                int
			Fit                                 *fit
		}
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		rows++
		rep := &syncReport{Timing: r.Timing, LinesMeasured: r.LM, LinesIn1000: r.L1000, Unconfirmed: r.Unc}
		if !r.NoConf {
			rep.Confidence = &reportSure{LangWindows: r.Lang}
		}
		var errs []float64
		for _, w := range r.W {
			rep.Windows = append(rep.Windows, reportWindow{State: states[w[0]], ErrMs: w[1], Agrees: w[2] == 1})
			if w[0] == 0 {
				errs = append(errs, float64(w[1]))
			}
		}
		if r.Fit != nil {
			rep.Fit = &reportFit{Judged: r.Fit.J, Flags: r.Fit.F, Speech: r.Fit.S, Uncovered: r.Fit.U, Tail: r.Fit.T}
		}
		s := scoreSync(rep)
		outcome := "left alone"
		if r.Result == "sync" {
			outcome = "synced"
		}
		e := indexEntry{Kind: "site", Score: s.Score, Sure: s.Sure, Outcome: outcome}
		what := r.Run + " " + r.Title + " " + r.Variant + " " + r.Timing
		if e.action() != "" {
			touched++
			farByAudio := len(errs) > 0 && math.Abs(median(errs)) > 1000
			if r.In1000 >= 50 && !(r.Unknown && farByAudio) {
				t.Errorf("would refresh %s (score %d, %s), but %.0f%% of its lines are within 1 s", what, s.Score, s.Why, r.In1000)
			}
			t.Logf("would refresh: %s, score %d (%s); %.0f%% of lines within 1 s, median %.0f ms off, windows' median %.0f ms",
				what, s.Score, s.Why, r.In1000, r.Med, median(errs))
		}
		odd := r.Unknown || r.Title == "title 10" || r.Title == "title 21" // placed, but not for sure
		good := r.Med <= 300 || r.Variant == "as is" && r.Result != "sync" && r.In1000 >= 90
		if !odd && good && s.Sure != "none" && s.Score < refreshBelow {
			listedGood++
			t.Errorf("listed though good: %s, score %d (%s), median %.0f ms off", what, s.Score, s.Why, r.Med)
		}
	}
	if rows != 1840 || touched != 114 {
		t.Errorf("%d checks read, %d would be refreshed", rows, touched)
	}
	t.Logf("%d checks: %d would be refreshed, %d good ones listed", rows, touched, listedGood)
}
