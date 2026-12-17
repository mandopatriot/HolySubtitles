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
	segs := []tSeg{
		{StartMs: 0, EndMs: 3000, Words: []tWord{{0, 400, "Fine,"}, {500, 900, "thanks."}}},
		{StartMs: 4000, EndMs: 9000, Words: []tWord{{4000, 4300, "Come"}, {4400, 4800, "in."}, {7300, 7600, "Sit"}, {7700, 8100, "down."}}},
		{StartMs: 10_000, EndMs: 14_000, Words: []tWord{{10_000, 13_000, "Well."}}},
	}
	chunks := []writeChunk{{StartMs: 0, EndMs: 90_000, Dropped: 2}, {StartMs: 90_000, EndMs: 180_000, Fillers: 1}}
	rep := buildWriteReport(makeReq{FileID: 70, Language: "en", Path: "Film (2020)/Film (2020).mkv"}, cues, segs, chunks, 180_000)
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
	// Without word times (phrase timings), only the lowercase rule runs.
	rep = buildWriteReport(makeReq{FileID: 70, Language: "en"}, cues, []tSeg{{StartMs: 0, EndMs: 20_000}}, nil, 20_000)
	if rep.Counts["run-on"] != 0 || rep.Counts["stretched"] != 0 || rep.Counts["lowercase"] != 1 {
		t.Errorf("no words: %v", rep.Counts)
	}
}

func TestWriteReportStore(t *testing.T) {
	s := newReportStore(t.TempDir(), t.Logf)
	s.now = func() time.Time { return time.Unix(1_800_000_000, 0) }
	s.putWrite(&writeReport{FileID: 70, Language: "pt-BR", Lines: 12})
	s.putWrite(&writeReport{FileID: 70, Language: "en/../x"})
	s.putWrite(&writeReport{Language: "en"})
	if got, ok := s.getWrite(70, "pt-BR"); !ok || got.Lines != 12 || got.At != 1_800_000_000 {
		t.Errorf("got %+v %v", got, ok)
	}
	if _, ok := s.getWrite(70, "../70-pt-BR"); ok {
		t.Error("a language that isn't a code read a file")
	}
	if ents, _ := os.ReadDir(s.dir); len(ents) != 1 || ents[0].Name() != "w70-pt-BR.json" {
		t.Errorf("files %v", ents)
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
	if f := p.ask(context.Background(), "report-write-70-pt-BR.js"); string(f.Body) != "whisperWriteReport(null);\n" {
		t.Errorf("none: %q", f.Body)
	}
	for _, bad := range []string{"report-write-0-en.js", "report-write-070-en.js", "report-write-70-EN.js", "report-write-70-e.js", "report-write-70-en-us.js",
		"report-write-70-.js", "report-write-70-en.js.js", "report-write-70-../x.js"} {
		if f := p.ask(context.Background(), bad); f.Status != http.StatusNotFound {
			t.Errorf("%q answered %d", bad, f.Status)
		}
	}
	if !strings.Contains(string(statusScript), "'report-write-' + id + '-' + lang + '.js'") || !strings.Contains(string(statusScript), "Number.isSafeInteger(x.file_id) && x.file_id > 0 &&") ||
		!strings.Contains(string(statusScript), `/^[a-z]{2,3}(-[A-Z]{2})?$/.test(x.language || '')`) {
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
