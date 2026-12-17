package plugin

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The lowercase rule finds the same streams as Whisper-Pro-ASR's
// scripts/subtitle_checks.py (lowercase_streams, 7eea01d) on a synthetic
// fixture: commas and capitals break a run, two lines don't make one,
// formatting tags are ignored, digits count as words, and Hangul (no case)
// never matches. The expected runs were taken from the script itself.
func TestLowercaseStreamsLikeScript(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "lowercase_lines.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var cues []Cue
	for i, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		cues = append(cues, Cue{StartMs: int64(i) * 1000, EndMs: int64(i)*1000 + 500, Text: l})
	}
	var got []string
	for _, r := range lowercaseStreams(cues) {
		got = append(got, fmt.Sprintf("%d-%d", r[0], r[1]))
	}
	if want := "1-3 7-12 19-22 24-26"; strings.Join(got, " ") != want {
		t.Errorf("streams %q, want %q (subtitle_checks.py)", strings.Join(got, " "), want)
	}
}

// Lines run together (a pause over 2 s between words of one line) and
// words held over 2 s are found from the words kept; chunks' drops add up.
func TestBuildWriteReport(t *testing.T) {
	cues := []Cue{
		{StartMs: 0, EndMs: 3000, Text: "Fine, thanks."},
		{StartMs: 4000, EndMs: 9000, Text: "Come in. Sit down."},        // a 2.5 s pause inside
		{StartMs: 10_000, EndMs: 14_000, Text: "Well."},                 // one word held 3 s
		{StartMs: 15_000, EndMs: 16_000, Text: "and then we went home"}, // a lowercase stream
		{StartMs: 17_000, EndMs: 18_000, Text: "and nobody said a word"},
		{StartMs: 19_000, EndMs: 20_000, Text: "until the lights came on"},
	}
	words := [][]tWord{
		{{0, 400, "Fine,"}, {500, 900, "thanks."}},
		{{4000, 4300, "Come"}, {4400, 4800, "in."}, {7300, 7600, "Sit"}, {7700, 8100, "down."}},
		{{10_000, 13_000, "Well."}},
	}
	lines := make([]madeLine, len(cues))
	for i, c := range cues {
		lines[i].Cue = c
		if i < len(words) {
			lines[i].words = words[i]
		}
	}
	chunks := []writeChunk{{StartMs: 0, EndMs: 90_000, Dropped: 2}, {StartMs: 90_000, EndMs: 180_000, Fillers: 1}}
	rep := buildWriteReport(makeReq{FileID: 70, Language: "en", Path: "Film (2020)/Film (2020).mkv"}, lines, chunks, 180_000)
	if rep.File != "Film (2020).mkv" || rep.Lines != 6 || rep.Dropped != 2 || rep.Fillers != 1 || len(rep.Chunks) != 2 {
		t.Errorf("report %+v", rep)
	}
	if rep.Counts["lowercase"] != 1 || rep.Counts["run-on"] != 1 || rep.Counts["stretched"] != 1 {
		t.Errorf("counts %v", rep.Counts)
	}
	var got []string
	for _, s := range rep.Spots {
		got = append(got, fmt.Sprintf("%d %s %d", s.AtMs, s.Kind, s.Lines))
	}
	if want := "4000 run-on 0|10000 stretched 0|15000 lowercase 3"; strings.Join(got, "|") != want {
		t.Errorf("spots %q, want %q", strings.Join(got, "|"), want)
	}
	// Each word held over 2 s counts; the line is one spot.
	lines[2].words = []tWord{{10_000, 12_500, "Well,"}, {12_500, 15_000, "well."}}
	if rep := buildWriteReport(makeReq{FileID: 70, Language: "en"}, lines, nil, 20_000); rep.Counts["stretched"] != 2 || len(rep.Spots) != 3 {
		t.Errorf("two held words: %v, %d spots", rep.Counts, len(rep.Spots))
	}
	// Without word times (phrase timings), only the lowercase rule runs.
	for i := range lines {
		lines[i].words = nil
	}
	rep = buildWriteReport(makeReq{FileID: 70, Language: "en"}, lines, nil, 20_000)
	if rep.Counts["run-on"] != 0 || rep.Counts["stretched"] != 0 || rep.Counts["lowercase"] != 1 {
		t.Errorf("no words: %v", rep.Counts)
	}
}

func TestWriteReportStore(t *testing.T) {
	s := newReportStore(t.TempDir(), t.Logf)
	s.now = func() time.Time { return time.Unix(1_800_000_000, 0) }
	s.putWrite(&writeReport{FileID: 70, Language: "pt-BR", Lines: 12})
	s.putWrite(&writeReport{FileID: 71, Language: "es-419"})
	s.putWrite(&writeReport{FileID: 72, Language: "zh-Hant"})
	s.putWrite(&writeReport{FileID: 70, Language: "en/../x"})
	s.putWrite(&writeReport{Language: "en"})
	if got, ok := s.getWrite(70, "pt-BR"); !ok || got.Lines != 12 || got.At != 1_800_000_000 {
		t.Errorf("got %+v %v", got, ok)
	}
	if _, ok := s.getWrite(70, "../70-pt-BR"); ok {
		t.Error("a language that isn't a code read a file")
	}
	if ents, _ := os.ReadDir(s.dir); len(ents) != 3 {
		t.Errorf("files %v", ents)
	}
	for _, k := range []struct {
		id   int64
		lang string
	}{{71, "es-419"}, {72, "zh-Hant"}} {
		if _, ok := s.getWrite(k.id, k.lang); !ok {
			t.Errorf("%d %s not kept", k.id, k.lang)
		}
	}
	// A written report is never taken for a sync report of a title.
	if got := s.forTitle(0, 10); len(got) != 0 {
		t.Errorf("forTitle read %d written reports", len(got))
	}
}

func TestPageWriteReport(t *testing.T) {
	s := newReportStore(t.TempDir(), t.Logf)
	s.putWrite(&writeReport{FileID: 70, Language: "en", Spots: []writeSpot{{Text: `</script><b>`}}})
	p := newPageServer(nil, func() any { return statusData{} }, t.Logf)
	p.reports = s
	f := p.ask(context.Background(), "report-write-70-en.js")
	if body := string(f.Body); f.Status != 200 || f.Type != typeJS || !strings.HasPrefix(body, "whisperWriteReport({") || strings.ContainsAny(body, "<>") {
		t.Fatalf("report-write-70-en.js: %d %q", f.Status, body)
	}
	if f := p.ask(context.Background(), "report-write-70-pt-BR.js"); string(f.Body) != "whisperWriteReport(null, \"70/pt-BR\");\n" {
		t.Errorf("none: %q", f.Body)
	}
	if f := p.ask(context.Background(), "report-write-70-es-419.js"); string(f.Body) != "whisperWriteReport(null, \"70/es-419\");\n" {
		t.Errorf("es-419: %q", f.Body)
	}
	for _, bad := range []string{"report-write-0-en.js", "report-write-070-en.js", "report-write-70-EN.js", "report-write-70-e.js", "report-write-70-en-u.js",
		"report-write-70-.js", "report-write-70-en.js.js", "report-write-70-../x.js", "report-write-70-en-toolongcode.js"} {
		if f := p.ask(context.Background(), bad); f.Status != http.StatusNotFound {
			t.Errorf("%q answered %d", bad, f.Status)
		}
	}
	if !strings.Contains(string(statusScript), "'report-write-' + id + '-' + lang + '.js'") || !strings.Contains(string(statusScript), "Number.isSafeInteger(x.file_id) && x.file_id > 0 &&") ||
		!strings.Contains(string(statusScript), `/^[a-z]{2,3}(-[A-Za-z0-9]{2,8})?$/.test(x.language || '')`) {
		t.Error("status.js must load report-write files from a checked id and language only")
	}
}

// A make that writes a subtitle keeps its report.
func TestMakeKeepsWriteReport(t *testing.T) {
	r := newMakeRig(t, 5*60_000)
	r.m.reports = newReportStore(r.m.dataDir, t.Logf)
	if _, err := r.run(); err != nil {
		t.Fatal(err)
	}
	rep, ok := r.m.reports.getWrite(70, "en")
	if !ok || rep.Lines == 0 || len(rep.Chunks) != 4 || rep.File != "Film (2020).mkv" || rep.DurationMs != 5*60_000 {
		t.Fatalf("report %+v %v", rep, ok)
	}
}

// Each line keeps the words of the segment it was made from, before lines
// are nudged apart: a pause between two segments' lines is never read as
// a pause inside one, and lines merged for being short keep both their
// words.
func TestBuildSRTLinesKeepWords(t *testing.T) {
	segs := []tSeg{
		{StartMs: 1000, EndMs: 1600, Text: "Hi.", Words: []tWord{{1000, 1400, " Hi."}}},
		// Starts 2.4 s after the last word: a new segment, its own line.
		{StartMs: 3800, EndMs: 6000, Text: "Where are you going tonight?", Words: []tWord{{3800, 4100, " Where"}, {4150, 4400, " are"}, {4450, 4700, " you"}, {4750, 5100, " going"}, {5150, 5800, " tonight?"}}},
		// Two short lines close together: merged, words of both kept.
		{StartMs: 20_000, EndMs: 20_400, Text: "Yes.", Words: []tWord{{20_000, 20_300, " Yes."}}},
		{StartMs: 20_500, EndMs: 20_900, Text: "No.", Words: []tWord{{20_500, 20_800, " No."}}},
	}
	_, n, lines, err := buildSRTLines(segs, 60_000)
	if err != nil {
		t.Fatal(err)
	}
	if n != len(lines) || len(lines) != 3 {
		t.Fatalf("%d lines: %+v", len(lines), lines)
	}
	if len(lines[0].words) != 1 || len(lines[1].words) != 5 || len(lines[2].words) != 2 {
		t.Errorf("words per line %d %d %d, want 1 5 2", len(lines[0].words), len(lines[1].words), len(lines[2].words))
	}
	if rep := buildWriteReport(makeReq{FileID: 1, Language: "en"}, lines, nil, 60_000); rep.Counts["run-on"] != 0 {
		t.Errorf("a pause between two lines read as a run-on: %v", rep.Counts)
	}
}
