package plugin

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// Candidate is a subtitle that passed every rule and may be checked against
// the audio.
type Candidate struct {
	TitleID    int64 // set by the job
	SubtitleID int64
	FileID     int64
	VideoRel   string // video path inside the Library folder
	SubRel     string // subtitle path inside the Library folder
	Language   string // HolyArrs code, such as en or pt-BR
	Format     string // srt, vtt, ass or ssa
	Score      *int
	// Again: this plugin synced it before, and it is checked once more.
	Again bool
	// Late: the check waited for room in a full queue (Job.Late).
	Late bool
	// Held is set when this row may have been put back by HolyArrs's undo
	// of a Sync fix: the held original of that fix, inside the Library
	// folder. An undo deletes it, so the row is left alone when it is gone
	// (see undoneSync).
	Held string
	// Forced subtitles hold only some lines on purpose, so the integrity
	// check leaves them out.
	Forced bool
	// Fetched: HolyArrs fetched it from a site on its own (not chosen by a
	// person) and a person made it, so it may be turned down. HolyArrs's own
	// translations are saved as fetched too, named by their translator and
	// source language, and turning one down would block that translator.
	Fetched bool
	// Machine: a machine made it (HolyArrs's translation, a site's machine
	// translation). Its wording is not the speech's, so it is never judged
	// for not matching the speech. It is checked and reported, but never
	// synced (machineNote).
	Machine bool
}

func (c Candidate) String() string {
	return fmt.Sprintf("subtitle %d (%s, %s)", c.SubtitleID, c.Language, c.SubRel)
}

// madeTranscribed is SubRow.Made for a subtitle written from the audio.
const madeTranscribed = "transcribed"

// retimeFormats are the formats HolyArrs's Sync can change (subtext.Retime).
var retimeFormats = map[string]bool{"srt": true, "vtt": true, "ass": true, "ssa": true}

// errRule marks a subtitle a rule leaves alone. The text names the rule.
var errRule = errors.New("left alone")

// checkRow applies the rules of plan (2)-5 to one row. kind is movie or
// episode; manual runs (check_titles) skip only the score rule. ours are the
// rows this plugin synced: with recheck_synced on, they may be checked again.
func checkRow(r SubRow, kind string, set Settings, manual bool, ours map[int64]bool) error {
	rule := func(f string, a ...any) error { return fmt.Errorf("%w: %s", errRule, fmt.Sprintf(f, a...)) }
	switch {
	case r.Place != "beside":
		return rule("it is not a file beside the video (%s)", r.Place)
	case r.State != "present":
		return rule("it is %s, not present", r.State)
	case r.RelativePath == nil || *r.RelativePath == "":
		return rule("it has no path")
	case r.Origin != "fetched" && r.Origin != "by_hand":
		// HolyArrs's Sync accepts any beside file, but a file HolyArrs did not
		// save is the owner's; it is never changed here.
		if r.Origin == "found" {
			return rule("it was already beside the video, so HolyArrs didn't save it")
		}
		return rule("HolyArrs did not save it (origin %s)", r.Origin)
	case len(r.Sync) > 0 && !(set.RecheckSynced && ours[r.ID]):
		if ours[r.ID] {
			return rule("this plugin already synced it (turn on Check subtitles this plugin synced again to check it once more)")
		}
		return rule("its timing was already changed once")
	case r.Made != nil && *r.Made == madeTranscribed:
		// Written from this video's own audio: its timing already is the
		// audio's, and checking it would only keep the server busy.
		return rule("it was written from the audio")
	}
	if f := format(*r.RelativePath); !retimeFormats[f] {
		return rule("HolyArrs can't change the timing of .%s files", f)
	}
	if manual {
		return nil
	}
	limit, which := set.ThresholdMovies, kind
	switch {
	case kind == "episode":
		limit = set.ThresholdEpisodes
	case scoreScale(r.ScoreParts) == scale14:
		limit, which = set.ThresholdMovies14, "movie (HolyArrs 1.4 scoring)"
	}
	if r.Score != nil && *r.Score >= limit {
		return rule("its score %d is at or above the %s threshold %d", *r.Score, which, limit)
	}
	return nil
}

// Which HolyArrs scoring made a score.
const (
	scaleOld = iota // before 1.4.0, or not known
	scale14         // 1.4.0 and newer
)

// oldOnlyParts are parts only HolyArrs before 1.4.0 scored.
var oldOnlyParts = map[string]bool{"codec": true, "audio": true, "trusted": true}

// scoreScale tells which scoring made a score from its parts. HolyArrs
// 1.4.0 (#2125) gives each part a state, drops the codec, audio and trusted
// parts, and weighs a movie's source and edition over its size, so a movie
// from the same group and source now scores 96 where it scored 83 before.
// Apart from hash matches (now 100), episodes moved by 2 points at most, so
// they keep one threshold. Parts that say neither, or none at all, count as
// the old scoring, whose threshold is the owner's own.
func scoreScale(parts []ScorePart) int {
	stated := false
	for _, p := range parts {
		if oldOnlyParts[p.Name] {
			return scaleOld
		}
		stated = stated || p.State != ""
	}
	if stated {
		return scale14
	}
	return scaleOld
}

// errUndone is the rule for a subtitle a person put back with HolyArrs's
// undo of a Sync fix: it is never synced again on the plugin's own, not by
// an event, a retry, a re-check or Check these titles.
var errUndone = fmt.Errorf("%w: a person undid its Sync fix in HolyArrs (use HolyArrs's Sync fix to sync it by hand)", errRule)

// holdingDir is HolyArrs's holding folder inside a Library folder
// (importer.HoldingDir), where a Sync fix keeps the text it replaced.
const holdingDir = ".holyarrs-replaced"

// undoneSync tells whether r may have been put back by HolyArrs's undo of a
// Sync fix (1.3.27), and gives the held original to look for; "" when not.
// A Sync fix saves a copy of the row with a sync record, holding the text it
// replaced at sync.original, and an undo saves a copy of the row from before
// the fix again at the same path, replacing the synced one, and deletes that
// held original. So r may be put back when the row it replaced, the newest
// earlier beside row at its path, is a synced row with a held original and
// the same subtitle as r: same site key, score, origin, language, forced,
// hearing impaired and made. The same subtitle saved again over a synced
// row matches too, but leaves the held original in place, so runJob
// decides by whether it is still there. Cleaning a put-back subtitle in
// HolyArrs saves one more copy of its row, so copies without a sync record
// are looked past. A row with its own sync record is left to checkRow.
func undoneSync(f FileView, r SubRow) string {
	if r.RelativePath == nil || len(r.Sync) > 0 {
		return ""
	}
	for id := r.ID; ; {
		var prev *SubRow
		for i := range f.Subtitles {
			o := &f.Subtitles[i]
			if o.ID >= id || o.Place != "beside" || o.RelativePath == nil || *o.RelativePath != *r.RelativePath {
				continue
			}
			if prev == nil || o.ID > prev.ID {
				prev = o
			}
		}
		if prev == nil || prev.State != "replaced" {
			return ""
		}
		same := eqStr(prev.SiteKey, r.SiteKey) && eqInt(prev.Score, r.Score) && eqStr(prev.Made, r.Made) &&
			prev.Origin == r.Origin && prev.Language == r.Language && prev.Forced == r.Forced && prev.HearingImpaired == r.HearingImpaired
		if !same {
			return ""
		}
		if len(prev.Sync) == 0 {
			id = prev.ID
			continue
		}
		// Without a held original (a fix before 1.3.27) HolyArrs can't undo it.
		held, _ := prev.Sync["original"].(string)
		if _, ok := prev.Sync["from_subtitle_id"]; !ok || !safeRel(held) || !strings.HasPrefix(held, holdingDir+"/") {
			return ""
		}
		return held
	}
}

// heldThere says the held original rel is still a file in the Library
// folder named folder. Anything else (gone, or no way to tell) counts as
// gone, so a put-back subtitle is never synced by mistake.
func heldThere(folders []Folder, folder, rel string) bool {
	for _, f := range folders {
		if f.Name != folder {
			continue
		}
		_, err := inside(f.Path, rel) // a regular file, really inside f
		return err == nil
	}
	return false
}

func eqStr(a, b *string) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
func eqInt(a, b *int) bool    { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

func format(p string) string {
	return strings.ToLower(strings.TrimPrefix(path.Ext(p), "."))
}

func candidate(f FileView, r SubRow) Candidate {
	return Candidate{SubtitleID: r.ID, FileID: f.FileID, VideoRel: f.RelativePath, SubRel: *r.RelativePath,
		Language: r.Language, Format: format(*r.RelativePath), Score: r.Score, Again: len(r.Sync) > 0,
		Held: undoneSync(f, r), Forced: r.Forced, Machine: r.Made != nil,
		Fetched: r.Origin == "fetched" && r.SiteKey != nil && *r.SiteKey != "" && r.Made == nil}
}

// pickForEvent finds the subtitle an event (or a retry) names and checks it.
func pickForEvent(files []FileView, j Job, set Settings, ours map[int64]bool) (Candidate, error) {
	for _, f := range files {
		if f.FileID != j.FileID {
			continue
		}
		if f.RelativePath == "" {
			return Candidate{}, fmt.Errorf("%w: file %d has no video path", errRule, f.FileID)
		}
		r := rowOf(f, j)
		switch {
		case r == nil:
			return Candidate{}, fmt.Errorf("%w: no present subtitle %s on file %d any more", errRule, j.Path, j.FileID)
		case j.Again && r.ID != j.SubtitleID && !(j.SubtitleID == 0 && ours[r.ID]):
			// Jobs of older versions have no id. Another subtitle there has
			// its own event, with the score rule a re-check doesn't have.
			return Candidate{}, fmt.Errorf("%w: the subtitle this plugin synced at %s was replaced since", errRule, j.Path)
		}
		if err := checkRow(*r, j.Kind, set, j.Manual, ours); err != nil {
			return Candidate{}, err
		}
		return candidate(f, *r), nil
	}
	return Candidate{}, fmt.Errorf("%w: title %d has no file %d any more", errRule, j.TitleID, j.FileID)
}

// rowOf is the present subtitle of f that j names: the one with its id, else
// the one at its path, else nil. When HolyArrs renamed the video while j
// waited, its subtitles moved along and only what follows the video's name
// stayed (.en.hi.srt), so then it is the one whose name ends the same.
func rowOf(f FileView, j Job) *SubRow {
	stem := strings.TrimSuffix(f.RelativePath, path.Ext(f.RelativePath))
	var at, moved *SubRow
	for i := range f.Subtitles {
		r := &f.Subtitles[i]
		if r.State != "present" || r.RelativePath == nil {
			continue
		}
		end, beside := strings.CutPrefix(*r.RelativePath, stem)
		switch {
		case r.ID == j.SubtitleID:
			return r
		case *r.RelativePath == j.Path:
			at = r
		case beside && strings.Count(end, ".") > 1 && strings.HasSuffix(j.Path, end):
			// .en.hi.srt also ends as .hi.srt, which is Hindi: the longest.
			if moved == nil || len(*r.RelativePath) > len(*moved.RelativePath) {
				moved = r
			}
		}
	}
	if at != nil {
		return at
	}
	return moved
}

// pickForTitle lists every subtitle of a title that passes the rules, for a
// check_titles run. skipped has one line for each beside subtitle left alone;
// rows that are not files (wishes, tracks inside the video) are not listed.
func pickForTitle(files []FileView, set Settings, ours map[int64]bool) (picked []Candidate, skipped []string) {
	for _, f := range files {
		for _, r := range f.Subtitles {
			if r.Place != "beside" || r.State != "present" {
				continue
			}
			if f.RelativePath == "" {
				skipped = append(skipped, fmt.Sprintf("subtitle %d: file %d has no video path", r.ID, f.FileID))
				continue
			}
			if err := checkRow(r, "", set, true, ours); err != nil {
				skipped = append(skipped, fmt.Sprintf("subtitle %d: %v", r.ID, err))
				continue
			}
			picked = append(picked, candidate(f, r))
		}
	}
	return picked, skipped
}
