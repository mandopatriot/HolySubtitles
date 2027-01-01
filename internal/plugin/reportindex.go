package plugin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The report index keeps each report's score and what the status page's
// "Could do with a refresh" list shows, about 200 bytes a report, so the
// list needs no report read. It is worked out again from the reports when
// it is missing or older than scoreVersion.
const (
	reportIndexName = "reports-index.json" // in the data folder, beside reports/
	// refreshBelow: a subtitle scoring under this is listed. Good subtitles
	// scored 80 or more, ones left over a second off 50 or less.
	refreshBelow = 70
	refreshMax   = 100 // entries the status page gets
	// indexSchema 2 added the ids the refresh actions need (now_id, and
	// title and subtitle ids for written reports).
	indexSchema = 2
)

// indexEntry is one report in the index.
type indexEntry struct {
	Key        string `json:"key"` // the report's file name
	SubtitleID int64  `json:"subtitle_id,omitempty"`
	NowID      int64  `json:"now_id,omitempty"` // the id after a sync
	FileID     int64  `json:"file_id,omitempty"`
	TitleID    int64  `json:"title_id,omitempty"`
	File       string `json:"file"`
	Version    string `json:"version,omitempty"` // of the video, when its title has several (noteVersions)
	Language   string `json:"language"`
	At         int64  `json:"at"`
	Outcome    string `json:"outcome,omitempty"`
	// Kind: "site", "machine", "chosen" (see subtitleKind) or "written".
	Kind     string `json:"kind"`
	HolyArrs *int   `json:"holyarrs_score,omitempty"`
	Score    int    `json:"score"`
	Sure     string `json:"sure"`
	Why      string `json:"why,omitempty"`
	// Action is what the refresh list's button does ("turn down" or
	// "write again"), set only for the status page (refresh.go).
	Action string `json:"action,omitempty"`
	// Gone: HolyArrs no longer had this subtitle when its title was last
	// read, so the list leaves it out (noteGone).
	Gone bool `json:"gone,omitempty"`
}

type reportIndex struct {
	Version int `json:"version"`
	// Schema is the entries' own layout, indexSchema; an older one is
	// worked out again from the reports.
	Schema  int                    `json:"schema"`
	Entries map[string]*indexEntry `json:"entries"`
	// Keys are the names HolyArrs knows written subtitles by whose reports
	// are gone (prune), by the report's file name: see reportStore.wrote.
	Keys map[string]string `json:"keys,omitempty"`
}

func syncEntryOf(name string, rep *syncReport) *indexEntry {
	sc := rep.Score
	if sc == nil {
		sc = scoreSync(rep)
	}
	return &indexEntry{Key: name, SubtitleID: rep.SubtitleID, NowID: rep.NowID, FileID: rep.FileID, TitleID: rep.TitleID, File: rep.File,
		Language: rep.Language, At: rep.At, Outcome: rep.Outcome, Kind: rep.Kind, HolyArrs: rep.HolyArrsScore,
		Score: sc.Score, Sure: sc.Sure, Why: sc.Why}
}

func writeEntryOf(name string, rep *writeReport) *indexEntry {
	sc := rep.Score
	if sc == nil {
		sc = scoreWrite(rep)
	}
	outcome := rep.Outcome
	if outcome == "" {
		outcome = "written"
	}
	return &indexEntry{Key: name, FileID: rep.FileID, TitleID: rep.TitleID, SubtitleID: rep.SubtitleID, File: rep.File, Language: rep.Language,
		At: rep.At, Outcome: outcome, Kind: "written", Score: sc.Score, Sure: sc.Sure, Why: sc.Why}
}

// loadIndex reads the index, or works it out again from the reports. A stop
// just between the two saves leaves it behind: it gets the reports it lacks and
// those saved after it, and loses those whose file is gone. The caller holds s.mu.
func (s *reportStore) loadIndex() *reportIndex {
	if s.index != nil {
		return s.index
	}
	path := filepath.Join(filepath.Dir(s.dir), reportIndexName)
	var x reportIndex
	var saved time.Time
	if fi, err := os.Stat(path); err == nil {
		saved = fi.ModTime()
	}
	changed := false
	var was map[string]*indexEntry
	if b, err := os.ReadFile(path); err != nil || json.Unmarshal(b, &x) != nil || x.Version != scoreVersion || x.Schema != indexSchema || !validIndex(x.Entries) {
		was = x.Entries // for what only the index knows: an update must not list again what is gone
		x, changed = reportIndex{Version: scoreVersion, Schema: indexSchema, Entries: map[string]*indexEntry{}, Keys: x.Keys}, true
	}
	ents, err := os.ReadDir(s.dir)
	there := map[string]bool{}
	for _, e := range ents {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasSuffix(name, ".json") {
			continue
		}
		there[name] = true
		old := x.Entries[name]
		if old != nil {
			if fi, err := e.Info(); err != nil || fi.ModTime().Before(saved) {
				continue
			}
		}
		var n *indexEntry
		if strings.HasPrefix(name, "w") {
			if id, lang, ok := parseWriteName(name); ok {
				if rep, ok := s.getWrite(id, lang); ok {
					n = writeEntryOf(name, rep)
				}
			}
		} else if id, err := strconv.ParseInt(strings.TrimSuffix(name, ".json"), 10, 64); err == nil {
			if rep, ok := s.get(id); ok {
				n = syncEntryOf(name, rep)
			}
		}
		if n == nil {
			continue
		}
		if old == nil {
			old = was[name]
		}
		if old != nil { // only the index knows these
			n.Gone, n.Version = old.Gone, old.Version
		}
		x.Entries[name], changed = n, true
	}
	if err == nil { // else they can't be seen
		for name := range x.Entries {
			if !there[name] {
				delete(x.Entries, name)
				changed = true
			}
		}
	}
	s.index = &x
	if changed {
		s.saveIndex()
	}
	return s.index
}

// validIndex: every entry is there and filed under its own key.
func validIndex(m map[string]*indexEntry) bool {
	if m == nil {
		return false
	}
	for k, e := range m {
		if e == nil || e.Key != k {
			return false
		}
	}
	return true
}

// parseWriteName reads w<file id>-<language>.json.
func parseWriteName(name string) (int64, string, bool) {
	id, lang, ok := strings.Cut(strings.TrimSuffix(strings.TrimPrefix(name, "w"), ".json"), "-")
	n, err := strconv.ParseInt(id, 10, 64)
	return n, lang, ok && err == nil && n > 0 && writeLangRe.MatchString(lang)
}

// saveIndex writes the index. When that fails the old file is removed, so
// the next start works the index out again rather than trusting a stale
// one. The caller holds s.mu.
func (s *reportStore) saveIndex() {
	b, err := json.Marshal(s.index)
	if err == nil {
		err = writeFileAtomic(filepath.Dir(s.dir), reportIndexName, b)
	}
	if err != nil {
		_ = os.Remove(filepath.Join(filepath.Dir(s.dir), reportIndexName))
		if s.logf != nil {
			s.logf("saving the report index: %v", err)
		}
	}
}

// indexLocked records entry, of a report just saved, and removes those over
// the limit, or drops key when entry is nil. The caller holds s.mu over the
// save.
func (s *reportStore) indexLocked(key string, entry *indexEntry) {
	x := s.loadIndex()
	if entry != nil {
		if v, ok := s.versions[entry.FileID]; ok {
			entry.Version = v
		} else if old := x.Entries[key]; old != nil && old.FileID == entry.FileID && old.TitleID == entry.TitleID {
			entry.Version = old.Version
		}
		x.Entries[key] = entry
		delete(x.Keys, key)
		for p, k := range s.prune() {
			delete(x.Entries, p)
			if k != "" {
				if x.Keys == nil {
					x.Keys = map[string]string{}
				}
				x.Keys[p] = k
			}
		}
	} else {
		delete(x.Entries, key)
	}
	s.saveIndex()
}

// setOutcome records what a refresh did to the report named key, in the
// report and its index entry.
func (s *reportStore) setOutcome(key, outcome string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	x := s.loadIndex()
	if e := x.Entries[key]; e != nil {
		e.Outcome = outcome
		s.saveIndex()
	}
	var rep any
	if id, lang, ok := parseWriteName(key); ok {
		if r, ok := s.getWrite(id, lang); ok {
			r.Outcome, rep = outcome, r
		}
	} else if id, err := strconv.ParseInt(strings.TrimSuffix(key, ".json"), 10, 64); err == nil {
		if r, ok := s.get(id); ok {
			r.Outcome, rep = outcome, r
		}
	}
	if rep != nil {
		if b, err := json.Marshal(rep); err == nil {
			_ = writeFileAtomic(s.dir, key, b)
		}
	}
}

// noteGone marks the reports of title's subtitles that files, what HolyArrs
// has of it now, no longer holds: replaced, removed or turned down since.
func (s *reportStore) noteGone(title int64, files []FileView) {
	there := map[int64]bool{}
	for _, f := range files {
		for _, r := range f.Subtitles {
			there[r.ID] = there[r.ID] || r.State == "present"
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for _, e := range s.loadIndex().Entries {
		if e.TitleID != title || e.SubtitleID == 0 {
			continue // or it is written but not saved yet
		}
		if gone := !there[e.SubtitleID] && !there[e.NowID]; gone != e.Gone {
			e.Gone, changed = gone, true
		}
	}
	if changed {
		s.saveIndex()
	}
}

// noteVersions notes which Version each report of title is of, by HolyArrs's
// name for it, while files, what HolyArrs has of the title now, are of several.
// Reports saved after this get theirs from it (indexLocked), so a job calls it
// before its checks: one with older files that ends later changes nothing.
func (s *reportStore) noteVersions(title int64, files []FileView) {
	several := versionCount(files) > 1
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range files {
		if delete(s.versions, f.FileID); several {
			s.versions[f.FileID] = f.VersionLabel
		}
	}
	changed := false
	for _, e := range s.loadIndex().Entries {
		if v := s.versions[e.FileID]; e.TitleID == title && e.Version != v {
			e.Version, changed = v, true
		}
	}
	if changed {
		s.saveIndex()
	}
}

// has says whether a report of the subtitle is kept.
func (s *reportStore) has(id int64) bool {
	_, ok := s.entry(strconv.FormatInt(id, 10) + ".json")
	return ok
}

// entry is what the index has of the report named key.
func (s *reportStore) entry(key string) (indexEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.loadIndex().Entries[key]; e != nil {
		return *e, true
	}
	return indexEntry{}, false
}

// writeTitle is the title of the written subtitle of fileID in lang, from
// the index: 0 until HolyArrs saved it (app.referenceWritten).
func (s *reportStore) writeTitle(fileID int64, lang string) int64 {
	if fileID <= 0 {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.loadIndex().Entries[writeReportName(fileID, lang)]; ok {
		return e.TitleID
	}
	return 0
}

// refreshList is the subtitles that could do with a refresh, lowest score
// first, at most n, and how many there are. A subtitle checked more than
// once (a new id after a sync, or an upgrade under the same name for the
// same video) counts by its newest report.
func (s *reportStore) refreshList(n int) ([]indexEntry, int) {
	s.mu.Lock()
	all := make([]indexEntry, 0, len(s.loadIndex().Entries))
	for _, e := range s.index.Entries {
		all = append(all, *e)
	}
	s.mu.Unlock()
	newest := map[string]indexEntry{}
	for _, e := range all {
		// A written report is kept per video and language already.
		k := e.Key
		if e.Kind != "written" {
			k = fmt.Sprintf("%s/%s/%s/%d/%d", e.Kind, e.Language, e.File, e.TitleID, e.FileID)
		}
		if o, ok := newest[k]; !ok || e.At > o.At || e.At == o.At && e.Key > o.Key {
			newest[k] = e
		}
	}
	out := []indexEntry{}
	for _, e := range newest {
		if !e.Gone && e.Sure != "none" && e.Score < refreshBelow && e.Outcome != "failed" && e.Outcome != "turned down" && e.Outcome != "written again" {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score < out[j].Score
		}
		if out[i].At != out[j].At {
			return out[i].At > out[j].At
		}
		return out[i].Key < out[j].Key
	})
	return out[:min(len(out), n)], len(out)
}
