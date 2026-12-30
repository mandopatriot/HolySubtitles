package plugin

import (
	"context"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
	"time"

	"whisper-subtitles/internal/media"
)

// TestRealLibraryWindows hears the same windows of every video below
// $WHISPER_SUBTITLES_LIB twice from the server at $WHISPER_SUBTITLES_ASR_URL:
// uploaded, and read by the server from the same folder, which it has at
// $WHISPER_SUBTITLES_LIB_THERE. In every window the clocks must agree within
// 20 ms, also at the start of a film whose sound starts late and at its end.
//
// Four words in ten must be the same over all windows together: another
// stretch or track shares hardly any. More can't be asked for, as an upload
// starts at a sound packet and ends some ms later, and which words the model
// writes depends on that. Measured on 2026-12-23 with a film's opening and a
// piece of its middle: the same file heard twice gave every word again, the
// file begun 10 ms later 40 of 69 and 96 of 112, and by path against
// uploaded 35 of 67 and 87 of 105. The sound itself was the same both ways.
//
// It is skipped unless all three are set.
func TestRealLibraryWindows(t *testing.T) {
	base, there := os.Getenv("WHISPER_SUBTITLES_ASR_URL"), os.Getenv("WHISPER_SUBTITLES_LIB_THERE")
	if base == "" || there == "" {
		t.Skip("set WHISPER_SUBTITLES_LIB, WHISPER_SUBTITLES_LIB_THERE and WHISPER_SUBTITLES_ASR_URL")
	}
	lib := testLibrary(t)
	up, by := newWhisper(base), newWhisper(base)
	up.Logf, by.Logf = t.Logf, t.Logf
	by.library = newLibrary(map[string]string{"lib": there}, []Folder{{"lib", lib}}, t.Logf)
	k := &checker{queue: newASRQueue(), dataDir: t.TempDir(), logf: t.Logf}
	same, all := 0, 0
	err := filepath.WalkDir(lib, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !videoExts[filepath.Ext(p)] {
			return err
		}
		if p, err = filepath.EvalSymlinks(p); err != nil {
			return err
		}
		v, closer, err := openVideo(p)
		if err != nil {
			t.Errorf("%s: %v", filepath.Base(p), err)
			return nil
		}
		defer closer.Close()
		for _, tr := range v.AllTracks() {
			if !tr.Dialogue() {
				continue
			}
			for _, st := range []int64{0, v.Duration() / 2, max(0, v.Duration()-60_000)} {
				if byPath(context.Background(), filepath.Base(p), by, v, tr, st, media.WindowMs) == nil {
					t.Errorf("%s from %s: not asked by path", filepath.Base(p), srtStamp(st))
					continue
				}
				lang := media.BaseLanguage(tr.Language)
				k.asr = up
				a := k.window(context.Background(), filepath.Base(p), v, tr, st, media.WindowMs, lang)
				k.asr = by
				b := k.window(context.Background(), filepath.Base(p), v, tr, st, media.WindowMs, lang)
				if a.Err != nil || b.Err != nil {
					t.Errorf("%s from %s: uploaded %v, by path %v", filepath.Base(p), srtStamp(st), a.Err, b.Err)
					continue
				}
				mid, most, matched, words := apart(a, b)
				t.Logf("%s track %d from %s: %d of %d words the same, by path %+.0f ms (median), at most %.0f ms apart", filepath.Base(p), tr.Number, srtStamp(st), matched, words, mid, most)
				same, all = same+matched, all+words
				if words > 0 && matched == 0 || matched >= 10 && math.Abs(mid) > 20 {
					t.Errorf("%s from %s: the two clocks don't agree", filepath.Base(p), srtStamp(st))
				}
			}
			break // one track a video
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("over all windows %d of %d words the same", same, all)
	if all == 0 || same*10 < all*4 {
		t.Errorf("%d of %d words the same over all windows, want four in ten", same, all)
	}
}

// TestRealLibraryDetect has the windows of a language check of every video's
// first two tracks heard both ways, as TestRealLibraryWindows does with words:
// the language must be the same, and how sure the server is of it about so.
func TestRealLibraryDetect(t *testing.T) {
	base, there := os.Getenv("WHISPER_SUBTITLES_ASR_URL"), os.Getenv("WHISPER_SUBTITLES_LIB_THERE")
	if base == "" || there == "" {
		t.Skip("set WHISPER_SUBTITLES_LIB, WHISPER_SUBTITLES_LIB_THERE and WHISPER_SUBTITLES_ASR_URL")
	}
	lib := testLibrary(t)
	up, by := newWhisper(base), newWhisper(base)
	up.Logf, by.Logf = t.Logf, t.Logf
	by.library = newLibrary(map[string]string{"lib": there}, []Folder{{"lib", lib}}, t.Logf)
	uploads := newLangDetector(t.TempDir(), up, newASRQueue(), openVideo, t.Logf)
	paths := newLangDetector(t.TempDir(), by, newASRQueue(), openVideo, t.Logf)
	windows := 0
	err := filepath.WalkDir(lib, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !videoExts[filepath.Ext(p)] {
			return err
		}
		if p, err = filepath.EvalSymlinks(p); err != nil {
			return err
		}
		v, closer, err := openVideo(p)
		if err != nil {
			t.Errorf("%s: %v", filepath.Base(p), err)
			return nil
		}
		defer closer.Close()
		heard := 0
		for _, tr := range v.AllTracks() {
			if !tr.Dialogue() || heard == 2 {
				continue
			}
			heard++
			for _, st := range detectStarts(v.Duration()) {
				st += max(0, (min(media.WindowMs, v.Duration()-st)-detectWindowMs)/2)
				who := filepath.Base(p) + ", track " + strconv.FormatUint(tr.Number, 10) + " (" + tr.Language + ") from " + srtStamp(st)
				if byPath(context.Background(), who, by, v, tr, st, detectWindowMs) == nil {
					t.Errorf("%s: not asked by path", who)
					continue
				}
				t0 := time.Now()
				a, sureA, errA := uploads.window(context.Background(), who, v, tr, st, detectWindowMs, false)
				t1 := time.Now()
				b, sureB, errB := paths.window(context.Background(), who, v, tr, st, detectWindowMs, false)
				t.Logf("%s: uploaded %s %.2f in %.1f s, by path %s %.2f in %.1f s", who, a, sureA, t1.Sub(t0).Seconds(), b, sureB, time.Since(t1).Seconds())
				if errA != nil || errB != nil || a != b || math.Abs(sureA-sureB) > 0.1 {
					t.Errorf("%s: uploaded %s %.2f (%v), by path %s %.2f (%v)", who, a, sureA, errA, b, sureB, errB)
				}
				windows++
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(by.library.skip) > 0 {
		t.Errorf("%d videos were uploaded instead", len(by.library.skip))
	}
	t.Logf("%d windows", windows)
}

// apart compares two answers for one window word by word (or line by line,
// without word times), in the film's times: how much later b has them, in
// the median and at most, and how many of a's words b has within a second.
func apart(a, b WindowText) (median, most float64, matched, words int) {
	type said struct {
		text string
		at   float64
	}
	list := func(w WindowText) (out []said) {
		for _, s := range w.Tr.Segments {
			if len(s.Words) == 0 {
				out = append(out, said{s.Text, float64(w.BaseMs) + s.Start*1000})
			}
			for _, x := range s.Words {
				out = append(out, said{x.Word, float64(w.BaseMs) + x.Start*1000})
			}
		}
		return out
	}
	as, bs := list(a), list(b)
	var ds []float64
	next := 0
	for _, x := range as {
		for j := next; j < len(bs) && bs[j].at < x.at+1000; j++ {
			if bs[j].text == x.text && bs[j].at > x.at-1000 {
				ds = append(ds, bs[j].at-x.at)
				most = max(most, math.Abs(bs[j].at-x.at))
				next = j + 1
				break
			}
		}
	}
	if len(ds) > 0 {
		sort.Float64s(ds)
		median = ds[len(ds)/2]
	}
	return median, most, len(ds), len(as)
}

func TestApart(t *testing.T) {
	win := func(base int64, late float64, words ...string) WindowText {
		var s Segment
		for i, w := range words {
			s.Words = append(s.Words, Word{Start: float64(i) + late, End: float64(i) + late + 0.5, Word: w})
		}
		return WindowText{BaseMs: base, Tr: Transcript{Segments: []Segment{s}}}
	}
	mid, most, matched, words := apart(win(7000, 0, "one", "two", "three", "four"), win(0, 7.03, "one", "two", "tree", "four"))
	if math.Abs(mid-30) > 0.001 || math.Abs(most-30) > 0.001 || matched != 3 || words != 4 {
		t.Errorf("median %v, most %v, %d of %d", mid, most, matched, words)
	}
}
