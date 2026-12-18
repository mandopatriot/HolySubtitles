package plugin

import (
	"context"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The status page and reports name a subtitle's video in a few words, as
// the check page does: "Secret Invasion · S01E04 · Beloved" for an
// episode, the title's name for a movie, with the Version's name only when
// the title has more than one. The file names stay for hover and details.

const (
	labelTTL     = 10 * time.Minute // a title's names are read again after this
	labelFailTTL = time.Minute      // and after a failed read, sooner
	labelMax     = 200              // titles kept; the oldest go first
	// labelWait bounds the names read for one status page update.
	labelWait = 5 * time.Second
)

// titleNames is what a label needs of one title.
type titleNames struct {
	at    time.Time
	name  string
	files map[int64]string // file id: its label
	// eps names a show's episodes by season and episode, for rows saved
	// before 2.1 without a file id (named by the SxxEyy in their file name).
	eps map[[2]int]string
	// stems names each video by its file name without the extension: a
	// row's subtitle ("<stem>.en.srt") or video file name finds its own
	// video, Version and all.
	stems map[string]string
	ok    bool
	// partial: the name was read, but not the files or episodes, so the
	// title is asked for again as soon as after a failure.
	partial bool
}

// labeler reads titles through HolyArrs and keeps their names a while.
type labeler struct {
	ha    *HolyArrs
	now   func() time.Time
	logf  func(string, ...any)
	mu    sync.Mutex
	known map[int64]*titleNames
}

func newLabeler(ha *HolyArrs, now func() time.Time, logf func(string, ...any)) *labeler {
	return &labeler{ha: ha, now: now, logf: logf, known: map[int64]*titleNames{}}
}

// sxxeyy finds an episode's numbers in a file name, as in "S01E04".
var sxxeyy = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s([0-9]{1,3})e([0-9]{1,4})(?:[^0-9]|$)`)

// label names title's file: "" when HolyArrs can't say, the title's name
// alone when the file isn't known (fileID 0, or gone). file, the video's or
// subtitle's name, names a show's episode by its SxxEyy when the id doesn't.
func (l *labeler) label(ctx context.Context, titleID, fileID int64, file string) string {
	if l == nil || titleID <= 0 {
		return ""
	}
	t := l.names(ctx, titleID)
	if !t.ok {
		return ""
	}
	if f, ok := t.files[fileID]; ok {
		return f
	}
	if f := t.byStem(file); f != "" {
		return f
	}
	if m := sxxeyy.FindStringSubmatch(file); m != nil {
		s, _ := strconv.Atoi(m[1])
		e, _ := strconv.Atoi(m[2])
		if f := t.eps[[2]int{s, e}]; f != "" {
			return f
		}
	}
	return t.name
}

func (l *labeler) names(ctx context.Context, id int64) *titleNames {
	now := l.now()
	l.mu.Lock()
	if t, ok := l.known[id]; ok && now.Sub(t.at) < t.ttl() {
		l.mu.Unlock()
		return t
	}
	l.mu.Unlock()
	t := l.read(ctx, id)
	t.at = now
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.known[id]; !ok && len(l.known) >= labelMax {
		var old int64
		var oldAt time.Time
		for k, v := range l.known {
			if old == 0 || v.at.Before(oldAt) {
				old, oldAt = k, v.at
			}
		}
		delete(l.known, old)
	}
	l.known[id] = t
	return t
}

// byStem is the label of the video file is named after: the longest stem
// that file is, or starts with followed by a dot. An ambiguous longest
// stem ("") names nothing rather than letting a shorter one decide.
func (t *titleNames) byStem(file string) string {
	best, label := "", ""
	for s, l := range t.stems {
		if (file == s || strings.HasPrefix(file, s+".")) && len(s) > len(best) {
			best, label = s, l
		}
	}
	return label
}

// ttl is how long t is kept: a full read longer than a failed or partial one.
func (t *titleNames) ttl() time.Duration {
	if t.ok && !t.partial {
		return labelTTL
	}
	return labelFailTTL
}

// read asks HolyArrs for the title, its files and, for a show, its
// episodes. Episodes that can't be read leave the files by the title's name.
func (l *labeler) read(ctx context.Context, id int64) *titleNames {
	out := &titleNames{files: map[int64]string{}, eps: map[[2]int]string{}, stems: map[string]string{}}
	t, err := l.ha.Title(ctx, id)
	if err != nil || t.ID != id || t.Name == "" {
		if err != nil {
			l.logf("title %d: reading its name for the status page: %v", id, err)
		}
		return out
	}
	out.name, out.ok = t.Name, true
	files, err := l.ha.TitleSubtitles(ctx, id)
	if err != nil {
		l.logf("title %d: reading its files for the status page: %v", id, err)
		out.partial = true
		return out
	}
	eps := map[int64]EpisodeInfo{}
	if t.Kind == "show" {
		list, err := l.ha.Episodes(ctx, id)
		if err != nil {
			l.logf("title %d: reading its episodes for the status page: %v", id, err)
			out.partial = true
		}
		for _, e := range list {
			eps[e.ID] = e
			// Two episodes with the same numbers (one outside a chosen
			// episode order keeps TMDB's) name neither: "" is no match.
			k := [2]int{e.Season, e.Episode}
			if _, seen := out.eps[k]; seen {
				out.eps[k] = ""
			} else {
				out.eps[k] = t.Name + " · " + episodeLabel(e)
			}
		}
	}
	versions := versionCount(files)
	for _, f := range files {
		s := t.Name
		if e, ok := eps[f.ItemID]; ok {
			s += " · " + episodeLabel(e)
		}
		if versions > 1 && f.VersionLabel != "" {
			s += " · " + f.VersionLabel
		}
		out.files[f.FileID] = s
		if b := path.Base(f.RelativePath); b != "" && b != "." && b != "/" {
			// The same file name in two folders names neither: "" is no
			// match.
			k := strings.TrimSuffix(b, path.Ext(b))
			if _, seen := out.stems[k]; seen {
				out.stems[k] = ""
			} else {
				out.stems[k] = s
			}
		}
	}
	return out
}

// versionCount is how many Versions a title's files are of, by name.
func versionCount(files []FileView) int {
	seen := map[string]bool{}
	for _, f := range files {
		seen[f.VersionLabel] = true
	}
	return len(seen)
}

// timingWords is "word" or "phrase" for a fit's Timing, as in "word
// timings".
func timingWords(t string) string {
	if t == "words" {
		return "word"
	}
	return "phrase"
}
