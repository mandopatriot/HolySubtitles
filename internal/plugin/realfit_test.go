package plugin

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// evalTruth is what a file's English subtitle needs, found without Whisper
// (from the release's own subtitles, say): video = K*sub + OffsetMs, K a
// frame-rate change or 1, and TolMs, the truth's own uncertainty, for the
// word check. With none given a subtitle is in sync, known to 100 ms.
type evalTruth struct {
	Name        string // what the video's file name contains
	K, OffsetMs float64
	TolMs       float64
}

// readTruths reads the evaluation's truths, a JSON list of evalTruth, from
// $WHISPER_SUBTITLES_EVAL_TRUTH; not set, every subtitle is in sync.
func readTruths(t *testing.T) []evalTruth {
	p := os.Getenv("WHISPER_SUBTITLES_EVAL_TRUTH")
	if p == "" {
		return nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var truths []evalTruth
	if err := json.Unmarshal(b, &truths); err != nil {
		t.Fatalf("%s: %v", p, err)
	}
	for _, tr := range truths {
		if tr.Name == "" || !isRatePair(tr.K) || tr.TolMs <= 0 {
			t.Fatalf("%s: a truth needs a Name, a K that is 1 or a frame-rate change, and a TolMs: %+v", p, tr)
		}
	}
	return truths
}

func truthFor(truths []evalTruth, src string) evalTruth {
	for _, tr := range truths {
		if strings.Contains(src, tr.Name) {
			return tr
		}
	}
	return evalTruth{K: 1, TolMs: 100}
}

// TestFitEval runs the fit on every file of $WHISPER_SUBTITLES_EVAL_INDEX (cut by
// TestRealFiles, transcribed by TestTranscribeWindows with the same
// $WHISPER_SUBTITLES_EVAL_TAG) with its English subtitle from
// $WHISPER_SUBTITLES_EVAL_SUBS, else $WHISPER_SUBTITLES_LIB (read only), four ways: as is, shifted +2.5 s
// and -1.2 s, and changed from 23.976 to 25 fps. The wanted fix is the shift
// undone on top of the file's truth ($WHISPER_SUBTITLES_EVAL_TRUTH).
//
// Pass rules: with word timings, the fix is within the truth's TolMs of it
// (100 ms where none is given).
// With phrase timings, within 600 ms of the truth and within 100 ms of the
// as-is reading plus the shift. As is, a subtitle in sync must not be
// synced.
func TestFitEval(t *testing.T) {
	index, subsDir := os.Getenv("WHISPER_SUBTITLES_EVAL_INDEX"), os.Getenv("WHISPER_SUBTITLES_EVAL_SUBS")
	if index == "" || subsDir == "" {
		t.Skip("set WHISPER_SUBTITLES_EVAL_INDEX and WHISPER_SUBTITLES_EVAL_SUBS")
	}
	lib := testLibrary(t)
	truths := readTruths(t)
	idx, err := readEvalIndex(index)
	if err != nil {
		t.Fatal(err)
	}
	bySource := map[string][]WindowText{}
	var order []string
	for _, ew := range idx {
		b, err := os.ReadFile(evalCache(ew.Mka))
		if err != nil {
			t.Fatalf("%s: not transcribed yet: %v", ew.Mka, err)
		}
		var c evalWindow
		if err := json.Unmarshal(b, &c); err != nil {
			t.Fatal(err)
		}
		w := WindowText{BaseMs: c.BaseMs, Tr: c.Tr}
		if c.Err != "" {
			w.Err = fmt.Errorf("%s", c.Err)
		}
		if _, seen := bySource[ew.Source]; !seen {
			order = append(order, ew.Source)
		}
		bySource[ew.Source] = append(bySource[ew.Source], w)
	}
	subFor := map[string]string{}
	filepath.WalkDir(lib, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".en.srt") && !strings.Contains(p, ".holyarrs-replaced") {
			subFor[strings.TrimSuffix(filepath.Base(p), ".en.srt")] = p
		}
		return nil
	})

	ntsc := 24000.0 / 1001
	type variant struct {
		name  string
		shift float64 // the subtitle's change, ms (0 for the frame-rate copy)
		scale float64 // sub ms multiplied by this (1 for the shifts)
	}
	variants := []variant{{"as is", 0, 1}, {"+2.5 s", 2500, 1}, {"-1.2 s", -1200, 1}, {"23.976→25", 0, ntsc / 25}}

	sort.Strings(order)
	fails := 0
	fmt.Println("RESULT\tfile\tvariant\tpass\twant\tgot\terror ms\tdetail")
	for _, src := range order {
		// A subtitle in $WHISPER_SUBTITLES_EVAL_SUBS wins over the library's, so
		// a reference stays fixed when the library's file changes (as when
		// it is really synced).
		stem := strings.TrimSuffix(src, filepath.Ext(src))
		p := filepath.Join(subsDir, stem+".en.srt")
		if _, err := os.Stat(p); err != nil && subFor[stem] != "" {
			p = subFor[stem]
		}
		b, err := os.ReadFile(p)
		if err != nil {
			fmt.Printf("RESULT\t%s\t-\tskipped\t-\t-\t-\tno English subtitle: %v\n", src, err)
			fails++
			continue
		}
		cues, err := readCues(b, "srt")
		if err != nil {
			fmt.Printf("RESULT\t%s\t-\tskipped\t-\t-\t-\t%v\n", src, err)
			fails++
			continue
		}
		tr := truthFor(truths, src)
		var asIs FitResult
		for vi, v := range variants {
			c := make([]Cue, len(cues))
			for i, x := range cues {
				sh := func(ms int64) int64 { return max(int64(math.Round(float64(ms)*v.scale+v.shift)), 0) }
				c[i] = Cue{StartMs: sh(x.StartMs), EndMs: sh(x.EndMs), Text: x.Text}
			}
			r := fitSubtitle(c, "en", bySource[src])
			if vi == 0 {
				asIs = r
			}
			// The wanted fix: video = tr.K*(sub' - shift)/scale + tr.OffsetMs.
			wantK := tr.K / v.scale
			wantOff := tr.OffsetMs - tr.K*v.shift
			want, ok, errMs := "", false, math.NaN()
			gotK := 1.0
			if r.FromFPS != 0 {
				gotK = exactRate(r.FromFPS) / exactRate(r.ToFPS)
			}
			matchK := math.Abs(gotK-wantK) < 1e-6
			if math.Abs(wantK-1) < 1e-6 && wantOff == 0 {
				want = "no sync"
				ok = !r.Sync
			} else if !isRatePair(wantK) {
				want = "no sync (no frame-rate pair fits)"
				ok = !r.Sync
			} else {
				want = fmt.Sprintf("%+.0f ms", wantOff)
				if math.Abs(wantK-1) > 1e-6 {
					want += fmt.Sprintf(", %s", ratePairLabel(wantK))
				}
				errMs = float64(r.OffsetMs) - wantOff
				switch {
				case !r.Sync || !matchK:
				case r.Timing == "words":
					ok = math.Abs(errMs) <= tr.TolMs
				default:
					rel := float64(r.OffsetMs-asIs.OffsetMs) - (wantOff - (tr.OffsetMs))
					ok = math.Abs(errMs) <= 600 && math.Abs(rel) <= 100
				}
			}
			if !ok {
				fails++
			}
			got := "no sync"
			if r.Sync {
				got = fmt.Sprintf("%+d ms", r.OffsetMs)
				if r.FromFPS != 0 {
					got += fmt.Sprintf(", %g→%g", r.FromFPS, r.ToFPS)
				}
			}
			es := "-"
			if !math.IsNaN(errMs) && r.Sync && matchK {
				es = fmt.Sprintf("%+.0f", errMs)
			}
			fmt.Printf("RESULT\t%s\t%s\t%t\t%s\t%s\t%s\t%s\n", src, v.name, ok, want, got, es, r)
		}
	}
	if fails > 0 {
		t.Errorf("%d checks failed or skipped", fails)
	}
}

func exactRate(label float64) float64 {
	for _, r := range fpsRates {
		if r.label == label {
			return r.exact
		}
	}
	return label
}

func isRatePair(k float64) bool { return ratePairLabel(k) != "" || math.Abs(k-1) < 1e-6 }

func ratePairLabel(k float64) string {
	for _, a := range fpsRates {
		for _, b := range fpsRates {
			if a.label != b.label && math.Abs(a.exact/b.exact-k) < 1e-6 {
				return fmt.Sprintf("%g→%g", a.label, b.label)
			}
		}
	}
	return ""
}
