package plugin

import (
	"cmp"
	"context"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The status page and reports name a subtitle's video in a few words, as
// the check page does: "Night Ferry · S01E04 · Undertow" for an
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
	// folders are the approved ones, for inFolder.
	folders []Folder
}

func newLabeler(ha *HolyArrs, now func() time.Time, logf func(string, ...any)) *labeler {
	return &labeler{ha: ha, now: now, logf: logf, known: map[int64]*titleNames{}}
}

// sxxeyy finds an episode's numbers in a file name, as in "S01E04".
var sxxeyy = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s([0-9]{1,3})e([0-9]{1,4})(?:[^0-9]|$)`)

// label is name's, with the Library folder when HolyArrs doesn't know the video
// by its id: its Version's name, which tells an HD from a 4K copy, may be
// missing then.
func (l *labeler) label(ctx context.Context, titleID, fileID int64, file, folder string) string {
	name, sure := l.name(ctx, titleID, fileID, file)
	if sure {
		return name
	}
	if name == "" && l.inFolder("", folder) == "" {
		return ""
	}
	return l.inFolder(cmp.Or(name, path.Base(file)), folder)
}

// inFolder is name with its folder, when another one of that kind is approved.
func (l *labeler) inFolder(name, folder string) string {
	kind := func(s string) string { return strings.TrimPrefix(s, "more_") }
	if l == nil || !slices.ContainsFunc(l.folders, func(f Folder) bool { return f.Name != folder && kind(f.Name) == kind(folder) }) {
		return name
	}
	return name + " · " + folder
}

// name names title's file, surely when HolyArrs has it by its id: "" when HolyArrs can't say, the title's name
// alone when the file isn't known (fileID 0, or gone). file, the video's or
// subtitle's name, names a show's episode by its SxxEyy when the id doesn't.
func (l *labeler) name(ctx context.Context, titleID, fileID int64, file string) (_ string, sure bool) {
	if l == nil || titleID <= 0 {
		return "", false
	}
	t := l.names(ctx, titleID)
	if !t.ok {
		return "", false
	}
	if f, ok := t.files[fileID]; ok {
		return f, true
	}
	if f := t.byStem(file); f != "" {
		return f, false
	}
	if m := sxxeyy.FindStringSubmatch(file); m != nil {
		s, _ := strconv.Atoi(m[1])
		e, _ := strconv.Atoi(m[2])
		if f := t.eps[[2]int{s, e}]; f != "" {
			return f, false
		}
	}
	return t.name, false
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
		if c := copyOf(f, versions, t.Kind == "show"); c != "" {
			s += " · " + c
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

// cuts are the usual names of a film's cuts, by their words in a file name.
var cuts = []struct{ words, name string }{
	{" directors cut ", "Director's Cut"}, {" final cut ", "Final Cut"}, {" extended ", "Extended"}, {" theatrical ", "Theatrical"}, {" unrated ", "Unrated"},
	{" uncut ", "Uncut"}, {" special edition ", "Special Edition"}, {" open matte ", "Open Matte"}, {" imax ", "IMAX"},
}

var (
	editionTag = regexp.MustCompile(`(?i)\{edition-([^{}]+)\}`)
	filmYear   = regexp.MustCompile(`\((?:19|20)\d\d\)`)
	noWord     = regexp.MustCompile(`[^\pL\pN]+`)
)

// nameWords are s's words in small letters, each between spaces.
func nameWords(s string) string {
	return " " + strings.Trim(noWord.ReplaceAllString(strings.ToLower(strings.NewReplacer("'", "", "’", "").Replace(s)), " "), " ") + " "
}

// cutOf is the cut a video's file name gives: the text of the tag HolyArrs
// writes, or a usual name after a film's year. A film or an episode can be
// called "Uncut" or "The Final Cut", so elsewhere the words say nothing.
func cutOf(file string, show bool) string {
	if m := editionTag.FindStringSubmatch(file); m != nil {
		return strings.TrimSpace(m[1])
	}
	years := filmYear.FindAllStringIndex(file, -1)
	if show || years == nil {
		return ""
	}
	words := nameWords(file[years[len(years)-1][1]:])
	for _, c := range cuts {
		if strings.Contains(words, c.words) {
			return c.name
		}
	}
	return ""
}

// copyOf tells a video from the title's others: its Version's name when there
// are several, and the cut its file name gives. One that says the other too
// stands alone.
func copyOf(f FileView, versions int, show bool) string {
	v, c := "", cutOf(path.Base(f.RelativePath), show)
	if versions > 1 {
		v = f.VersionLabel
	}
	if v == "" || c == "" {
		return v + c
	}
	if strings.Contains(nameWords(v), nameWords(c)) {
		return v
	}
	if strings.Contains(nameWords(c), nameWords(v)) {
		return c
	}
	return v + " · " + c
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
