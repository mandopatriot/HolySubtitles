package plugin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func touch(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestParseFolders(t *testing.T) {
	f, err := parseFolders(`{"shows":"/plugin/folders/shows","movies":"/plugin/folders/movies","empty":""}`)
	if err != nil || len(f) != 2 || f[0].Name != "movies" || f[1].Name != "shows" {
		t.Errorf("got %+v, %v; want movies then shows", f, err)
	}
	if f, err := parseFolders(""); err != nil || f != nil {
		t.Errorf("empty: %+v, %v", f, err)
	}
	if _, err := parseFolders("{"); err == nil {
		t.Error("broken JSON must be an error")
	}
}

func TestLocate(t *testing.T) {
	root := t.TempDir()
	movies, shows := filepath.Join(root, "movies"), filepath.Join(root, "shows")
	touch(t, filepath.Join(shows, "S (2023)/Season 01/S - S01E01.mkv"))
	touch(t, filepath.Join(shows, "S (2023)/Season 01/S - S01E01.en.srt"))
	touch(t, filepath.Join(movies, "Only Video (2020)/Only Video (2020).mkv"))
	os.MkdirAll(movies, 0o755)
	folders := []Folder{{"movies", movies}, {"shows", shows}}

	loc, err := locate(folders, "S (2023)/Season 01/S - S01E01.mkv", "S (2023)/Season 01/S - S01E01.en.srt")
	if err != nil || loc.Folder != "shows" || !strings.HasSuffix(loc.Video, "S - S01E01.mkv") || !strings.HasSuffix(loc.Sub, "S - S01E01.en.srt") {
		t.Errorf("second folder: %+v, %v", loc, err)
	}
	// Both files must be in the same folder.
	if _, err := locate(folders, "Only Video (2020)/Only Video (2020).mkv", "Only Video (2020)/Only Video (2020).en.srt"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing subtitle: %v", err)
	}
	if _, err := locate(nil, "a.mkv", "a.srt"); !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "approve") {
		t.Errorf("no folders: %v", err)
	}
	// A folder, not a file.
	if _, err := locate(folders, "S (2023)/Season 01", "S (2023)/Season 01/S - S01E01.en.srt"); !errors.Is(err, ErrNotFound) {
		t.Errorf("directory as video: %v", err)
	}
}

// Two folders with different files at the same paths (an HD and a 4K copy):
// neither is picked. One folder approved twice is one copy.
func TestLocateTwoCopies(t *testing.T) {
	root := t.TempDir()
	hd, uhd := filepath.Join(root, "hd"), filepath.Join(root, "uhd")
	for _, d := range []string{hd, uhd} {
		touch(t, filepath.Join(d, "F (2020)/F (2020).mkv"))
	}
	touch(t, filepath.Join(hd, "F (2020)/F (2020).en.srt"))
	os.Symlink(hd, filepath.Join(root, "hdlink"))
	folders := []Folder{{"more_movies", uhd}, {"movies", hd}, {"shows", filepath.Join(root, "hdlink")}}
	loc, err := locate(folders, "F (2020)/F (2020).mkv", "F (2020)/F (2020).en.srt")
	if err != nil || loc.Folder != "movies" {
		t.Errorf("one copy with a subtitle, its folder approved twice: %+v, %v", loc, err)
	}
	touch(t, filepath.Join(uhd, "F (2020)/F (2020).en.srt"))
	if loc, err := locate(folders, "F (2020)/F (2020).mkv", "F (2020)/F (2020).en.srt"); !errors.Is(err, ErrTwoCopies) || !strings.Contains(err.Error(), "more_movies and movies") {
		t.Errorf("two copies: %+v, %v; want refused, naming both", loc, err)
	}
}

// The refusal is a row on the status page, not only a line in the log.
func TestTwoCopiesOnStatusPage(t *testing.T) {
	a, _ := testApp(t, readySettings(), t.TempDir())
	a.folders = append(a.folders, Folder{"more_movies", library(t)[0].Path})
	a.check = func(context.Context, Candidate, Located) error { t.Error("checked"); return nil }
	a.reports.put(&syncReport{SubtitleID: 9001}) // from before, maybe of the other copy
	a.runJob(context.Background(), Job{EventID: 5120, TitleID: 42, FileID: 311, Path: "Tin Harbor (2016)/Tin Harbor (2016).en.srt"})
	if _, ok := a.reports.get(9001); ok {
		t.Error("the old report is still shown")
	}
	if s, _ := a.status.recent(); len(s) != 1 || s[0].Outcome != "left alone" ||
		!strings.Contains(s[0].Note, "movies and more_movies both hold Tin Harbor (2016).mkv and Tin Harbor (2016).en.srt") {
		t.Errorf("syncs: %+v", s)
	}
}

// HolyArrs lists an HD and a 4K file at one path, and only one folder is
// approved: that folder's copy must not decide for the other.
func TestHiddenCopy(t *testing.T) {
	files := titleFiles(t)
	uhd := files[0]
	uhd.FileID, uhd.Subtitles = 312, nil
	video, sub := "Tin Harbor (2016)/Tin Harbor (2016).mkv", "Tin Harbor (2016)/Tin Harbor (2016).en.srt"
	if _, err := locateIn(library(t), files, video, sub); err != nil {
		t.Errorf("one file: %v", err)
	}
	if loc, err := locateIn(library(t), append(files, uhd), video, sub); !errors.Is(err, ErrTwoCopies) {
		t.Errorf("two files at one path: %+v, %v; want refused", loc, err)
	}
}

func TestLocateRefusesEscapes(t *testing.T) {
	root := t.TempDir()
	lib := filepath.Join(root, "lib")
	touch(t, filepath.Join(root, "secret.mkv"))
	touch(t, filepath.Join(root, "secret.srt"))
	touch(t, filepath.Join(lib, "A/A.mkv"))
	touch(t, filepath.Join(lib, "A/A.srt"))
	folders := []Folder{{"movies", lib}}
	for _, rel := range []string{"../secret.mkv", "A/../../secret.mkv", "/etc/passwd", `A\..\..\secret.mkv`, "..", ".", ""} {
		if _, err := locate(folders, rel, "A/A.srt"); err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("%q: %v, want refused", rel, err)
		}
	}
	// A link inside the folder pointing outside it is not followed.
	if err := os.Symlink(filepath.Join(root, "secret.mkv"), filepath.Join(lib, "A/link.mkv")); err != nil {
		t.Fatal(err)
	}
	if _, err := locate(folders, "A/link.mkv", "A/A.srt"); !errors.Is(err, ErrNotFound) {
		t.Errorf("link out of the folder: %v, want not found", err)
	}
	// A link that stays inside is fine.
	os.Symlink(filepath.Join(lib, "A/A.mkv"), filepath.Join(lib, "A/inner.mkv"))
	if _, err := locate(folders, "A/inner.mkv", "A/A.srt"); err != nil {
		t.Errorf("link inside the folder: %v", err)
	}
	// The approved folder itself may be a link (as in a container mount).
	os.Symlink(lib, filepath.Join(root, "liblink"))
	if _, err := locate([]Folder{{"movies", filepath.Join(root, "liblink")}}, "A/A.mkv", "A/A.srt"); err != nil {
		t.Errorf("folder reached through a link: %v", err)
	}
}

// An approved folder that stays empty, such as a new one for 4K, holds nothing
// up: a subtitle found in another folder is checked at once, by its event and
// in a whole title. Only one that is found nowhere is tried again.
func TestEmptyFolderHoldsNothingUp(t *testing.T) {
	a, log := testApp(t, readySettings(), t.TempDir())
	lib := a.folders[0].Path
	a.folders = append([]Folder{{"more_movies", t.TempDir()}}, a.folders...)
	var checked []int64
	a.check = func(_ context.Context, c Candidate, loc Located) error {
		if loc.Folder != "movies" {
			t.Errorf("found in %s", loc.Folder)
		}
		checked = append(checked, c.SubtitleID)
		return nil
	}
	const en = "Tin Harbor (2016)/Tin Harbor (2016).en.srt"
	if again := a.runJob(context.Background(), Job{EventID: 5120, TitleID: 42, Kind: "movie", FileID: 311, Path: en}); len(again) != 0 {
		t.Errorf("an event: tried again %+v", again)
	}
	// The title's first subtitle, 9001, is in neither folder.
	if err := os.Remove(filepath.Join(lib, en)); err != nil {
		t.Fatal(err)
	}
	again := a.runJob(context.Background(), Job{TitleID: 42, Manual: true})
	if len(again) != 1 || again[0].SubtitleID != 9001 || again[0].Path != en {
		t.Errorf("a title: tried again %+v, want only %s", again, en)
	}
	if fmt.Sprint(checked) != "[9001 9007]" {
		t.Errorf("checked %v, want 9001 by its event and 9007 with its title; log:\n%s", checked, log)
	}
}

// A Library folder that is gone, or empty as an unmounted mount point is, when
// a job starts: the job is tried again, a title as one job, and says so once
// it isn't any more.
func TestFolderAwayTriedAgain(t *testing.T) {
	a, _ := testApp(t, readySettings(), t.TempDir())
	a.check = func(context.Context, Candidate, Located) error { t.Error("checked"); return nil }
	lib := a.folders[0].Path
	one := Job{EventID: 5120, TitleID: 42, Kind: "movie", FileID: 311, Path: "Tin Harbor (2016)/Tin Harbor (2016).en.srt"}
	title := Job{TitleID: 42, Manual: true}
	if err := os.Rename(lib, lib+".away"); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"gone", "empty"} {
		for _, j := range []Job{one, title} {
			if again := a.runJob(context.Background(), j); len(again) != 1 || again[0] != j {
				t.Errorf("%s: %s: tried again %+v", state, j, again)
			}
		}
		if s, _ := a.status.recent(); len(s) != 0 {
			t.Errorf("%s: on the status page before the last try: %+v", state, s)
		}
		if err := os.MkdirAll(lib, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	title.Tries = maxRetries
	a.runJob(context.Background(), title)
	if s, _ := a.status.recent(); len(s) != 1 || s[0].Outcome != "failed" || !strings.HasPrefix(s[0].Note, "not tried again, after 2 retries: a Library folder is away: movies") {
		t.Errorf("after the last try: %+v", s)
	}
	// The folder is there and the files aren't in it: nothing to wait for.
	touch(t, filepath.Join(lib, "Other/Other.mkv"))
	for _, j := range []Job{one, title} {
		if again := a.runJob(context.Background(), j); len(again) != 0 {
			t.Errorf("in no approved folder: %s: tried again %+v", j, again)
		}
	}
}

// A folder that comes back just as a file is looked for in it, such as a NAS
// that is mounted again, is never taken for one without the file.
func TestFolderBackWhileLooking(t *testing.T) {
	lib := filepath.Join(t.TempDir(), "movies")
	touch(t, filepath.Join(lib, "Film/Film.mkv"))
	touch(t, filepath.Join(lib, "Film/Film.en.srt"))
	for i := range 3000 {
		if err := os.Rename(lib, lib+".away"); err != nil {
			t.Fatal(err)
		}
		back := make(chan error)
		go func() { time.Sleep(time.Duration(i%50) * time.Microsecond); back <- os.Rename(lib+".away", lib) }()
		for {
			_, err := locate([]Folder{{"movies", lib}}, "Film/Film.mkv", "Film/Film.en.srt")
			if err == nil {
				break
			}
			if !errors.Is(err, errFolderAway) {
				t.Fatalf("round %d: %v", i+1, err)
			}
		}
		if err := <-back; err != nil {
			t.Fatal(err)
		}
	}
}
