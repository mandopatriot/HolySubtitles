package plugin

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Limits on what a make keeps in the data folder. After a download that failed
// or took too long, HolyArrs asks again a day later, or 7 days later for a
// subtitle it has wanted for 3 weeks, so both are kept for longer than two of
// those.
const (
	madeKeep     = 15 * 24 * time.Hour // a finished subtitle, for a second ask
	madeMax      = 200                 // finished subtitles kept at most
	madeMaxBytes = 100 << 20           // and their .srt files at most this together
	workKeep     = 15 * 24 * time.Hour // the chunks of an unfinished make
	workMax      = 50                  // unfinished makes kept at most
	emptyKeep    = 2 * 24 * time.Hour  // a chunk of nothing at all: the server may have been at fault
	madeDirName  = "made"
	workDirName  = "work"
	chunkPattern = "chunk-%03d.json"
)

// writeFileAtomic writes dir/name through a temporary file and a rename, so
// a stop halfway leaves the old file whole.
func writeFileAtomic(dir, name string, b []byte) error {
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // gone after the rename; cleans up on failure
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, name))
}

// cleanTempFiles removes the temporary files of writeFileAtomic that a stop
// left behind, everywhere the plugin writes them: the data folder itself
// (state, status, language checks), made, reports, heard and each work folder. It
// runs at start, when nothing is being written.
func cleanTempFiles(dataDir string) {
	// Directory entries, not filepath.Glob: the data folder's own path may
	// hold pattern characters.
	dirs := []string{dataDir, filepath.Join(dataDir, madeDirName), filepath.Join(dataDir, reportsDirName), filepath.Join(dataDir, heardDirName)}
	workRoot := filepath.Join(dataDir, workDirName)
	works, _ := os.ReadDir(workRoot)
	for _, w := range works {
		if w.IsDir() {
			dirs = append(dirs, filepath.Join(workRoot, w.Name()))
		}
	}
	for _, dir := range dirs {
		ents, _ := os.ReadDir(dir)
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), ".tmp-") && e.Type().IsRegular() {
				os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
}

// madeID names a make in the cache: the video's id and the offer's key,
// which holds the track, the language and the video's size and time, and
// madeTiming and madeCuts. A change of these leaves the earlier finished
// subtitles and chunks unused, to age out, so no subtitle mixes chunks timed
// two ways or is served as it was made before.
func madeID(fileID int64, key string) string {
	h := sha256.Sum256([]byte(strconv.FormatInt(fileID, 10) + "\x00" + key + "\x00" + madeTiming + "\x00" + madeCuts))
	return hex.EncodeToString(h[:16])
}

// madeTiming names how word times are read: wordLeadSec for every answer
// in 1.4.1; since 1.4.2 decided once per make by decideWordTiming, on the
// first chunk that can tell, and kept for the rest; since 1.4.3 aligned
// words also move alignLeadSec earlier; since 2.2.0 words whose server added
// its model's lead aren't moved any further, and now by exactly what the
// server says remains (dtwLead).
const madeTiming = "word-timing-5"

// madeCuts names how the chunks are joined: before "cuts-2" every chunk was
// 90 s and lines at the cuts could be lost.
const madeCuts = "cuts-2"

// madeMeta is the sidecar of a finished subtitle.
type madeMeta struct {
	FileID int64     `json:"file_id"`
	Key    string    `json:"key"`
	MadeAt time.Time `json:"made_at"`
}

// madeCache keeps finished subtitles and the chunks of unfinished makes.
type madeCache struct {
	dir string // HOLYARRS_PLUGIN_DATA
	now func() time.Time
}

func newMadeCache(dataDir string) *madeCache {
	return &madeCache{dir: dataDir, now: time.Now}
}

func (c *madeCache) madeDir() string { return filepath.Join(c.dir, madeDirName) }

// get returns the finished subtitle for id, when it is kept and fresh.
func (c *madeCache) get(id string, fileID int64, key string) ([]byte, bool) {
	mb, err := os.ReadFile(filepath.Join(c.madeDir(), id+".json"))
	if err != nil {
		return nil, false
	}
	var m madeMeta
	if json.Unmarshal(mb, &m) != nil || m.FileID != fileID || m.Key != key || c.now().Sub(m.MadeAt) > madeKeep {
		return nil, false
	}
	b, err := os.ReadFile(filepath.Join(c.madeDir(), id+".srt"))
	if err != nil || len(b) == 0 || len(b) > maxMadeBytes {
		return nil, false
	}
	return b, true
}

// put keeps a finished subtitle and drops the chunks it was made from.
func (c *madeCache) put(id string, fileID int64, key string, body []byte) error {
	if err := os.MkdirAll(c.madeDir(), 0o700); err != nil {
		return err
	}
	if err := writeFileAtomic(c.madeDir(), id+".srt", body); err != nil {
		return err
	}
	mb, err := json.Marshal(madeMeta{FileID: fileID, Key: key, MadeAt: c.now().UTC()})
	if err != nil {
		return err
	}
	if err := writeFileAtomic(c.madeDir(), id+".json", mb); err != nil {
		return err
	}
	return os.RemoveAll(c.workDir(id))
}

func (c *madeCache) workDir(id string) string { return filepath.Join(c.dir, workDirName, id) }

// workMeta names what a work folder is for, so chunks are never read for
// another make.
type workMeta struct {
	FileID int64  `json:"file_id"`
	Key    string `json:"key"`
}

// chunkFile is one finished chunk: the speech it owns, in ms of the video,
// and where the next chunk starts.
type chunkFile struct {
	Start int64    `json:"start"`
	Next  int64    `json:"next"`
	Segs  []tSeg   `json:"segs"`
	Notes []string `json:"notes,omitempty"`
	// Left is what Whisper heard past Next, for the next chunk's check that
	// nothing is lost at the cut.
	Left []tSeg `json:"left,omitempty"`
	// How the chunk's word times were read (decideWordTiming): the reason
	// for the log, the seconds added, and whether the make's decision was
	// settled by then. Timing is "" only for a chunk without word times
	// before anything is settled. A settled decision is kept for the rest
	// of the make, a resumed one included.
	Timing  string  `json:"timing,omitempty"`
	Lead    float64 `json:"lead,omitempty"`
	Settled bool    `json:"settled,omitempty"`
	// Server is the hash of the server that heard it, which Settled is about.
	Server string `json:"server,omitempty"`
	// Unread are the stretches before Next too damaged to read, from and to, ms.
	Unread [][2]int64 `json:"unread,omitempty"`
}

// Notes of a chunk about the video, not about an answer: the track has no
// audio to send, or a stretch can't be read.
const (
	noAudioNote = "no audio"
	damagedNote = "the video is damaged from "
)

// damaged notes a stretch of the chunk that can't be read.
func (ch *chunkFile) damaged(from, to int64) {
	ch.Unread = append(ch.Unread, [2]int64{from, to})
	ch.Notes = append(ch.Notes, fmt.Sprintf(damagedNote+"%s to %s, so nothing is written there", srtStamp(from), srtStamp(to)))
}

// nothing says that Whisper heard nothing in the chunk: its answer was empty,
// no speech and nothing dropped either, or there was no audio to send.
func (ch chunkFile) nothing() bool {
	return len(ch.Segs)+len(ch.Left) == 0 && !slices.ContainsFunc(ch.Notes, func(n string) bool {
		return n != noAudioNote && !strings.HasPrefix(n, damagedNote)
	})
}

// quietFile, in a make's work folder, is a quietNote.
const quietFile = "quiet.json"

// quietNote says when a whole video was found to have too little speech for a
// subtitle, and by which server: a hash, as its address can hold a password.
type quietNote struct {
	At     time.Time `json:"at"`
	Server string    `json:"server"`
}

func serverHash(address string) string {
	h := sha256.Sum256([]byte(address))
	return hex.EncodeToString(h[:8])
}

// putQuiet notes that server heard too little speech in the video of id. Its
// chunks go, so that the next try hears it afresh.
func (c *madeCache) putQuiet(id, server string) error {
	old, _ := os.ReadDir(c.workDir(id))
	for _, e := range old {
		if strings.HasPrefix(e.Name(), "chunk-") {
			os.Remove(filepath.Join(c.workDir(id), e.Name()))
		}
	}
	b, err := json.Marshal(quietNote{At: c.now().UTC(), Server: serverHash(server)})
	if err != nil {
		return err
	}
	return writeFileAtomic(c.workDir(id), quietFile, b)
}

// quiet says whether, and when, server heard too little speech in the video
// of id, for workKeep from then on.
func (c *madeCache) quiet(id, server string) (time.Time, bool) {
	var q quietNote
	b, err := os.ReadFile(filepath.Join(c.workDir(id), quietFile))
	if err != nil || json.Unmarshal(b, &q) != nil || q.Server != serverHash(server) {
		return time.Time{}, false
	}
	age := c.now().Sub(q.At)
	return q.At, age >= 0 && age <= workKeep
}

// openWork makes or checks the work folder of id. A folder left by another
// make (it can't happen short of a hash clash) is cleared.
func (c *madeCache) openWork(id string, fileID int64, key string) error {
	dir := c.workDir(id)
	want := workMeta{FileID: fileID, Key: key}
	if b, err := os.ReadFile(filepath.Join(dir, "meta.json")); err == nil {
		var m workMeta
		if json.Unmarshal(b, &m) == nil && m == want {
			now := c.now()
			_ = os.Chtimes(dir, now, now) // pruned by age since last use
			return nil
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(want)
	if err != nil {
		return err
	}
	return writeFileAtomic(dir, "meta.json", b)
}

// chunk reads finished chunk i of id, or false.
func (c *madeCache) chunk(id string, i int) (chunkFile, bool) {
	name := filepath.Join(c.workDir(id), fmt.Sprintf(chunkPattern, i))
	b, err := os.ReadFile(name)
	if err != nil {
		return chunkFile{}, false
	}
	var ch chunkFile
	if json.Unmarshal(b, &ch) != nil || ch.Next <= ch.Start {
		return chunkFile{}, false
	}
	if fi, err := os.Stat(name); ch.nothing() && (err != nil || c.now().Sub(fi.ModTime()) > emptyKeep) {
		return chunkFile{}, false
	}
	return ch, true
}

func (c *madeCache) putChunk(id string, i int, ch chunkFile) error {
	b, err := json.Marshal(ch)
	if err != nil {
		return err
	}
	return writeFileAtomic(c.workDir(id), fmt.Sprintf(chunkPattern, i), b)
}

// prune drops finished subtitles older than madeKeep, past the newest
// madeMax or past madeMaxBytes together (newest kept first), and work
// folders unused for workKeep or past the workMax used last.
func (c *madeCache) prune() error {
	var errs []error
	ents, err := os.ReadDir(c.madeDir())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	type made struct {
		id string
		at time.Time
	}
	var all []made
	for _, e := range ents {
		n := e.Name()
		if strings.HasPrefix(n, ".tmp-") {
			errs = append(errs, os.Remove(filepath.Join(c.madeDir(), n)))
			continue
		}
		if !strings.HasSuffix(n, ".json") {
			continue
		}
		id := strings.TrimSuffix(n, ".json")
		var m madeMeta
		b, err := os.ReadFile(filepath.Join(c.madeDir(), n))
		if err != nil || json.Unmarshal(b, &m) != nil {
			m.MadeAt = time.Time{} // unreadable: dropped as oldest
		}
		all = append(all, made{id, m.MadeAt})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].at.After(all[j].at) })
	keep := map[string]bool{}
	var total int64
	full := false // once the cap is reached, every older one goes too
	for i, m := range all {
		if i < madeMax && !full && c.now().Sub(m.at) <= madeKeep {
			fi, err := os.Stat(filepath.Join(c.madeDir(), m.id+".srt"))
			if err == nil && total+fi.Size() <= madeMaxBytes {
				total += fi.Size()
				keep[m.id] = true
				continue
			}
			full = err == nil
		}
		errs = append(errs, rmQuiet(filepath.Join(c.madeDir(), m.id+".json")), rmQuiet(filepath.Join(c.madeDir(), m.id+".srt")))
	}
	// A .srt without its sidecar is never read; drop it.
	for _, e := range ents {
		if id, ok := strings.CutSuffix(e.Name(), ".srt"); ok && !keep[id] {
			errs = append(errs, rmQuiet(filepath.Join(c.madeDir(), e.Name())))
		}
	}
	works, err := os.ReadDir(filepath.Join(c.dir, workDirName))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	used := func(e os.DirEntry) time.Time {
		if fi, err := e.Info(); err == nil {
			return fi.ModTime()
		}
		return time.Time{}
	}
	sort.SliceStable(works, func(i, j int) bool { return used(works[i]).After(used(works[j])) })
	for i, w := range works {
		if i >= workMax || c.now().Sub(used(w)) > workKeep {
			errs = append(errs, os.RemoveAll(filepath.Join(c.dir, workDirName, w.Name())))
		}
	}
	return errors.Join(errs...)
}

func rmQuiet(p string) error {
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
