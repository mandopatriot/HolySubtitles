package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"whisper-subtitles/internal/media"
)

// Library mode (library_paths): a Whisper server that can read the same
// files is told the video's path there and the window, and reads the audio
// itself; nothing is cut out or uploaded. It is a shortcut only: whatever
// stands in the way of a window, its audio is uploaded as without the
// setting. Language checks go the same way: a server with featurePathWindow
// takes a window for them too. A window asked for by path starts where it was
// asked to, one uploaded at its first piece of audio; both are kept in the
// film's own times, so a make can go on from one with the other.

const (
	// featurePathWindow is what GET /status lists under features when the
	// server can read one window of a file.
	featurePathWindow = "path_window"
	// featureCentre is there when the server listens to a surround track's
	// centre channel alone (HolyWhisper from 2.3 on, unless it's turned off).
	featureCentre = "center_channel"
	// centreWait is how long a search waits for that.
	centreWait = 3 * time.Second
	// librarySkipMax is how many files are remembered as uploaded; past it
	// they are asked for again.
	librarySkipMax = 1000
	// folderMisses is how many videos in a row the server must fail to find
	// before their folder is to blame, once it has read one from there.
	folderMisses = 3
	// folderPause is how long nothing is asked of a folder that doesn't
	// answer or is too slow: finding that out takes half a minute or more
	// each time.
	folderPause = 10 * time.Minute
	// folderSilent is the reason in the server's 404 for such a folder.
	folderSilent = "folder_not_answering"
	// noTempSpace is the reason in its 503 when its temp folder is full.
	noTempSpace = "no_temp_space"
)

// Why a folder's audio is uploaded, as the status page says it.
const (
	whyMissing = "the Whisper server can't find the videos there. Most likely the path for this folder in Library folders on the Whisper server is wrong."
	whySilent  = "the folder doesn't answer on the Whisper server. Check that server's link to it; the plugin tries it again by itself."
	whySlow    = "the Whisper server takes too long to read the videos there. Check that server's link to it, or the time limit of a proxy in front of it; the plugin tries it again by itself."
	whyOther   = "the Whisper server has other files there. The path for this folder in Library folders on the Whisper server must be the same folder HolyArrs uses."
	// whyNoWindows is about the server, not one folder.
	whyNoWindows = "Library folders on the Whisper server isn't used and audio is uploaded: this server doesn't say it can read a part of a film itself."
)

// refusalWord is what the server's reason for refusing a window looks like:
// one word, never a path or a name, so the log may show it.
var refusalWord = regexp.MustCompile(`^[a-z][a-z_]{2,40}$`)

// libraryPart finds "name=" where a folder starts in library_paths.
var libraryPart = regexp.MustCompile(`(?:^|[\s,;])([A-Za-z_]+)\s*=`)

// libraryNoName finds a further path without its "name=" behind one, such as
// "shows:/media/tv" or a bare "/media/tv".
var libraryNoName = regexp.MustCompile(`[\s,;]+[A-Za-z_]+\s*:\s*/|[,;]\s*/`)

// parseLibraryPaths reads "movies=/media/movies, shows=/media/tv": the path
// on the Whisper server of each folder, by the plugin's name for it. A part
// it can't use is left out, with a line for the log that never shows a path.
func parseLibraryPaths(s string) (paths map[string]string, warn []string) {
	const form = "write it as movies=/media/movies, shows=/media/tv"
	at := libraryPart.FindAllStringSubmatchIndex(s, -1)
	if len(at) == 0 && s != "" || len(at) > 0 && strings.Trim(s[:at[0][0]], " ,;") != "" {
		warn = append(warn, "setting library_paths: a path without a folder name is left out; "+form)
	}
	for i, m := range at {
		end := len(s)
		if i+1 < len(at) {
			end = at[i+1][0]
		}
		name, p := strings.ToLower(s[m[2]:m[3]]), s[m[1]:end]
		if cut := libraryNoName.FindStringIndex(p); cut != nil {
			p = p[:cut[0]]
			warn = append(warn, fmt.Sprintf("setting library_paths: what follows the path for %s has no folder name with =, so it is left out; %s", name, form))
		}
		p = strings.Trim(p, " \t\r\n,;")
		switch {
		case !strings.HasPrefix(p, "/"):
			warn = append(warn, fmt.Sprintf("setting library_paths: the path for %s doesn't start with /, so it is left out; %s", name, form))
		case paths[name] != "":
			warn = append(warn, fmt.Sprintf("setting library_paths: %s is there twice; the first is used", name))
		default:
			if paths == nil {
				paths = map[string]string{}
			}
			paths[name] = path.Clean(p)
		}
	}
	return paths, warn
}

// pathLibrary is what the plugin knows of the server's view of the Library.
type pathLibrary struct {
	folders []*libraryFolder

	mu    sync.Mutex
	asked bool   // GET /status was read since the server was last away
	ok    bool   // and it can read windows
	said  string // the last line logged about that
	// noWindow is a server that says it can, but whose answer named no window:
	// it may have heard the whole film. It isn't asked until it was away.
	noWindow bool
	// skip has the files whose audio is uploaded, after the server refused a
	// window of them, failed on it or read something else. It is true for one
	// that took the server down.
	skip map[string]bool
}

// libraryFolder is one Library folder as the plugin and the server see it,
// neither path with a slash at the end.
type libraryFolder struct {
	name, here, there string
	leftOut           bool // not in the setting: uploaded, also inside one that is

	// The rest is pathLibrary.mu's.
	why    string    // for the status page; "" when nothing is wrong
	read   bool      // the server has read a window from it
	missed []string  // the videos it failed to find since, at most folderMisses
	silent string    // the video it got no answer for since
	slow   string    // the video that ran out of time since
	until  time.Time // nothing is asked of it before then (folderPause)
	closed error     // why not: errFolderSilent or errFolderSlow
}

// newLibrary matches the setting with the approved folders. It is nil, and
// everything is uploaded, when none is left.
func newLibrary(paths map[string]string, folders []Folder, logf func(string, ...any)) *pathLibrary {
	l := &pathLibrary{skip: map[string]bool{}}
	var names []string
	var leftOut []*libraryFolder
	for _, f := range folders {
		names = append(names, f.Name)
		here := f.Path
		if real, err := filepath.EvalSymlinks(here); err == nil {
			here = real // as in the paths inside gives
		}
		in := &libraryFolder{name: f.Name, here: strings.TrimRight(here, "/")}
		if p := paths[f.Name]; p != "" {
			in.there = strings.TrimRight(p, "/")
			l.folders = append(l.folders, in)
		} else {
			in.leftOut = true
			leftOut = append(leftOut, in)
		}
	}
	for name := range paths {
		if !slices.Contains(names, name) {
			logf("setting library_paths: no approved folder is called %s (approved: %s), so it is left out", name, strings.Join(names, ", "))
		}
	}
	if len(l.folders) == 0 {
		return nil
	}
	l.folders = append(l.folders, leftOut...)
	return l
}

// path is where the server finds the video at full, and its folder, or "".
func (l *pathLibrary) path(full string) (there string, in *libraryFolder) {
	for _, f := range l.folders {
		// Of a folder inside another, the inner one counts.
		if rel, ok := strings.CutPrefix(full, f.here+"/"); ok && (in == nil || len(f.here) > len(in.here)) {
			there, in = f.there+"/"+rel, f
		}
	}
	if in != nil && in.leftOut {
		return "", nil
	}
	return there, in
}

// lines are the status page's: one for each folder whose audio is uploaded, or
// one for a server that can't read windows.
func (l *pathLibrary) lines() (out []string) {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.said != "" && !l.ok {
		return []string{whyNoWindows}
	}
	for _, f := range l.folders {
		if f.why != "" {
			out = append(out, "Audio from "+f.name+" is uploaded: "+f.why)
		}
	}
	return out
}

// note keeps what asking for a window of file came to. A server that
// doesn't find a video, or has another one there, may lack only that one:
// the folder is to blame while nothing was ever read from it, or when it
// happens with folderMisses videos in a row. A folder that doesn't answer is
// one from the second video on: a single one may only be slow to read, such as
// a huge file without an index. So is one where videos run out of time.
func (f *libraryFolder) note(file string, err error) {
	var se statusError
	var why string
	switch {
	case err == nil:
		f.why, f.read, f.missed, f.silent, f.slow, f.until = "", true, nil, "", "", time.Time{}
	case errors.Is(err, errFolderSilent):
		if f.silent != "" && f.silent != file {
			f.why, f.until, f.closed = whySilent, time.Now().Add(folderPause), errFolderSilent
		}
		f.silent = file
	case errors.Is(err, errASRTimeout), errors.Is(err, errPathLate):
		if f.slow != "" && f.slow != file {
			f.why, f.until, f.closed = whySlow, time.Now().Add(folderPause), errFolderSlow
		}
		f.slow = file
	case errors.Is(err, errOtherFile):
		why = whyOther
	case errors.As(err, &se) && se.code == http.StatusNotFound:
		why = whyMissing
	}
	if why == "" {
		return
	}
	if len(f.missed) < folderMisses && !slices.Contains(f.missed, file) {
		f.missed = append(f.missed, file)
	}
	if !f.read || len(f.missed) == folderMisses {
		f.why = why
	}
}

// probe is Ready for the upload queue and the status page. A server that is
// away may come back with its folders put right, so what was known of them is
// forgotten; one that is there, but couldn't read windows, may have been
// updated since, so that is asked again.
func (w *Whisper) probe(ctx context.Context) error {
	err := w.Ready(ctx)
	if l := w.library; err != nil && ctx.Err() == nil {
		l.forget()
	} else if l != nil {
		l.mu.Lock()
		l.asked = l.asked && (l.ok || l.noWindow)
		l.mu.Unlock()
	}
	return err
}

// forget is for a server that is away: nothing known of it holds once it is
// back, except which files took it down.
func (l *pathLibrary) forget() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.asked, l.noWindow = false, false
	maps.DeleteFunc(l.skip, func(_ string, crash bool) bool { return !crash })
	for _, f := range l.folders {
		f.silent, f.slow, f.until = "", "", time.Time{}
		if f.why == whySlow {
			f.why = "" // it was on its way out, most likely
		}
	}
}

// readsPaths says whether the server can read windows of a file itself, by
// GET /status the first time. The status page needs the lock, so it isn't held
// while the server answers.
func (w *Whisper) readsPaths(ctx context.Context) bool {
	l := w.library
	l.mu.Lock()
	asked, ok := l.asked, l.ok
	l.mu.Unlock()
	if asked {
		return ok
	}
	var features []string
	err := w.getStatus(ctx, statusTimeout, "features", &features)
	if ctx.Err() != nil {
		return false
	}
	if err == nil && !slices.Contains(features, featurePathWindow) {
		err = errors.New("no " + featurePathWindow + " in its features")
	}
	say := fmt.Sprintf("Whisper server %s reads the audio from its own library folders (library_paths)", w.Base)
	if err != nil {
		say = fmt.Sprintf("Whisper server %s doesn't say it can read a window of a file itself (GET /status: %v); library_paths isn't used and audio is uploaded", w.Base, err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.asked, l.ok = true, err == nil
	if say != l.said {
		l.said = say
		w.logf("%s", say)
	}
	return l.ok
}

// centreAlone says whether the server listens to the centre channel alone. No
// answer counts as no.
func (w *Whisper) centreAlone(ctx context.Context) bool {
	var features []string
	return w.getStatus(ctx, centreWait, "features", &features) == nil && slices.Contains(features, featureCentre)
}

// pathWindow is one window of a video for the server to read itself.
type pathWindow struct {
	w          *Whisper
	who        string // names the window in the log
	folder     *libraryFolder
	path       string // on the server; it is never logged
	file       string // names the video in pathLibrary.skip
	start, end int64  // ms on the film's own clock
	filmEnd    int64
	stream     int   // which of the audio tracks, from 0
	size       int64 // of the file as the plugin has it open
	busy       bool  // the server had no time for it: it or its /status said so
	again      bool  // it was asked for before, by the queue or a make that waited
}

// byPath is the window to ask asr for by path, or nil when it is to be
// uploaded: without the setting always. who names it in the log.
func byPath(ctx context.Context, who string, asr any, v video, t media.Track, startMs, durMs int64) *pathWindow {
	w, _ := asr.(*Whisper)
	f, ok := v.(mkvVideo)
	if w == nil || w.library == nil || !ok {
		return nil
	}
	there, folder := w.library.path(f.path)
	if folder == nil {
		return nil
	}
	p := &pathWindow{w: w, who: who, folder: folder, path: there, file: fmt.Sprintf("%s\x00%d", f.path, f.size),
		start: max(0, startMs), end: startMs + durMs, filmEnd: v.Duration(), stream: -1, size: f.size}
	if !w.readsPaths(ctx) || p.known() != nil {
		return nil
	}
	for _, x := range v.AllTracks() {
		if x.Audio {
			p.stream++
		}
		if x.Number == t.Number {
			break
		}
	}
	// The upload's way says that a window has no audio, which is never sent,
	// or a damaged spot. All its sound is read for that, though none of it is
	// sent: the server fills damage with silence and doesn't say so, and the
	// rules about damaged and unheard parts would take it for a quiet scene.
	if win, err := v.Extract(t, startMs, durMs, math.MaxInt64, io.Discard); err != nil || win.Blocks == 0 || win.BrokenTo > 0 || win.BrokenAtStart {
		return nil
	}
	return p
}

// known is an error when the window is to be uploaded by what is known now.
// It is looked at again when its turn comes: the pieces ahead of it may have
// met an older server, or a folder that doesn't answer.
func (p *pathWindow) known() error {
	l := p.w.library
	l.mu.Lock()
	defer l.mu.Unlock()
	if time.Now().Before(p.folder.until) {
		p.upload(p.folder.closed)
	}
	if _, skip := l.skip[p.file]; skip {
		return errUploaded
	}
	if l.asked && !l.ok {
		return errNoPaths
	}
	return nil
}

// ask sends the window, and once more when the connection was lost without an
// answer though the server is there: a moment like that says nothing about
// the file, whose other windows would all be uploaded after it (refused).
func (p *pathWindow) ask(send func() error) error {
	err := send()
	if errors.Is(err, errASRLost) {
		p.w.logf("%s: the connection to Whisper dropped while it read its own library folder (%v); asking once more", p.who, err)
		err = send()
	}
	return err
}

// transcribe asks for the window once. What goes wrong is not sent again
// like this but uploaded (refused), except to a server that was busy or away
// and after a lost connection (ask).
func (p *pathWindow) transcribe(ctx context.Context, lang string, sync bool) (Transcript, error) {
	if err := p.known(); err != nil {
		return Transcript{}, err
	}
	if p.again && !p.still(ctx) {
		return Transcript{}, errNoPaths
	}
	p.again = true
	w := p.w
	tr, _, err := w.transcribeOnce(withBusyStart(ctx), w.HTTP, "", p, lang, !w.noVAD.Load(), sync && !w.noClean.Load())
	return tr, err
}

// still asks again whether the server can read windows, before the same one
// is sent once more: an older server put in this one's place hears the whole
// film each time, and that looks like another client's long job. A server that
// gives no status just now says nothing about it.
func (p *pathWindow) still(ctx context.Context) bool {
	var features []string
	err := p.w.getStatus(ctx, statusTimeout, "features", &features)
	if err != nil && !errors.Is(err, errNotInStatus) || slices.Contains(features, featurePathWindow) {
		return true
	}
	l := p.w.library
	l.mu.Lock()
	l.asked = false
	l.mu.Unlock()
	return p.w.readsPaths(ctx) // which says so in the log and on the status page
}

// detect asks for the window's language once, as transcribe does for its words.
func (p *pathWindow) detect(ctx context.Context) (string, float64, error) {
	if err := p.known(); err != nil {
		return "", 0, err
	}
	return p.w.detectLanguage(ctx, "", p)
}

// endpoint is ep, a path with or without a query, with the window added.
func (p *pathWindow) endpoint(ep string) string {
	sep := "?"
	if strings.Contains(ep, "?") {
		sep = "&"
	}
	return ep + sep + url.Values{"local_path": {p.path}, "start_ms": {strconv.FormatInt(p.start, 10)},
		"end_ms": {strconv.FormatInt(p.end, 10)}, "audio_stream": {strconv.Itoa(p.stream)}}.Encode()
}

var (
	errNoWindow    error = markErr("whisper: the answer doesn't say which window was read")
	errOtherWindow error = markErr("whisper: something else was read")
	// errNoPaths is a server that read windows and doesn't say so any more.
	errNoPaths error = markErr("whisper: the server can't read a window itself any more")
	// errUploaded is a file whose audio is uploaded by now.
	errUploaded error = markErr("whisper: this file's audio is uploaded")
	// errPathLate is a window out of time that is to be uploaded next.
	errPathLate  error = markErr("whisper: no answer in time")
	errOtherFile       = fmt.Errorf("%w: a file", errOtherWindow)
	// errFolderSilent is the server's own folder not answering it.
	errFolderSilent error = markErr("whisper: the folder doesn't answer there")
	// errFolderSlow is that folder being too slow to read from.
	errFolderSlow error = markErr("whisper: the folder is too slow there")
)

// check compares what an answer says was read, in its X-Window header or
// else its "window", with what was asked for.
func (p *pathWindow) check(header string, body []byte) error {
	raw := []byte(header)
	if header == "" {
		var a struct {
			Window json.RawMessage `json:"window"`
		}
		_ = json.Unmarshal(body, &a)
		raw = a.Window
	}
	got := struct {
		Start  int64 `json:"start_ms"`
		End    int64 `json:"end_ms"`
		Stream int   `json:"audio_stream"`
		Size   int64 `json:"file_size"`
	}{-1, -1, -1, -1}
	if json.Unmarshal(raw, &got) != nil || got.Start < 0 || got.End < 0 || got.Stream < 0 || got.Size < 0 {
		return errNoWindow
	}
	if got.Size != p.size {
		return fmt.Errorf("%w of %d bytes, not this one of %d", errOtherFile, got.Size, p.size)
	}
	// The server cuts an end past the film's end to it.
	if got.Start != p.start || got.Stream != p.stream || got.End > p.end || got.End < min(p.end, p.filmEnd) {
		return fmt.Errorf("%w: %d to %d ms of audio track %d, not %d to %d ms of audio track %d", errOtherWindow, got.Start, got.End, got.Stream, p.start, p.end, p.stream)
	}
	return nil
}

// refused says whether the window is to be uploaded after err: the server
// refused it, failed on it, dropped the connection twice or read something
// else, or a make is to go on after it ran out of time (errPathLate).
// Then the file's other windows are uploaded too, until the server was away
// (probe).
// Any other error, such as a busy server, counts as it does for an upload. But
// a window out of time may have been slow to read over there, or a proxy in
// front didn't wait for it. The server may still be at it, so nothing is sent
// at once, but the next try uploads. It may also have gone to an older server
// put in this one's place, which hears the whole film, so what it can do is
// asked again.
func (p *pathWindow) refused(err error) bool {
	l := p.w.library
	l.mu.Lock()
	defer l.mu.Unlock()
	if !p.busy || !errors.Is(err, errASRTimeout) { // a busy server says nothing about the folder
		p.folder.note(p.file, err)
	}
	var se statusError
	crash := errors.Is(err, errASRFailed) // it took the server down: not sent in any form
	if !crash && !errors.As(err, &se) && !errors.Is(err, errOtherWindow) && !errors.Is(err, errNoWindow) &&
		!errors.Is(err, errNoPaths) && !errors.Is(err, errUploaded) && !errors.Is(err, errPathLate) && !errors.Is(err, errFolderSilent) && !errors.Is(err, errASRLost) && !errors.Is(err, errASRForbidden) {
		l.asked = l.asked && !errors.Is(err, errASRTimeout)
		if errors.Is(err, errASRTimeout) && !p.busy {
			p.upload(err)
		}
		return false
	}
	l.asked = l.asked && !errors.Is(err, errPathLate)
	if errors.Is(err, errNoWindow) {
		l.ok, l.noWindow = false, true
	}
	// What the server can do is looked at again (probe), so that says nothing
	// about this file.
	if !errors.Is(err, errNoPaths) {
		p.upload(err)
	}
	return !crash
}

// upload has all of the file's audio uploaded from here on, as why says once
// in the log. pathLibrary.mu is held.
func (p *pathWindow) upload(why error) {
	l := p.w.library
	if _, again := l.skip[p.file]; again {
		return
	}
	if len(l.skip) >= librarySkipMax {
		clear(l.skip)
	}
	l.skip[p.file] = errors.Is(why, errASRFailed)
	p.w.logf("%s: Whisper couldn't read this from its own library folder (%v); this file's audio is uploaded", p.who, why)
}
