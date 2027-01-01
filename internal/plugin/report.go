package plugin

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"whisper-subtitles/internal/media"
)

// A sync report says, for one checked subtitle, what a person checking it by
// eye would want to know: the fix, how far each window still is after it,
// which windows disagree, the lines that still start early or late, and how
// sure the check was. Everything comes from what the check heard anyway; the
// report only keeps it. It samples: the windows cover a part of the video,
// and the report says which.
const (
	reportsDirName  = "reports"
	reportsKeep     = 2000 // newest reports kept of each group (reportGroup)
	reportLinesMax  = 50   // lines listed as early or late
	reportExcerpt   = 70   // characters of a line's text kept
	reportLineOffMs = 300  // a line further off than this after the fix is listed
)

// syncReport is one check's report, saved as reports/<subtitle id>.json.
type syncReport struct {
	At         int64  `json:"at"` // Unix seconds
	SubtitleID int64  `json:"subtitle_id"`
	TitleID    int64  `json:"title_id"`
	FileID     int64  `json:"file_id"`
	Language   string `json:"language"`
	File       string `json:"file"` // the subtitle's file name only
	// Label names the video in a few words (titlelabel.go), set when a
	// page asks, not saved.
	Label  string `json:"label,omitempty"`
	Folder string `json:"folder,omitempty"` // the approved folder it is in
	// Video is the stamp of the video as checked: another cut saved over it
	// keeps its id in HolyArrs.
	Video   fileStamp `json:"video,omitzero"`
	Outcome string    `json:"outcome"` // as on the status page
	Note    string    `json:"note,omitempty"`
	Timing  string    `json:"timing,omitempty"` // "words" or "phrases"
	// ByVoice: the subtitle's language isn't in the audio, so it was checked
	// by when somebody speaks (voicealone.go). No window or line is measured
	// then, and Timing is empty.
	ByVoice bool `json:"by_voice,omitempty"`
	// Fix is what was sent (or would be, with Check only); nil when nothing
	// was. Errors after the fix are measured against it, or against the
	// subtitle as it is without one.
	Fix        *SyncFix       `json:"fix,omitempty"`
	DurationMs int64          `json:"duration_ms"`
	HeardMs    int64          `json:"heard_ms"` // video covered by windows heard in the language, or with a voice
	Windows    []reportWindow `json:"windows"`
	// Lines measured: lines matched to speech heard with word timings. With
	// phrase timings lines aren't measured one by one (phrase starts were
	// off by up to 0.5 s), only windows.
	LinesMeasured int          `json:"lines_measured"`
	LinesIn300    int          `json:"lines_in_300"`
	LinesIn1000   int          `json:"lines_in_1000"`
	Lines         []reportLine `json:"lines,omitempty"` // the furthest off, at most reportLinesMax
	// Confidence is nil when the check didn't get as far as a fit.
	Confidence *reportSure `json:"confidence,omitempty"`
	Fit        *reportFit  `json:"fit,omitempty"` // the integrity check's numbers
	// Unsent is a fix the check was sure of, as far as it was heard, but held
	// back. Fix is nil then, and the windows measure the file as it is.
	Unsent *unsentFix `json:"unsent,omitempty"`
	// PartOff: most of it is in sync as it is, but not a part (wrongPart).
	PartOff bool `json:"part_off,omitempty"`
	// PartPieces windows of that part heard its lines further off than a sync
	// can move them, by PartMs in the middle.
	PartPieces int   `json:"part_pieces,omitempty"`
	PartMs     int64 `json:"part_ms,omitempty"`
	// MaybeSpeed: it may run at an odd speed the check didn't put right, so
	// nothing turns it down: speedMaybe or speedUnheard, else "".
	MaybeSpeed string `json:"maybe_speed,omitempty"`
	// Kept: it went by what an earlier check heard of the video, so the refresh
	// list doesn't turn the subtitle down (errHearAnew).
	Kept bool `json:"kept,omitempty"`
	// Unconfirmed is the most lines at any one break the check couldn't
	// place for sure.
	Unconfirmed int `json:"unconfirmed,omitempty"`
	// Forced subtitles hold only some lines on purpose: they get no score.
	Forced bool `json:"forced,omitempty"`
	// Kind is who made the subtitle and how HolyArrs got it (see
	// subtitleKind), and HolyArrsScore HolyArrs's own score of it.
	Kind          string `json:"kind,omitempty"`
	HolyArrsScore *int   `json:"holyarrs_score,omitempty"`
	// NowID is the subtitle's id after the sync, which HolyArrs gives the
	// synced file.
	NowID int64 `json:"now_id,omitempty"`
	// Rules is checkRules of the version that made the check.
	Rules int `json:"rules,omitempty"`
	// SHA256 is the file as checked, or as HolyArrs's sync left it, so the
	// refresh list can tell whether it changed since (app.asChecked). Empty
	// in reports older versions saved.
	SHA256 string `json:"sha256,omitempty"`
	// Score is how well the subtitle fits the audio, set when saved.
	Score *fitScore `json:"score,omitempty"`
}

// unsentFix is what a check found and why it wasn't sent. The page has words
// for each.
type unsentFix struct {
	Why string `json:"why"`
	Ms  int64  `json:"ms"` // the shift, of several parts the furthest
	// Parts: it has several. Speed: it changes the frame rate too.
	Parts bool `json:"parts,omitempty"`
	Speed bool `json:"speed,omitempty"`
}

// The values of unsentFix.Why.
const (
	unsentPart   = "part unheard" // part of the video couldn't be heard (lostPart)
	unsentEnd    = "end unheard"  // too little of a short video's end was (endUnheard)
	unsentOdd    = "odd end"      // an end would be moved away from its speech (oddEnd)
	unsentShared = "shared file"  // a video of another length has the same file (otherCut)
	unsentBreak  = "break unsure" // a part or where it begins couldn't be confirmed (fixWithBreaks)
)

// unsent is r's fix, held back for why.
func (r FitResult) unsent(why string) *unsentFix {
	u := &unsentFix{Why: why, Ms: r.OffsetMs, Parts: len(r.Segments) > 1, Speed: r.FromFPS != 0}
	for _, g := range r.Segments {
		if abs64(g.OffsetMs) > abs64(u.Ms) {
			u.Ms = g.OffsetMs
		}
	}
	return u
}

// finish adds what the job knows after the check: the title, the outcome
// the status page shows, and who made the subtitle. The lines unsure at a
// break come from the check, so a send that failed still counts them.
func (rep *syncReport) finish(c Candidate, e syncEntry, o *syncOutcome, note string) {
	rep.Rules = checkRules
	rep.TitleID, rep.Outcome, rep.Note, rep.NowID = c.TitleID, e.Outcome, note, o.NowID
	rep.Unconfirmed, rep.Kind, rep.HolyArrsScore, rep.Forced = o.Unconfirmed, subtitleKind(c), c.Score, c.Forced
}

// subtitleKind: "site" for one HolyArrs fetched from a site on its own and
// a person made, "machine" for a machine translation, "chosen" for one a
// person chose, or a file HolyArrs didn't fetch.
func subtitleKind(c Candidate) string {
	switch {
	case c.Machine:
		return "machine"
	case c.Fetched:
		return "site"
	}
	return "chosen"
}

// reportWindow is one window heard.
type reportWindow struct {
	StartMs int64 `json:"start_ms"`
	EndMs   int64 `json:"end_ms"`
	// State: "measured", "no match" (heard in the language, no line
	// matched), "language" (another language, or unsure), "lost". Checked by
	// the voice: "voice", "no voice" (too little to count) or "lost".
	State   string `json:"state"`
	Anchors int    `json:"anchors,omitempty"`
	// ErrMs is the median of (where a matched line was heard - where the
	// fix puts it), for a measured window: positive when the subtitle is
	// early there.
	ErrMs  int64 `json:"err_ms"`
	Agrees bool  `json:"agrees"` // within fitInlierTolMs of the median of all windows
}

// reportLine is a line still early or late after the fix.
type reportLine struct {
	AtMs  int64  `json:"at_ms"`  // where the fix puts it in the video
	ErrMs int64  `json:"err_ms"` // positive: it starts before the speech
	Text  string `json:"text"`
}

// reportSure is the numbers the sync decided by, beside what it needs.
type reportSure struct {
	LangWindows  int     `json:"lang_windows"`
	Usable       int     `json:"usable"`
	Inliers      int     `json:"agreeing"`
	NeedInliers  int     `json:"need_agreeing"`
	NeedShare    float64 `json:"need_share"`
	FitAfter     float64 `json:"fit_after"`
	NeedFitAfter float64 `json:"need_fit_after"`
	SpreadMs     int64   `json:"spread_ms"`
}

// reportFit is the integrity check's numbers.
type reportFit struct {
	Judged  bool     `json:"judged"`
	Flags   []string `json:"flags,omitempty"`
	Speech  int      `json:"speech_windows"`
	Density float64  `json:"density"`
	Match   float64  `json:"match"`
	// Speech windows no line covers, and of those, the ones after the
	// last line.
	Uncovered int `json:"uncovered"`
	Tail      int `json:"tail"`
	// OtherVersion: it doesn't match the speech, and may follow another
	// version than the audio heard. It says which.
	OtherVersion string `json:"other_version,omitempty"`
}

// fixedAt is where fix puts a subtitle time ms in the video, as HolyArrs's
// Sync applies it: the break by the line's own time, then the frame rate,
// then the shift.
func fixedAt(fix SyncFix, ms int64) int64 {
	off := fix.OffsetMS
	for _, b := range fix.Breaks {
		if ms >= b.FromMS {
			off = b.OffsetMS
		}
	}
	if fix.FromFPS != 0 && fix.ToFPS != 0 {
		ms = int64(float64(ms)*fix.FromFPS/fix.ToFPS + 0.5)
	}
	return ms + off
}

// buildReport keeps what a check heard and decided. fix is nil when nothing
// was sent; r and ig are nil when the check didn't get that far.
func buildReport(c Candidate, cues []Cue, wins []WindowText, durMs int64, r *FitResult, fix *SyncFix, ig *integrity) *syncReport {
	rep := &syncReport{SubtitleID: c.SubtitleID, TitleID: c.TitleID, FileID: c.FileID, Language: c.Language,
		File: filepath.Base(c.SubRel), DurationMs: durMs, ByVoice: ig != nil && ig.byVoice}
	var use SyncFix
	if fix != nil {
		f := *fix
		rep.Fix, use = &f, f
	}
	want := media.BaseLanguage(c.Language)
	counts := make([]bool, len(wins))
	for i, w := range wins {
		counts[i] = !rep.ByVoice && w.Err == nil && want != "" && media.BaseLanguage(w.Tr.Language) == want && w.Tr.Probability >= fitLangProbMin
	}
	words := wordTimings(wins, counts)
	switch {
	case words:
		rep.Timing = "words"
	case !rep.ByVoice:
		rep.Timing = "phrases"
	}
	k := 1.0
	if r != nil {
		rep.PartOff, rep.PartPieces, rep.PartMs = r.partOff, r.partPieces, r.partMs
		// A frame rate the sync didn't send isn't used to match lines
		// either: without a fix, the subtitle is measured as it is.
		if r.k != 0 && fix != nil {
			k = r.k
		}
		need := fitMinInliers
		if r.FromFPS != 0 {
			need = fitMinInliersFPS // a frame-rate change needs more
		}
		rep.Confidence = &reportSure{LangWindows: r.LangWindows, Usable: r.Usable, Inliers: r.Inliers, NeedInliers: need,
			NeedShare: fitMinInlierShare, FitAfter: r.FitAfter, NeedFitAfter: fitMinFitShare, SpreadMs: r.SpreadMs}
		if r.odd {
			rep.Confidence.NeedInliers, rep.Confidence.NeedShare, rep.Confidence.NeedFitAfter = rateAfter, rateMost, rateOn
		}
	}
	// Each matched line: where it was heard against where the fix puts it.
	errs := make([][]float64, len(wins))
	perCue := map[int]int64{}
	for _, a := range anchorsFor(candidates(cues), wins, counts, k, words) {
		e := int64(math.Round(a.at)) - fixedAt(use, cues[a.first].StartMs)
		errs[a.window] = append(errs[a.window], float64(e))
		if words {
			if old, ok := perCue[a.first]; !ok || abs64(e) < abs64(old) {
				perCue[a.first] = e // a line matched twice counts where it fits best
			}
		}
	}
	var medians []float64
	for i, w := range wins {
		rw := reportWindow{StartMs: w.BaseMs, EndMs: w.BaseMs + windowSpanMs(w)}
		switch {
		case w.Err != nil:
			rw.State = "lost"
		case rep.ByVoice && len(newVoice(voicePieces(wins[i:i+1]), voiceStepMs).pieces) > 0:
			rw.State = "voice"
		case rep.ByVoice:
			rw.State = "no voice"
		case !counts[i]:
			rw.State = "language"
		case len(errs[i]) == 0:
			rw.State = "no match"
		default:
			rw.State, rw.Anchors = "measured", len(errs[i])
			rw.ErrMs = int64(math.Round(median(errs[i])))
			medians = append(medians, float64(rw.ErrMs))
		}
		rep.Windows = append(rep.Windows, rw)
	}
	if len(medians) > 0 {
		mid := median(medians)
		for i := range rep.Windows {
			if rep.Windows[i].State == "measured" {
				rep.Windows[i].Agrees = math.Abs(float64(rep.Windows[i].ErrMs)-mid) <= fitInlierTolMs
			}
		}
	}
	rep.HeardMs = heardSpan(rep.Windows)
	for ci, e := range perCue {
		rep.LinesMeasured++
		if abs64(e) <= reportLineOffMs {
			rep.LinesIn300++
		}
		if abs64(e) <= 1000 {
			rep.LinesIn1000++
		}
		if abs64(e) > reportLineOffMs {
			rep.Lines = append(rep.Lines, reportLine{AtMs: fixedAt(use, cues[ci].StartMs), ErrMs: e, Text: excerpt(cues[ci].Text)})
		}
	}
	// The furthest off first, then by time; at most reportLinesMax.
	sort.Slice(rep.Lines, func(i, j int) bool {
		a, b := abs64(rep.Lines[i].ErrMs), abs64(rep.Lines[j].ErrMs)
		if a != b {
			return a > b
		}
		return rep.Lines[i].AtMs < rep.Lines[j].AtMs
	})
	if len(rep.Lines) > reportLinesMax {
		rep.Lines = rep.Lines[:reportLinesMax]
	}
	if ig != nil {
		rep.Fit = &reportFit{Judged: ig.Judged, Flags: ig.Flags, Speech: ig.Speech, Density: ig.Density, Match: ig.Match,
			Uncovered: ig.Uncovered, Tail: ig.Tail, OtherVersion: ig.OtherVersion}
	}
	return rep
}

// windowSpanMs is how much of the video a window's answer covers: the
// audio Whisper decoded, or what was sent when it didn't say.
func windowSpanMs(w WindowText) int64 {
	if w.Tr.Duration > 0 {
		return int64(w.Tr.Duration * 1000)
	}
	return w.endMs(media.WindowMs) - w.BaseMs
}

// heardSpan is the video covered by windows heard in the language, or with a
// voice, with overlaps (refine windows) counted once.
func heardSpan(ws []reportWindow) int64 {
	var spans [][2]int64
	for _, w := range ws {
		if w.State == "measured" || w.State == "no match" || w.State == "voice" {
			spans = append(spans, [2]int64{w.StartMs, w.EndMs})
		}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i][0] < spans[j][0] })
	var total, end int64 = 0, math.MinInt64
	for _, s := range spans {
		if s[0] > end {
			total += s[1] - s[0]
		} else if s[1] > end {
			total += s[1] - end
		}
		end = max(end, s[1])
	}
	return total
}

// excerpt is a line's text on one line, at most reportExcerpt characters.
func excerpt(s string) string {
	s = strings.Join(strings.Fields(hiNotes.ReplaceAllString(s, " ")), " ")
	if utf8.RuneCountInString(s) <= reportExcerpt {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:reportExcerpt-1])) + "…"
}

// reportStore keeps the newest reports in the data folder.
type reportStore struct {
	dir  string
	now  func() time.Time
	logf func(string, ...any)
	// mu guards index, the scores of the reports kept (reportindex.go),
	// and is held over each save, so the index follows the files.
	mu    sync.Mutex
	index *reportIndex
	// versions are HolyArrs's names for the Versions of the files last read of
	// titles with several, by file (noteVersions).
	versions map[int64]string
}

func newReportStore(dataDir string, logf func(string, ...any)) *reportStore {
	return &reportStore{dir: filepath.Join(dataDir, reportsDirName), now: time.Now, logf: logf, versions: map[int64]string{}}
}

// put saves rep, replacing the subtitle's earlier one, and keeps the
// newest reportsKeep of its group.
func (s *reportStore) put(rep *syncReport) {
	if rep == nil || rep.SubtitleID <= 0 {
		return
	}
	rep.At = s.now().Unix()
	rep.Score = scoreSync(rep)
	name := strconv.FormatInt(rep.SubtitleID, 10) + ".json"
	// One save at a time, so the index follows the files: a save's pruning
	// and its index update can't cross another's.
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
			s.logf("saving the report of subtitle %d: %v", rep.SubtitleID, err)
		}
		// The page would show the earlier one as this check's. The index file
		// isn't saved: where it can't be either, saveIndex removes it, with what
		// no report holds. The next start leaves out what has no file (loadIndex).
		x := s.loadIndex()
		_ = os.Remove(filepath.Join(s.dir, name))
		delete(x.Entries, name)
		return
	}
	s.indexLocked(name, syncEntryOf(name, rep))
}

// remove drops the report of subtitle id, for a check that ended before it
// heard anything: an older report would describe a check the status page
// no longer shows.
func (s *reportStore) remove(id int64) {
	if id > 0 {
		name := strconv.FormatInt(id, 10) + ".json"
		s.mu.Lock()
		defer s.mu.Unlock()
		_ = os.Remove(filepath.Join(s.dir, name))
		s.indexLocked(name, nil) // also when the file was already gone
	}
}

// get reads the report of subtitle id; false when there is none.
func (s *reportStore) get(id int64) (*syncReport, bool) {
	b, err := os.ReadFile(filepath.Join(s.dir, strconv.FormatInt(id, 10)+".json"))
	if err != nil {
		return nil, false
	}
	var rep syncReport
	if json.Unmarshal(b, &rep) != nil {
		return nil, false
	}
	if rep.Score == nil || rep.Score.Version != scoreVersion {
		rep.Score = rescore(&rep) // saved before these weights
	}
	rep.Score.sortParts()
	return &rep, true
}

// forTitle is the newest reports (at most n) of a title's subtitles. Only
// these are read: a page waits for them, and thousands may be kept.
func (s *reportStore) forTitle(titleID int64, n int) []*syncReport {
	out := []*syncReport{}
	saved := map[*syncReport]time.Time{} // the file's time, finer than At
	var ids []int64
	s.mu.Lock()
	for name, e := range s.loadIndex().Entries {
		if id, err := strconv.ParseInt(strings.TrimSuffix(name, ".json"), 10, 64); err == nil && e.TitleID == titleID {
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()
	for _, id := range ids {
		if rep, ok := s.get(id); ok && rep.TitleID == titleID {
			out = append(out, rep)
			if fi, err := os.Stat(filepath.Join(s.dir, strconv.FormatInt(id, 10)+".json")); err == nil {
				saved[rep] = fi.ModTime()
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].At != out[j].At {
			return out[i].At > out[j].At
		}
		if a, b := saved[out[i]], saved[out[j]]; !a.Equal(b) {
			return a.After(b)
		}
		return out[i].SubtitleID > out[j].SubtitleID
	})
	return out[:min(len(out), n)]
}

// reportGroup is what the report named name counts with: "written" ones, which
// can't be made again, or checks (""). So many of one never push out another's.
func reportGroup(name string) string {
	if strings.HasPrefix(name, "w") {
		return "written"
	}
	return ""
}

// prune removes all but the newest reportsKeep reports of each group, by save
// time, and says which, with the key of a written subtitle. The caller holds
// s.mu.
func (s *reportStore) prune() map[string]string {
	ents, err := os.ReadDir(s.dir)
	if err != nil || len(ents) <= reportsKeep {
		return nil
	}
	type f struct {
		name string
		mod  time.Time
	}
	var fs []f
	for _, e := range ents {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if fi, err := e.Info(); err == nil {
			fs = append(fs, f{e.Name(), fi.ModTime()})
		}
	}
	sort.Slice(fs, func(i, j int) bool { return fs[i].mod.After(fs[j].mod) })
	gone, kept := map[string]string{}, map[string]int{}
	for _, x := range fs {
		g := reportGroup(x.name)
		if kept[g]++; kept[g] <= reportsKeep {
			continue
		}
		key := ""
		if id, lang, ok := parseWriteName(x.name); ok && g == "written" {
			if rep, ok := s.getWrite(id, lang); ok {
				key = rep.Key
			}
		}
		if os.Remove(filepath.Join(s.dir, x.name)) == nil {
			gone[x.name] = key
		}
	}
	return gone
}
