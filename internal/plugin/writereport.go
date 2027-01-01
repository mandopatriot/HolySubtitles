package plugin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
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
	At     int64 `json:"at"`
	FileID int64 `json:"file_id"`
	// Key is the offer the subtitle was written for; TitleID and
	// SubtitleID are set once HolyArrs saved it (app.referenceWritten).
	Key        string `json:"key,omitempty"`
	TitleID    int64  `json:"title_id,omitempty"`
	SubtitleID int64  `json:"subtitle_id,omitempty"`
	// SHA256 is the file as HolyArrs saved it, set with the ids (see
	// syncReport.SHA256), or words when it may have changed before that.
	SHA256 string `json:"sha256,omitempty"`
	// Label names the video in a few words (titlelabel.go), set when a
	// page asks, not saved.
	Label  string `json:"label,omitempty"`
	Folder string `json:"folder,omitempty"` // the approved folder it is in
	// Outcome is set when the refresh list wrote it again.
	Outcome    string       `json:"outcome,omitempty"`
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
	// Damage is damageNote's sentence, also the note of the page's row.
	Damage string `json:"damage,omitempty"`
	// Ref is the reference checks, once a subtitle a person made for the
	// same video was there to compare with (added after HolyArrs saved
	// this one); nil before or without one.
	Ref *writeRef `json:"reference,omitempty"`
	// Score is what a reader would trip over, set when saved.
	Score *fitScore `json:"score,omitempty"`
}

// writeChunk is one piece heard, with what was left out of it.
type writeChunk struct {
	StartMs int64 `json:"start_ms"`
	EndMs   int64 `json:"end_ms"`
	Dropped int   `json:"dropped,omitempty"`
	Fillers int   `json:"fillers,omitempty"`
	// Unread is chunkFile.Unread: nothing is written there.
	Unread [][2]int64 `json:"unread,omitempty"`
}

// damageNote tells the owner where nothing is written because the video can't
// be read; "" when that is nowhere, or for less than a second.
func damageNote(chunks []writeChunk) string {
	var at [][2]int64
	for _, ch := range chunks {
		for _, u := range ch.Unread {
			if u[1]-u[0] >= 1000 {
				at = append(at, u)
			}
		}
	}
	if len(at) == 0 {
		return ""
	}
	places := ""
	if len(at) > 1 {
		places = fmt.Sprintf("in %d places, the first ", len(at))
	}
	return fmt.Sprintf("The video is damaged %sfrom %s to %s, so nothing is written there. Check that it plays there, or get the file again.",
		places, clockWord(at[0][0]), clockWord(at[0][1]))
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

// buildWriteReport checks a written subtitle's lines, each with the words
// it was made from (buildSRTLines), and chunks, what the make heard.
func buildWriteReport(r makeReq, lines []madeLine, chunks []writeChunk, durMs int64) *writeReport {
	cues := make([]Cue, len(lines))
	for i := range lines {
		cues[i] = lines[i].Cue
	}
	rep := &writeReport{FileID: r.FileID, Key: r.Key, File: filepath.Base(r.Path), Folder: r.Folder, Language: r.Language, DurationMs: durMs,
		Lines: len(cues), Chunks: chunks, Damage: damageNote(chunks), Counts: map[string]int{"lowercase": 0, "run-on": 0, "stretched": 0}}
	for _, ch := range chunks {
		rep.Dropped += ch.Dropped
		rep.Fillers += ch.Fillers
	}
	var spots []writeSpot
	for _, run := range lowercaseStreams(cues) {
		rep.Counts["lowercase"]++
		spots = append(spots, writeSpot{AtMs: cues[run[0]].StartMs, Kind: "lowercase", Lines: run[1] - run[0] + 1, Text: excerpt(cues[run[0]].Text)})
	}
	// With word timings: each line's own words. Without (phrase timings),
	// lines carry none and only the lowercase rule runs.
	for _, l := range lines {
		runOn, stretched := false, 0
		for i, w := range l.words {
			if i > 0 && w.StartMs-l.words[i-1].EndMs > runOnGapMs {
				runOn = true
			}
			if w.EndMs-w.StartMs > stretchedWordMs {
				stretched++
			}
		}
		if runOn {
			rep.Counts["run-on"]++
			spots = append(spots, writeSpot{AtMs: l.StartMs, Kind: "run-on", Text: excerpt(l.Text)})
		}
		if stretched > 0 {
			rep.Counts["stretched"] += stretched // words, one spot for the line
			spots = append(spots, writeSpot{AtMs: l.StartMs, Kind: "stretched", Text: excerpt(l.Text)})
		}
	}
	sort.SliceStable(spots, func(i, j int) bool { return spots[i].AtMs < spots[j].AtMs })
	if len(spots) > writeSpotsMax {
		spots = spots[:writeSpotsMax]
	}
	rep.Spots = spots
	return rep
}

// writeReportName is the file a written report is kept in.
func writeReportName(fileID int64, lang string) string {
	return "w" + strconv.FormatInt(fileID, 10) + "-" + lang + ".json"
}

// writeLangRe is a HolyArrs language code as it may appear in a file name:
// a base language and an optional region or script, such as pt-BR, es-419
// or zh-Hant.
var writeLangRe = regexp.MustCompile(`^[a-z]{2,3}(?:-[A-Za-z0-9]{2,8})?$`)

// putWrite saves a written report, replacing the earlier one for the file
// and language.
func (s *reportStore) putWrite(rep *writeReport) {
	if rep == nil || rep.FileID <= 0 || !writeLangRe.MatchString(rep.Language) {
		return
	}
	rep.At = s.now().Unix()
	rep.Score = scoreWrite(rep)
	name := writeReportName(rep.FileID, rep.Language)
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := json.Marshal(rep)
	if err == nil {
		if err = os.MkdirAll(s.dir, 0o700); err == nil {
			err = writeFileAtomic(s.dir, name, b)
		}
	}
	if err != nil {
		if s.logf != nil {
			s.logf("saving the report of file %d, %s: %v", rep.FileID, rep.Language, err)
		}
		return
	}
	s.indexLocked(name, writeEntryOf(name, rep))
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
	if rep.Score == nil || rep.Score.Version != scoreVersion {
		rep.Score = scoreWrite(&rep)
	}
	rep.Score.sortParts()
	return &rep, true
}

// wrote is the key of the subtitle written last for a file and language, as
// its report has it, or the index once the report is gone.
func (s *reportStore) wrote(fileID int64, lang string) (offerKey, bool) {
	key := ""
	if rep, ok := s.getWrite(fileID, lang); ok {
		key = rep.Key
	} else {
		s.mu.Lock()
		key = s.loadIndex().Keys[writeReportName(fileID, lang)]
		s.mu.Unlock()
	}
	k, err := parseKey(key)
	return k, err == nil
}

// Reference checks: with a subtitle a person made for the same video, in
// any language, its lines' timing marks where speech is. These are
// subtitle_checks.py's run_ons, dropouts and notes_on_spoken, the plugin's
// own reference standing in for the script's baseline run in dropouts.
const (
	refOverlapShare = 0.3    // a reference line is inside a written one when this much of it overlaps
	refRunOnLines   = 3      // a written line over this many reference lines runs them together
	refRunOnGapMs   = 2000   // or over two that far apart
	refWindowMs     = 30_000 // dropouts are counted in windows this long
	refWindowMin    = 4      // reference lines a window needs
	refNotes        = "♪♫"
)

// writeRef is what the reference checks found.
type writeRef struct {
	File     string  `json:"file"` // the reference's file name only
	Language string  `json:"language"`
	Lines    int     `json:"lines"`
	RunOns   int     `json:"run_ons"`
	Dropouts []int64 `json:"dropouts"` // window starts, ms
	Notes    int     `json:"notes_on_spoken"`
}

// refIndex finds the reference lines that touch a time span, quickly.
type refIndex struct {
	refs   []Cue // by start
	maxDur int64
}

func newRefIndex(refs []Cue) refIndex {
	r := append([]Cue(nil), refs...)
	sort.SliceStable(r, func(i, j int) bool { return r[i].StartMs < r[j].StartMs })
	var m int64
	for _, c := range r {
		m = max(m, c.EndMs-c.StartMs)
	}
	return refIndex{r, m}
}

// touching is the reference lines that start before end and end after
// start, plus margin, in order.
func (x refIndex) touching(start, end, margin int64) []Cue {
	lo := sort.Search(len(x.refs), func(i int) bool { return x.refs[i].StartMs >= start-margin-x.maxDur })
	var out []Cue
	for i := lo; i < len(x.refs) && x.refs[i].StartMs < end+margin; i++ {
		if x.refs[i].EndMs > start-margin {
			out = append(out, x.refs[i])
		}
	}
	return out
}

// refRunOn: the written line covers 3 or more reference lines, or 2 more
// than 2 s apart (subtitle_checks.py _is_run_on).
func refRunOn(c Cue, x refIndex) bool {
	var inside []Cue
	for _, r := range x.touching(c.StartMs, c.EndMs, 0) {
		shared := min(r.EndMs, c.EndMs) - max(r.StartMs, c.StartMs)
		if shared > 0 && float64(shared) >= refOverlapShare*float64(max(r.EndMs-r.StartMs, 10)) {
			inside = append(inside, r)
		}
	}
	return len(inside) >= refRunOnLines || len(inside) == 2 && inside[1].StartMs-inside[0].EndMs > refRunOnGapMs
}

// refDropouts is the starts of 30 s windows where the reference has 4 or
// more lines and the written subtitle at most a quarter as many.
func refDropouts(written, refs []Cue) []int64 {
	var end int64
	for _, r := range refs {
		end = max(end, r.EndMs)
	}
	if len(refs) == 0 {
		return nil
	}
	n := int(end/refWindowMs) + 1
	per := func(cs []Cue) []int {
		out := make([]int, n)
		for _, c := range cs {
			if i := int(c.StartMs / refWindowMs); i >= 0 && i < n {
				out[i]++
			}
		}
		return out
	}
	r, w := per(refs), per(written)
	var out []int64
	for i := range n {
		if r[i] >= refWindowMin && float64(w[i]) <= float64(r[i])/4 {
			out = append(out, int64(i)*refWindowMs)
		}
	}
	return out
}

// refNotesOnSpoken: a written line marked with music notes where every
// reference line it touches has none.
func refNotesOnSpoken(c Cue, x refIndex) bool {
	if !strings.ContainsAny(c.Text, refNotes) {
		return false
	}
	over := x.touching(c.StartMs, c.EndMs, 0)
	if len(over) == 0 {
		return false
	}
	for _, r := range over {
		if strings.ContainsAny(r.Text, refNotes) {
			return false
		}
	}
	return true
}

// addReference runs the reference checks on rep's written lines against
// refs, adding their counts and spots.
func (rep *writeReport) addReference(written, refs []Cue, refFile, refLang string) {
	x := newRefIndex(refs)
	ref := &writeRef{File: filepath.Base(refFile), Language: refLang, Lines: len(refs), Dropouts: []int64{}}
	var spots []writeSpot
	for _, c := range written {
		if refRunOn(c, x) {
			ref.RunOns++
			spots = append(spots, writeSpot{AtMs: c.StartMs, Kind: "ref-run-on", Text: excerpt(c.Text)})
		}
		if refNotesOnSpoken(c, x) {
			ref.Notes++
			spots = append(spots, writeSpot{AtMs: c.StartMs, Kind: "notes", Text: excerpt(c.Text)})
		}
	}
	for _, at := range refDropouts(written, refs) {
		ref.Dropouts = append(ref.Dropouts, at)
		spots = append(spots, writeSpot{AtMs: at, Kind: "dropout"})
	}
	rep.Ref = ref
	// Keep the spots already found, then these, by time, capped.
	rep.Spots = append(rep.Spots, spots...)
	sort.SliceStable(rep.Spots, func(i, j int) bool { return rep.Spots[i].AtMs < rep.Spots[j].AtMs })
	if len(rep.Spots) > writeSpotsMax {
		rep.Spots = rep.Spots[:writeSpotsMax]
	}
}
