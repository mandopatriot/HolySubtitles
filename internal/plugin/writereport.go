package plugin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"unicode"
)

// A written report says, for a subtitle written from the audio, what a
// person reading it would trip over: lines run together, text over long
// silences, streams with no capitals or punctuation, and what was dropped.
// The lowercase rule is Whisper-Pro-ASR's scripts/subtitle_checks.py
// (lowercase_streams); the others use the word times the plugin kept in
// place of the human reference the script compares with, since a subtitle
// written from the audio has none in its language.
const (
	lowercaseRunMin = 3    // lowercase lines in a row that make a stream
	lowercaseWords  = 3    // words a line needs to count
	runOnGapMs      = 2000 // a pause this long inside one line: two lines run together
	stretchedWordMs = 2000 // a word this long: text over a silence
	writeSpotsMax   = 100  // spots kept
)

// writeReport is one written subtitle's report, saved as
// reports/w<file id>-<language>.json.
type writeReport struct {
	At         int64        `json:"at"`
	FileID     int64        `json:"file_id"`
	File       string       `json:"file"` // the video's file name only
	Language   string       `json:"language"`
	DurationMs int64        `json:"duration_ms"`
	Lines      int          `json:"lines"`
	Chunks     []writeChunk `json:"chunks"`
	// Counts by kind: "lowercase" (streams), "run-on", "stretched".
	Counts map[string]int `json:"counts"`
	Spots  []writeSpot    `json:"spots,omitempty"` // by time, at most writeSpotsMax
	// Dropped and Fillers: segments left out as not speech, and as filler
	// at a piece's edge.
	Dropped int `json:"dropped"`
	Fillers int `json:"fillers"`
}

// writeChunk is one piece heard, with what was left out of it.
type writeChunk struct {
	StartMs int64 `json:"start_ms"`
	EndMs   int64 `json:"end_ms"`
	Dropped int   `json:"dropped,omitempty"`
	Fillers int   `json:"fillers,omitempty"`
}

// writeSpot is a place worth reading.
type writeSpot struct {
	AtMs  int64  `json:"at_ms"`
	Kind  string `json:"kind"`
	Lines int    `json:"lines,omitempty"` // a stream's length
	Text  string `json:"text"`
}

var (
	// As subtitle_checks.py: Unicode letters and digits with inner
	// apostrophes, sentence punctuation, and formatting tags.
	scWord     = regexp.MustCompile(`[\p{L}\p{N}]+(?:'[\p{L}\p{N}]+)*`)
	scSentence = regexp.MustCompile(`[.,!?;:]`)
	scTag      = regexp.MustCompile(`<[^>]+>|\{\\[^}]*\}`)
)

// lettersWithoutCapitals: lowercase letters and no capital. Scripts with no
// case (Hangul, Arabic) have neither, so they never match.
func lettersWithoutCapitals(s string) bool {
	lower, upper := false, false
	for _, r := range s {
		lower = lower || unicode.IsLower(r)
		upper = upper || unicode.IsUpper(r)
	}
	return lower && !upper
}

// lowercaseLine: three or more words, letters but no capital, and no
// sentence punctuation (subtitle_checks.py is_lowercase_line).
func lowercaseLine(text string) bool {
	text = scTag.ReplaceAllString(text, "")
	return lettersWithoutCapitals(text) && !scSentence.MatchString(text) && len(scWord.FindAllString(text, -1)) >= lowercaseWords
}

// lowercaseStreams is the runs of lowercaseRunMin or more lowercase lines
// in a row, as [first, last] line indexes. One alone is usually a line
// that goes on from the one before.
func lowercaseStreams(cues []Cue) [][2]int {
	var out [][2]int
	run := -1
	for i := 0; i <= len(cues); i++ {
		if i < len(cues) && lowercaseLine(cues[i].Text) {
			if run < 0 {
				run = i
			}
			continue
		}
		if run >= 0 && i-run >= lowercaseRunMin {
			out = append(out, [2]int{run, i - 1})
		}
		run = -1
	}
	return out
}

// wordsIn is the words heard within a line's time.
func wordsIn(c Cue, words []tWord) []tWord {
	var out []tWord
	for _, w := range words {
		if w.StartMs >= c.StartMs && w.StartMs < c.EndMs {
			out = append(out, w)
		}
	}
	return out
}

// buildWriteReport checks a written subtitle's lines against the words the
// plugin kept. segs and chunks are what the make heard.
func buildWriteReport(r makeReq, cues []Cue, segs []tSeg, chunks []writeChunk, durMs int64) *writeReport {
	rep := &writeReport{FileID: r.FileID, File: filepath.Base(r.Path), Language: r.Language, DurationMs: durMs,
		Lines: len(cues), Chunks: chunks, Counts: map[string]int{"lowercase": 0, "run-on": 0, "stretched": 0}}
	for _, ch := range chunks {
		rep.Dropped += ch.Dropped
		rep.Fillers += ch.Fillers
	}
	var words []tWord
	for _, s := range segs {
		words = append(words, s.Words...)
	}
	var spots []writeSpot
	for _, run := range lowercaseStreams(cues) {
		rep.Counts["lowercase"]++
		spots = append(spots, writeSpot{AtMs: cues[run[0]].StartMs, Kind: "lowercase", Lines: run[1] - run[0] + 1, Text: excerpt(cues[run[0]].Text)})
	}
	if len(words) > 0 {
		for _, c := range cues {
			ws := wordsIn(c, words)
			runOn, stretched := false, false
			for i, w := range ws {
				if i > 0 && w.StartMs-ws[i-1].EndMs > runOnGapMs {
					runOn = true
				}
				if w.EndMs-w.StartMs > stretchedWordMs {
					stretched = true
				}
			}
			if runOn {
				rep.Counts["run-on"]++
				spots = append(spots, writeSpot{AtMs: c.StartMs, Kind: "run-on", Text: excerpt(c.Text)})
			}
			if stretched {
				rep.Counts["stretched"]++
				spots = append(spots, writeSpot{AtMs: c.StartMs, Kind: "stretched", Text: excerpt(c.Text)})
			}
		}
	}
	sortSpots(spots)
	if len(spots) > writeSpotsMax {
		spots = spots[:writeSpotsMax]
	}
	rep.Spots = spots
	return rep
}

func sortSpots(s []writeSpot) {
	for i := 1; i < len(s); i++ { // insertion sort: small, and stable
		for j := i; j > 0 && s[j].AtMs < s[j-1].AtMs; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// writeReportName is the file a written report is kept in.
func writeReportName(fileID int64, lang string) string {
	return "w" + strconv.FormatInt(fileID, 10) + "-" + lang + ".json"
}

// writeLangRe is a HolyArrs language code as it may appear in a file name.
var writeLangRe = regexp.MustCompile(`^[a-z]{2,3}(?:-[A-Z]{2})?$`)

// putWrite saves a written report, replacing the earlier one for the file
// and language.
func (s *reportStore) putWrite(rep *writeReport) {
	if rep == nil || rep.FileID <= 0 || !writeLangRe.MatchString(rep.Language) {
		return
	}
	rep.At = s.now().Unix()
	b, err := json.Marshal(rep)
	if err == nil {
		if err = os.MkdirAll(s.dir, 0o700); err == nil {
			err = writeFileAtomic(s.dir, writeReportName(rep.FileID, rep.Language), b)
		}
	}
	if err != nil {
		if s.logf != nil {
			s.logf("saving the report of file %d, %s: %v", rep.FileID, rep.Language, err)
		}
		return
	}
	s.prune()
}

// getWrite reads the written report of a file and language.
func (s *reportStore) getWrite(fileID int64, lang string) (*writeReport, bool) {
	if !writeLangRe.MatchString(lang) {
		return nil, false
	}
	b, err := os.ReadFile(filepath.Join(s.dir, writeReportName(fileID, lang)))
	if err != nil {
		return nil, false
	}
	var rep writeReport
	if json.Unmarshal(b, &rep) != nil {
		return nil, false
	}
	return &rep, true
}
