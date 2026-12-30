package plugin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A title can have several Versions, such as an HD and a 4K copy in a Library
// folder each. Whatever is done to one of them never touches the other.

// otherFolder is a Library folder with the files of f and nothing else.
func otherFolder(t *testing.T, f FileView) Folder {
	t.Helper()
	dir := t.TempDir()
	touch(t, filepath.Join(dir, f.RelativePath))
	for _, r := range f.Subtitles {
		writeSRT(t, filepath.Join(dir, *r.RelativePath), film(3, filmMs))
	}
	return Folder{"another", dir}
}

func TestSharing(t *testing.T) {
	own := FileView{FileID: 70, VersionID: 1, RelativePath: "Film/Film.mkv", Subtitles: []SubRow{siteRow()}}
	for _, c := range []struct {
		name   string
		file   string // the other video
		row    bool   // whether HolyArrs has a row of the file for it
		v      int64  // its Version
		here   bool   // whether it is in the folder of the subtitle
		set    func(movies *Folder)
		shares bool
	}{
		{"beside it", "Film/Film.mp4", true, 1, true, nil, true},
		{"beside it, without a row", "Film/film.MP4", false, 1, true, nil, true},
		{"its row alone tells", "Film/Film.2.mp4", true, 1, true, nil, true},
		{"with a file of its own", "Film/Film.2.mp4", false, 1, true, nil, false},
		{"another Version in one folder", "Film/Film.mp4", true, 2, true, nil, true},
		{"another Version in another folder", "Film/Film.mp4", true, 2, false, nil, false},
		{"and its row alone would tell", "Film/Film.2.mp4", true, 2, false, nil, false},
		// Of one Version, so of one folder: HolyArrs may just be moving it.
		{"one Version, not there", "Film/Film.mp4", true, 1, false, nil, true},
		{"the folder is away", "Film/Film.mp4", true, 2, false, func(f *Folder) { f.Path += "/off" }, true},
		{"the folder is empty", "Film/Film.mp4", true, 2, false, func(f *Folder) { f.Path = t.TempDir() }, true},
		{"the folder isn't known", "Film/Film.mp4", true, 2, false, func(f *Folder) { f.Name = "shows" }, true},
		{"a link that leads out", "Film/Film.mp4", true, 2, false, func(f *Folder) {
			out := filepath.Join(t.TempDir(), "x.mp4")
			touch(t, out)
			if err := os.Symlink(out, filepath.Join(f.Path, "Film/Film.mp4")); err != nil {
				t.Fatal(err)
			}
		}, true},
	} {
		other := FileView{FileID: 71, VersionID: c.v, RelativePath: c.file}
		if c.row {
			other.Subtitles = sharedFile(siteRow()).Subtitles
		}
		movies := Folder{"movies", t.TempDir()}
		touch(t, filepath.Join(movies.Path, own.RelativePath))
		if c.here {
			touch(t, filepath.Join(movies.Path, c.file))
		}
		if c.set != nil {
			c.set(&movies)
		}
		got := sharing([]Folder{otherFolder(t, other), movies}, "movies", []FileView{own, other}, siteRow())
		if (len(got) == 1) != c.shares {
			t.Errorf("%s: %+v, want shared %v", c.name, got, c.shares)
		}
	}
}

func TestTwoVersions(t *testing.T) {
	cues := film(21, filmMs)
	fits := func(c []Cue) []Cue { return c }
	const down = "/api/v1/subtitles/711/turn-down"
	for _, c := range []struct {
		name       string
		file, sub  string // the other copy's
		own, other func([]Cue) []Cue
		title      bool // the whole title is checked
		syncs      int
		turnDowns  int
		others     []string // what was asked for the other copy
	}{
		{"same name, synced", "Film/Film.mp4", "Film/Film.en.srt", fits, halfway, false, 1, 0, nil},
		{"same name, turned down", "Film/Film.mp4", "Film/Film.en.srt", halfway, fits, false, 0, 1, nil},
		// HolyArrs doesn't say which folder has which: neither is touched.
		{"same video name, synced", "Film/Film.mkv", "Film/Film.en.srt", fits, halfway, false, 0, 0, nil},
		{"same video name, turned down", "Film/Film.mkv", "Film/Film.en.srt", halfway, fits, false, 0, 0, nil},
		{"same video name, whole title", "Film/Film.mkv", "Film/Film.en.srt", fits, halfway, true, 0, 0, nil},
		{"other name, synced", "Film/Film - 2160p.mkv", "Film/Film - 2160p.en.srt", fits, halfway, false, 1, 0, nil},
		{"other name, turned down", "Film/Film - 2160p.mkv", "Film/Film - 2160p.en.srt", halfway, fits, false, 0, 1, nil},
		{"same name, whole title", "Film/Film.mp4", "Film/Film.en.srt", fits, halfway, true, 1, 0, []string{down}},
		{"other name, whole title", "Film/Film - 2160p.mkv", "Film/Film - 2160p.en.srt", fits, halfway, true, 1, 0, []string{down}},
	} {
		// The other copy's folder is looked in first, and with the same names last too.
		for _, last := range []bool{false, true} {
			if last && (c.title || c.sub != "Film/Film.en.srt") {
				continue
			}
			r := newRig(t, newFakeAV(cues, 1, 2500), c.own(cues))
			r.ft.row = siteRow()
			row := siteRow()
			row.ID, row.FileID, row.RelativePath = 711, 71, &c.sub
			other := FileView{FileID: 71, VersionID: 2, RelativePath: c.file, Subtitles: []SubRow{row}}
			r.ft.extra = []FileView{other}
			folders := []Folder{otherFolder(t, other), {"movies", filepath.Dir(filepath.Dir(r.loc.Video))}}
			writeSRT(t, filepath.Join(folders[0].Path, c.sub), c.other(cues))
			if last {
				slices.Reverse(folders)
			}
			set := readySettings()
			set.TurnDown = true
			a, err := newApp(t.TempDir(), set, r.k.ha, folders, r.log)
			if err != nil {
				t.Fatal(err)
			}
			a.checker.asr = r.av
			a.checker.open = r.k.open
			j := Job{EventID: 1, TitleID: 7, Kind: "movie", FileID: 70, Path: "Film/Film.en.srt"}
			if c.title {
				j = Job{TitleID: 7, Manual: true}
			}
			a.runJob(context.Background(), j)
			if len(r.ft.syncs) != c.syncs || len(r.ft.turnDowns) != c.turnDowns || !slices.Equal(r.ft.other, c.others) {
				t.Errorf("%s, its folder last %v: synced %v, turned down %v, the other copy %v, log:\n%s", c.name, last, r.ft.syncs, r.ft.turnDowns, r.ft.other, r.log)
			}
			if two := c.file == "Film/Film.mkv"; two != strings.Contains(r.log.String(), ErrTwoCopies.Error()) {
				t.Errorf("%s: two copies at the same path said %v, log:\n%s", c.name, !two, r.log)
			}
		}
	}
}

// The refresh list says which copy a row is of, but only while the title has
// several. A check notes it of its own report and of the title's others, and the
// index on disk has it for the next start.
func TestVersionShown(t *testing.T) {
	a, ft := refreshRig(t, Settings{RefreshList: true, Sync: true}, siteRow(), false)
	shown := func(s *reportStore) string {
		var got []string
		list, _ := s.refreshList(refreshMax)
		for _, e := range list {
			got = append(got, fmt.Sprintf("%d:%s", e.SubtitleID, e.Version))
		}
		slices.Sort(got)
		return strings.Join(got, " ")
	}
	during := func(c Candidate) {}
	a.check = func(ctx context.Context, c Candidate, loc Located) error {
		during(c)
		rep, _ := a.reports.get(700)
		rep.SubtitleID, rep.FileID = c.SubtitleID, c.FileID
		outcomeOf(ctx).Report = rep
		return errRule
	}
	other := sharedFile(siteRow())
	other.VersionID, other.VersionLabel, other.RelativePath, ft.version = 2, "4K", "Film/Film - 2160p.mkv", "HD"
	uhd := "Film/Film - 2160p.en.srt"
	other.Subtitles[0].ID, other.Subtitles[0].RelativePath, other.Subtitles[0].Origin = 711, &uhd, "fetched"
	touch(t, filepath.Join(a.folders[0].Path, other.RelativePath))
	writeSRT(t, filepath.Join(a.folders[0].Path, uhd), film(3, filmMs))
	for _, c := range []struct {
		when  string
		extra []FileView
		job   Job
		want  string
	}{
		{"one copy", nil, Job{TitleID: 7, FileID: 70, Path: "Film/Film.en.srt", SubtitleID: 700, Manual: true}, "700:"},
		{"a second one, checked", []FileView{other}, Job{TitleID: 7, FileID: 71, Path: uhd, SubtitleID: 711, Manual: true}, "700:HD 711:4K"},
		{"one again", nil, Job{TitleID: 7, FileID: 70, Path: "Film/Film.en.srt", SubtitleID: 700, Manual: true}, "700:"},
	} {
		ft.extra = c.extra
		a.runJob(context.Background(), c.job)
		for _, s := range []*reportStore{a.reports, newReportStore(a.dataDir, t.Logf)} {
			if got := shown(s); got != c.want {
				t.Errorf("%s: %v, want %s", c.when, got, c.want)
			}
		}
	}

	// While the whole title is checked, no row is without its name.
	ft.extra = []FileView{other}
	title := Job{TitleID: 7, Manual: true}
	a.runJob(context.Background(), title)
	seen := 0
	during = func(Candidate) {
		if seen++; shown(a.reports) != "700:HD 711:4K" {
			t.Errorf("in check %d: %s", seen, shown(a.reports))
		}
	}
	a.runJob(context.Background(), title)
	if seen != 2 {
		t.Errorf("%d checks of the title, want 2", seen)
	}

	// A job that read the title before its second copy came, and ends after the
	// check of that one, takes no name away.
	ft.extra = nil
	during = func(c Candidate) {
		if c.SubtitleID == 700 {
			ft.extra = []FileView{other}
			a.runJob(context.Background(), Job{TitleID: 7, FileID: 71, Path: uhd, SubtitleID: 711, Manual: true})
		}
	}
	a.runJob(context.Background(), Job{TitleID: 7, FileID: 70, Path: "Film/Film.en.srt", SubtitleID: 700, Manual: true})
	if got := shown(a.reports); got != "700:HD 711:4K" {
		t.Errorf("after the older job: %s", got)
	}
}

// A row HolyArrs can't name by its video, such as one written for a video that
// has no subtitle yet or checked before another file replaced it, says which
// folder it was in, but only where another folder of the kind is approved.
func TestCopyShown(t *testing.T) {
	const file = "Night Ferry (2023) - S01E04.mkv"
	for _, two := range []bool{true, false} {
		a, _ := refreshRig(t, Settings{}, siteRow(), false)
		a.labels.folders = []Folder{{"movies", "/a"}, {"shows", "/b"}}
		if two {
			a.labels.folders = append(a.labels.folders, Folder{"more_shows", "/c"})
		}
		for _, f := range []string{"shows", "more_shows"} {
			a.status.addMake(makeEntry{File: "x/" + file, FileID: 900, Folder: f, Language: "en", Outcome: "failed"})
			a.status.addSync(syncEntry{TitleID: 7, FileID: 901, Folder: f, File: "x/Night Ferry (2023) - S01E04.en.srt", Language: "en", Outcome: "failed"})
		}
		known := a.labels.label(context.Background(), 7, 70, "Film.en.srt", "shows")
		if known == "" || strings.Contains(known, "shows") {
			t.Errorf("a video HolyArrs knows is named %q", known)
		}
		d := a.statusData().(statusData)
		if len(d.Makes) != 2 || len(d.Syncs) != 2 {
			t.Fatal(d.Makes, d.Syncs)
		}
		for i, f := range []string{"more_shows", "shows"} { // newest first
			m, s := d.Makes[i].Label, d.Syncs[i].Label
			// One in more_shows, no longer approved, is told from those in shows.
			shown := two || f == "more_shows"
			if shown && (m != file+" · "+f || !strings.HasSuffix(s, " · "+f)) || !shown && (m != "" || strings.Contains(s, "shows")) {
				t.Errorf("two folders %v: %q and %q for %s", two, m, s, f)
			}
		}
	}
}
