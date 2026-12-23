package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// maxPending is how many jobs may wait or run; the oldest waiting is dropped
// past it.
const maxPending = 500

// Job is one piece of work: a subtitle from an event, or every subtitle of a
// title for a check_titles run (Manual with FileID 0). A retry is one
// subtitle again (FileID and Path set), Manual when it came from
// check_titles.
type Job struct {
	EventID int64  `json:"event_id,omitempty"`
	TitleID int64  `json:"title_id"`
	Kind    string `json:"kind,omitempty"` // movie or episode; "" for a check_titles run
	FileID  int64  `json:"file_id,omitempty"`
	Path    string `json:"path,omitempty"` // subtitle path inside the Library folder
	// SubtitleID is the subtitle's row in HolyArrs, 0 when not known: an
	// event doesn't name it, and jobs of older versions don't hold it.
	SubtitleID int64 `json:"subtitle_id,omitempty"`
	Manual     bool  `json:"manual,omitempty"`
	// Tries is how many times this subtitle was tried before and cut off
	// (stoppedByLimit, errFolderAway, errMoving); NotBefore (Unix ms) is when it may
	// run again.
	Tries     int   `json:"tries,omitempty"`
	NotBefore int64 `json:"not_before_ms,omitempty"`
	// Again is a re-check of a subtitle this plugin synced (recheck_synced).
	Again bool `json:"again,omitempty"`
}

// wholeTitle says whether j checks every subtitle of a title.
func (j Job) wholeTitle() bool { return j.Manual && j.FileID == 0 }

func (j Job) String() string {
	var s string
	switch {
	case j.wholeTitle():
		s = fmt.Sprintf("title %d (checked by hand)", j.TitleID)
	case j.Again:
		s = fmt.Sprintf("title %d, file %d, %s (re-check)", j.TitleID, j.FileID, j.Path)
	case j.Manual:
		s = fmt.Sprintf("title %d, file %d, %s (checked by hand)", j.TitleID, j.FileID, j.Path)
	default:
		s = fmt.Sprintf("event %d, title %d, file %d, %s", j.EventID, j.TitleID, j.FileID, j.Path)
	}
	if j.Tries > 0 {
		s += fmt.Sprintf(", retry %d of %d", j.Tries, maxRetries)
	}
	return s
}

// State is what the plugin keeps in its data folder between starts.
type State struct {
	// Highest is the highest event id handled, and HighestAt when the newest
	// one was stored, in Unix ms (readEvent).
	Highest   int64 `json:"highest"`
	HighestAt int64 `json:"highest_at_ms,omitempty"`
	// seen are the ids handled in this run, and before is Highest at its
	// start.
	seen   map[int64]bool
	before int64
	// running is the app's inFlight. Running jobs stay in Pending, so a stop
	// keeps them.
	running map[Job]bool
	// CheckTitlesDone is the check_titles text that was already taken up.
	CheckTitlesDone string `json:"check_titles_done,omitempty"`
	// CheckTitlesLeft is how many of that list's last titles still have to
	// be queued: a long one goes in batches (recheckBatch).
	CheckTitlesLeft int `json:"check_titles_left,omitempty"`
	// Pending are queued jobs not finished yet, oldest first.
	Pending []Job `json:"pending,omitempty"`
	// Left are retries by hand that Pending had no room for, oldest first: a
	// long title cut off at the time limit leaves one for each subtitle it
	// didn't reach. They move to Pending as jobs end (queueLeftLocked).
	Left []Job `json:"left,omitempty"`
	// Synced are the subtitle rows this plugin's syncs created, oldest
	// first, at most maxSynced: HolyArrs records a plugin's sync like a
	// person's, so only this list tells them apart.
	Synced []SyncedRow `json:"synced,omitempty"`
	// SyncedBefore is when an older version last saved this file (Unix ms):
	// the Synced rows it left without CreatedAt were made before then.
	SyncedBefore int64 `json:"synced_before,omitempty"`
	// RecheckQueued is set when recheck_synced was switched on and its
	// re-checks started, and cleared when it is off again. They are queued
	// in batches (recheckBatch): Synced[RecheckNext:RecheckEnd] are still to
	// queue. RecheckEnd is where the list ended when it was switched on, so
	// rows the re-checks themselves create are not checked again.
	RecheckQueued bool `json:"recheck_queued,omitempty"`
	RecheckNext   int  `json:"recheck_next,omitempty"`
	RecheckEnd    int  `json:"recheck_end,omitempty"`
	// MenuQueued is when each title was last queued from its menu, and
	// MenuAsks when asks reached HolyArrs, in Unix ms (checkmenu.go). They
	// are kept so a restart doesn't lift the limits.
	MenuQueued map[int64]int64 `json:"menu_queued,omitempty"`
	MenuAsks   []int64         `json:"menu_asks,omitempty"`
	// MenuSubQueued is when each subtitle was last queued alone from its
	// title's page (checkone.go), in Unix ms.
	MenuSubQueued map[int64]int64 `json:"menu_sub_queued,omitempty"`
	// Gens is each written subtitle's generation, by its v1 key, once it
	// was written again from the refresh list (refresh.go).
	Gens map[string]int `json:"gens,omitempty"`
	// RefreshActs is when each refresh action ran, in Unix ms, for the
	// day's limit.
	RefreshActs []int64 `json:"refresh_acts,omitempty"`
}

// recheckBatch is how full the queue may get with re-checks, the
// check_titles list and what is left of a long title: half of it, so events
// still have room.
const recheckBatch = maxPending / 2

// maxSynced is how many synced subtitles are remembered.
const maxSynced = 5000

// SyncedRow is a subtitle row a sync by this plugin created.
type SyncedRow struct {
	SubtitleID int64  `json:"subtitle_id"`
	TitleID    int64  `json:"title_id"`
	FileID     int64  `json:"file_id"`
	Path       string `json:"path"`
	// CreatedAt is when HolyArrs made the row; zero when an older version
	// synced it.
	CreatedAt time.Time `json:"created_at,omitzero"`
}

// recordSync remembers r, dropping the oldest past maxSynced.
func (s *State) recordSync(r SyncedRow) {
	s.Synced = append(s.Synced, r)
	if n := len(s.Synced) - maxSynced; n > 0 {
		s.Synced = append([]SyncedRow(nil), s.Synced[n:]...)
		s.RecheckNext, s.RecheckEnd = max(s.RecheckNext-n, 0), max(s.RecheckEnd-n, 0)
	}
}

// ours is the set of subtitle ids in files that this plugin synced. HolyArrs
// gives the ids of deleted rows out again, so a row counts only when it is on
// the same file and was made at the same time as the one remembered, or
// before SyncedBefore when that isn't known.
func (s State) ours(files []FileView) map[int64]bool {
	synced := make(map[int64]SyncedRow, len(s.Synced))
	for _, r := range s.Synced {
		synced[r.SubtitleID] = r
	}
	m := map[int64]bool{}
	for _, f := range files {
		for _, r := range f.Subtitles {
			o, ok := synced[r.ID]
			same := o.CreatedAt.Equal(r.CreatedAt) || o.CreatedAt.IsZero() && r.CreatedAt.UnixMilli() <= s.SyncedBefore
			if ok && o.FileID == f.FileID && same {
				m[r.ID] = true
			}
		}
	}
	return m
}

const stateFile = "state.json"

// errBadState is a state.json that isn't readable JSON.
var errBadState = errors.New(stateFile + " is damaged")

// loadState reads dir/state.json. A missing file is a fresh State.
func loadState(dir string) (State, error) {
	var s State
	b, err := os.ReadFile(filepath.Join(dir, stateFile))
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return State{}, fmt.Errorf("%w: %v", errBadState, err)
	}
	if s.HighestAt == 0 {
		// Not kept by older versions, but the file was saved after every
		// event it knows.
		if fi, err := os.Stat(filepath.Join(dir, stateFile)); err == nil {
			s.HighestAt = fi.ModTime().UnixMilli()
		}
	}
	if s.SyncedBefore == 0 {
		if fi, err := os.Stat(filepath.Join(dir, stateFile)); err == nil {
			s.SyncedBefore = fi.ModTime().UnixMilli()
		}
	}
	return s, nil
}

// save writes dir/state.json through a temporary file and a rename, so a
// stop halfway leaves the old file whole.
func (s State) save(dir string) error {
	b, err := json.MarshalIndent(s, "", " ")
	if err != nil {
		return err
	}
	return writeFileAtomic(dir, stateFile, b)
}

// push queues j. It returns the job dropped to make room, if any: the
// oldest one that isn't running.
func (s *State) push(j Job) (dropped *Job) {
	for _, p := range s.Pending {
		if p == j {
			return nil // already waiting
		}
	}
	s.Pending = append(s.Pending, j)
	if len(s.Pending) > maxPending {
		i := max(slices.IndexFunc(s.Pending, func(p Job) bool { return !s.running[p] }), 0)
		d := s.Pending[i]
		s.Pending = append(s.Pending[:i:i], s.Pending[i+1:]...)
		return &d
	}
	return nil
}

// done removes j from the queue.
func (s *State) done(j Job) {
	for i, p := range s.Pending {
		if p == j {
			s.Pending = append(s.Pending[:i:i], s.Pending[i+1:]...)
			return
		}
	}
}
