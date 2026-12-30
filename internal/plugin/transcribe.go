package plugin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"whisper-subtitles/internal/media"
)

// How a whole film reaches Whisper: in chunks of chunkMs, each read with
// chunkPadMs more on both sides so speech across a cut is heard whole. A
// chunk owns the speech that starts inside it; the pads only help Whisper.
// Whisper hears the speech at a cut twice and often splits it differently
// each time, so a chunk ends in a pause near its planned end (cutInPause), and
// the next one adds what is left of a segment across the cut (restOf).
const (
	chunkMs    = 90_000
	chunkPadMs = 15_000
	maxUnread  = 10 // a video with more than one part in this many damaged gets no subtitle
)

// offerKey is what an offer's key names: the track, its language, and the
// video's size and time, so an upgraded video never gets an old subtitle.
type offerKey struct {
	Track uint64
	Lang  string // two-letter code (keyLang); BaseLanguage of it goes to Whisper
	Size  int64
	MTime int64 // Unix seconds
	// Gen counts the times the subtitle was written again from the
	// refresh list. HolyArrs never picks a turned-down key for the file
	// again, so each one is a new key: v2:...:g<n>.
	Gen int
}

func (k offerKey) String() string {
	if k.Gen > 0 {
		return fmt.Sprintf("v2:t%d:%s:%d:%d:g%d", k.Track, k.Lang, k.Size, k.MTime, k.Gen)
	}
	return fmt.Sprintf("v1:t%d:%s:%d:%d", k.Track, k.Lang, k.Size, k.MTime)
}

var bokmal = regexp.MustCompile(`(?i)^(nb|nob)([-_]|$)`)

// keyLang is the language an offer's key names for track t, base otherwise.
// A Bokmål track stays nb there, as it was when nb was sent to Whisper: HolyArrs
// knows a subtitle by its key, and under a new one it would write again what
// it has, or what was turned down. A wish for both nb and no gets one key,
// so the track is transcribed once.
func keyLang(t media.Track, base string) string {
	if bokmal.MatchString(strings.TrimSpace(t.Language)) {
		return "nb"
	}
	return base
}

// base is the key without its generation: what generations are kept by.
func (k offerKey) base() string { k.Gen = 0; return k.String() }

var keyRe = regexp.MustCompile(`^(?:v1:t([0-9]{1,9}):([a-z]{2,3}):([0-9]{1,19}):(-?[0-9]{1,19})|v2:t([0-9]{1,9}):([a-z]{2,3}):([0-9]{1,19}):(-?[0-9]{1,19}):g([1-9][0-9]{0,5}))$`)

func parseKey(s string) (offerKey, error) {
	m := keyRe.FindStringSubmatch(s)
	if m == nil {
		return offerKey{}, fmt.Errorf("%q is not one of this plugin's keys", s)
	}
	var k offerKey
	var err error
	// Groups 1-4 are a v1 key's track, language, size and time; 5-8 a v2
	// key's, and 9 its generation.
	f := m[1:5]
	if m[1] == "" {
		f = m[5:9]
		if k.Gen, err = strconv.Atoi(m[9]); err != nil {
			return offerKey{}, err
		}
	}
	if k.Track, err = strconv.ParseUint(f[0], 10, 64); err != nil {
		return offerKey{}, err
	}
	k.Lang = f[1]
	if k.Size, err = strconv.ParseInt(f[2], 10, 64); err != nil {
		return offerKey{}, err
	}
	if k.MTime, err = strconv.ParseInt(f[3], 10, 64); err != nil {
		return offerKey{}, err
	}
	return k, nil
}

// resolveVideo finds a video by the folder name and path a hook job sends.
func resolveVideo(folders []Folder, folder, rel string) (string, os.FileInfo, error) {
	if folder == "" || rel == "" {
		return "", nil, errors.New("the video is in none of the plugin's folders")
	}
	if !safeRel(rel) {
		return "", nil, fmt.Errorf("refused path %q", rel)
	}
	for _, f := range folders {
		if f.Name != folder {
			continue
		}
		full, away, err := f.find(rel)
		switch {
		case away:
			return "", nil, fmt.Errorf("%w: %s can't be read or is empty", errFolderAway, folder)
		case err != nil:
			return "", nil, fmt.Errorf("%s is not a file in the %s folder", rel, folder)
		}
		fi, err := os.Stat(full)
		if err != nil {
			return "", nil, err
		}
		return full, fi, nil
	}
	return "", nil, fmt.Errorf("the %s folder is not approved for this plugin", folder)
}

// makeReq is one make, as the hook sends it.
type makeReq struct {
	Key      string `json:"key"`
	Language string `json:"language"`
	FileID   int64  `json:"file_id"`
	Folder   string `json:"folder"`
	Path     string `json:"path"`
}

// chunkTranscriber is the Whisper client as a make uses it.
type chunkTranscriber interface {
	TranscribeChunk(ctx context.Context, path, lang string) (Transcript, error)
}

// maker writes a subtitle from a video's audio.
type maker struct {
	dataDir string
	folders []Folder
	open    func(path string) (video, io.Closer, error)
	asr     chunkTranscriber
	server  string // asr's address
	queue   *asrQueue
	cache   *madeCache
	logf    func(format string, args ...any)
	// detect, when set, knows untagged tracks' languages: a make of one
	// needs its check to agree with the offer.
	detect *langDetector
	// pieceMs is the audio each upload owns; 0 means chunkMs.
	pieceMs int64
	// folderWait is how often a make looks for a folder that is away; 0
	// means a minute.
	folderWait time.Duration
	// reports, when set, keeps a report of each subtitle written.
	reports *reportStore
}

func (m *maker) piece() int64 {
	if m.pieceMs > 0 {
		return m.pieceMs
	}
	return chunkMs
}

// errMakeRule is a make refused before anything is sent to Whisper.
var errMakeRule = errors.New("can't write this subtitle")

// cached answers a make from the cache, when it was finished before for
// the video as it is now.
func (m *maker) cached(r makeReq) ([]byte, bool) {
	if _, _, err := m.current(r); err != nil {
		return nil, false
	}
	return m.cache.get(madeID(r.FileID, r.Key), r.FileID, r.Key)
}

// current checks r against the video as it is now: the key is one of ours,
// in the language asked, for a video of the same size and time.
func (m *maker) current(r makeReq) (string, offerKey, error) {
	rule := func(f string, a ...any) error { return fmt.Errorf("%w: %s", errMakeRule, fmt.Sprintf(f, a...)) }
	k, err := parseKey(r.Key)
	if err != nil {
		return "", k, rule("%v", err)
	}
	if media.BaseLanguage(k.Lang) == "" { // Irish, offered by an older version
		return "", k, rule("Whisper doesn't have the language %q", k.Lang)
	}
	if media.BaseLanguage(r.Language) != media.BaseLanguage(k.Lang) {
		return "", k, rule("asked for %q, but the offer was for %s", r.Language, k.Lang)
	}
	full, fi, err := resolveVideo(m.folders, r.Folder, r.Path)
	if errors.Is(err, errFolderAway) {
		return "", k, err // the video may be there again later
	}
	if err != nil {
		return "", k, rule("%v", err)
	}
	if fi.Size() != k.Size || fi.ModTime().Unix() != k.MTime {
		return "", k, rule("the video changed since the search; search again")
	}
	return full, k, nil
}

type giveUpKey struct{}

// withGiveUp tells a make when HolyArrs stops waiting for it: past that, a
// Whisper server that can't be reached fails the make instead of being
// waited for. Finished chunks are kept either way.
func withGiveUp(ctx context.Context, at func() time.Time) context.Context {
	return context.WithValue(ctx, giveUpKey{}, at)
}

func giveUpOf(ctx context.Context) func() time.Time {
	f, _ := ctx.Value(giveUpKey{}).(func() time.Time)
	return f
}

// make writes the subtitle r asks for, resuming from finished chunks.
func (m *maker) make(ctx context.Context, r makeReq) ([]byte, error) {
	rule := func(f string, a ...any) error { return fmt.Errorf("%w: %s", errMakeRule, fmt.Sprintf(f, a...)) }
	full, k, err := m.current(r)
	// A failed make holds the language back for a day in HolyArrs, so one
	// whose folder is away waits for it as long as HolyArrs waits.
	giveUp, wait := giveUpOf(ctx), cmp.Or(m.folderWait, time.Minute)
	for errors.Is(err, errFolderAway) && giveUp != nil && time.Now().Add(wait).Before(giveUp()) {
		m.logf("%s, %s: %v; looking again in %s", filepath.Base(r.Path), r.Language, err, wait)
		sleepCtx(ctx, wait)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		full, k, err = m.current(r)
	}
	if err != nil {
		return nil, err
	}
	id := madeID(r.FileID, r.Key)
	if b, ok := m.cache.get(id, r.FileID, r.Key); ok {
		return b, nil
	}
	v, closer, err := m.open(full)
	if err != nil {
		return nil, rule("%v", err)
	}
	defer closer.Close()
	stopWith(ctx, v)
	var t media.Track
	found := false
	for _, tr := range v.AllTracks() {
		if tr.Number == k.Track {
			t, found = tr, true
		}
	}
	lang := media.BaseLanguage(k.Lang)
	switch {
	case !found:
		return nil, rule("the video has no track %d any more", k.Track)
	case !t.Dialogue():
		return nil, rule("track %d is not a dialogue audio track", k.Track)
	case media.BaseLanguage(t.Language) == "":
		// Untagged: only the plugin's own check says what it is.
		if m.detect == nil {
			return nil, rule("track %d has no language tag", k.Track)
		}
		dk := detectKey{Folder: r.Folder, Path: r.Path, Size: k.Size, MTime: k.MTime, Track: k.Track}
		if got, _, why := m.detect.untaggedLanguage(dk, v.AllTracks()); got != lang {
			if why == "" {
				why = fmt.Sprintf("its check found %s", got)
			}
			return nil, rule("untagged track %d is not %s by the plugin's check: %s", k.Track, k.Lang, why)
		}
	case media.BaseLanguage(t.Language) != lang:
		return nil, rule("track %d is %q, not %s", k.Track, t.Language, k.Lang)
	}
	dur := v.Duration()
	if dur <= 0 {
		return nil, rule("the video's duration is unknown")
	}
	if err := m.cache.openWork(id, r.FileID, r.Key); err != nil {
		return nil, err
	}
	name := filepath.Base(r.Path)
	if at, ok := m.cache.quiet(id, m.server); ok {
		return nil, fmt.Errorf("%w in %s on %s, and the video is the same", errNoSpeech, k.Lang, at.Local().Format("2 January"))
	}
	var segs, left []tSeg
	var chunks []writeChunk // for the written report
	var dropped, fillers int
	var unread int64
	heard := false // anything at all, in any chunk
	start, i, reused := int64(0), 0, 0
	// The make's word timing, settled by the first chunk that can tell
	// (decideWordTiming's sure) and kept from then on, a resumed make
	// included. Chunks before it assume DTW, so when the settled timing is
	// not DTW, cues shift once at that chunk. That is usually the first
	// chunk with speech, and never later chunks flipping back and forth.
	var settled *wordTiming
	lastTiming := ""
	for start < dur {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ch, ok := m.cache.chunk(id, i)
		if ok && ch.Start == start {
			reused++
			// Another server may time its words another way.
			if ch.Settled && settled == nil && ch.Server == serverHash(m.server) {
				settled = &wordTiming{lead: ch.Lead, why: ch.Timing, sure: true}
				lastTiming = ch.Timing
			}
		} else {
			if reused > 0 && reused == i {
				m.logf("%s, %s: resuming at chunk %d of about %d (%s); %d chunks reused from before",
					name, k.Lang, i+1, (dur+m.piece()-1)/m.piece(), srtStamp(start), reused)
			}
			cctx := withUploadName(ctx, fmt.Sprintf("%s, %s, chunk %d at %s", name, k.Lang, i+1, srtStamp(start)))
			ch, err = m.chunk(cctx, v, t, lang, start, dur, segs, left, settled)
			if err != nil {
				return nil, fmt.Errorf("%s, %s, chunk %d at %s: %w", name, k.Lang, i+1, srtStamp(start), err)
			}
			ch.Server = serverHash(m.server)
			if err := m.cache.putChunk(id, i, ch); err != nil {
				return nil, err
			}
			for _, n := range ch.Notes {
				m.logf("%s, %s, chunk %d: %s", name, k.Lang, i+1, n)
			}
			if ch.Timing != "" && ch.Timing != lastTiming {
				m.logf("%s, %s, chunk %d: word timing: %s", name, k.Lang, i+1, ch.Timing)
				lastTiming = ch.Timing
			}
			if ch.Settled && settled == nil {
				settled = &wordTiming{lead: ch.Lead, why: ch.Timing, sure: true}
			}
		}
		for _, u := range ch.Unread {
			unread += u[1] - u[0]
		}
		if unread > dur/maxUnread {
			return nil, rule("%s of the video can't be read, the last at %s: the file is damaged", time.Duration(unread)*time.Millisecond, srtStamp(ch.Next))
		}
		heard = heard || !ch.nothing()
		dropped += countNote(ch.Notes, droppedNote)
		fillers += countNote(ch.Notes, fillerNote)
		chunks = append(chunks, writeChunk{StartMs: ch.Start, EndMs: ch.Next, Dropped: countNote(ch.Notes, droppedNote), Fillers: countNote(ch.Notes, fillerNote), Unread: ch.Unread})
		segs, left = append(segs, ch.Segs...), ch.Left
		start, i = ch.Next, i+1
	}
	if reused > 0 && reused == i {
		m.logf("%s, %s: all %d chunks reused from before", name, k.Lang, reused)
	}
	body, n, lines, err := buildSRTLines(segs, dur)
	if err != nil {
		if errors.Is(err, errNoSpeech) {
			// A server that heard nothing at all may be the one at fault, so
			// only a video it heard something in is known to be quiet.
			if heard {
				if err := m.cache.putQuiet(id, m.server); err != nil {
					m.logf("could not note that %s has almost no speech: %v", name, err)
				}
			}
			return nil, fmt.Errorf("%w in %s (%d lines)", err, k.Lang, n)
		}
		return nil, err
	}
	if err := m.cache.put(id, r.FileID, r.Key, body); err != nil {
		m.logf("could not keep the finished subtitle: %v", err)
	}
	if m.reports != nil {
		m.reports.putWrite(buildWriteReport(r, lines, chunks, dur))
	}
	m.logf("%s, %s: wrote %d lines in %d chunks; %d segments dropped as not speech, %d as filler at a piece edge", name, k.Lang, n, i, dropped, fillers)
	return body, nil
}

const (
	droppedNote = "segments dropped as not speech: "
	fillerNote  = "segments dropped as filler at a piece edge: "
)

func countNote(notes []string, prefix string) int {
	n := 0
	for _, s := range notes {
		if v, ok := strings.CutPrefix(s, prefix); ok {
			c, _ := strconv.Atoi(v)
			n += c
		}
	}
	return n
}

// chunk cuts, sends and stitches the chunk owning speech from start. prev is
// the speech kept so far, for the echo rule, and left what the chunk before
// heard past its end.
func (m *maker) chunk(ctx context.Context, v video, t media.Track, lang string, start, dur int64, prev, left []tSeg, settled *wordTiming) (chunkFile, error) {
	from := max(0, start-chunkPadMs)
	if p := byPath(ctx, uploadName(ctx), m.asr, v, t, from, start+m.piece()+chunkPadMs-from); p != nil {
		var tr Transcript
		err := p.ask(func() (err error) {
			tr, err = m.send(ctx, start, p, func() (Transcript, error) { return p.transcribe(ctx, lang, false) })
			return err
		})
		switch {
		case p.refused(err):
		case err != nil:
			return chunkFile{}, err
		default:
			return ownChunk(tr, media.Window{BaseMs: p.start, EndMs: min(p.end, p.filmEnd)}, start, start+m.piece(), dur, prev, left, settled), nil
		}
	}
	cut := func(from int64) (string, media.Window, error) {
		f, err := newWindowFile(m.dataDir)
		if err != nil {
			return "", media.Window{}, err
		}
		win, err := v.Extract(t, from, start+m.piece()+chunkPadMs-from, uploadCapBytes, f)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return f.Name(), win, err
	}
	upload, win, err := cut(from)
	defer func() { os.Remove(upload) }()
	if err == nil && win.BrokenTo > 0 && win.EndMs <= start {
		// Only what was heard before the damaged spot: this chunk starts
		// after it.
		os.Remove(upload)
		upload, win, err = cut(start)
	}
	if err != nil {
		return chunkFile{}, err
	}
	ownEnd := start + m.piece()
	if win.Blocks == 0 && win.BrokenTo > 0 {
		// Damaged from here to past the window's end, as at the film's start.
		ch := chunkFile{Start: start, Next: min(max(win.BrokenTo, start+1000), dur)}
		ch.damaged(start, ch.Next)
		return ch, nil
	}
	if win.Blocks == 0 {
		// No audio here (a gap in the track): nothing to hear.
		return chunkFile{Start: start, Next: min(ownEnd, dur), Notes: []string{noAudioNote}}, nil
	}
	if win.Capped {
		ownEnd = win.EndMs - chunkPadMs
		if ownEnd-start < minWindowMs {
			return chunkFile{}, fmt.Errorf("%w: the %s audio track is too large per second to send (%d MiB held %d s)",
				errMakeRule, t.CodecID, uploadCapBytes>>20, max(0, win.DurationMs())/1000)
		}
	}
	tr, err := m.send(ctx, start, nil, func() (Transcript, error) { return m.asr.TranscribeChunk(ctx, upload, lang) })
	if err != nil {
		return chunkFile{}, err
	}
	return ownChunk(tr, win, start, ownEnd, dur, prev, left, settled), nil
}

// send asks for the chunk owning speech from start when its turn comes. One by
// path that ran out of time isn't sent again but errPathLate, to be uploaded.
func (m *maker) send(ctx context.Context, start int64, p *pathWindow, ask func() (Transcript, error)) (tr Transcript, err error) {
	giveUp := giveUpOf(ctx)
	for {
		err = m.queue.send(ctx, prioMake, nil, giveUp, func() (err error) {
			tr, err = ask()
			return err
		})
		if !errors.Is(err, errASRTimeout) {
			break
		}
		// A busy or stuck server: wait out the backoff (the next send waits
		// for it) and send the chunk again, unless HolyArrs stops waiting
		// first. Finished chunks are kept either way.
		pause := m.queue.timedOut()
		if giveUp != nil && time.Now().Add(pause).After(giveUp()) {
			m.logf("Whisper gave no answer in time, and the pause of %s runs past HolyArrs's wait: %v", pause, err)
			return tr, err
		}
		m.logf("Whisper gave no answer in time; no uploads for %s, then the chunk at %s is sent again: %v", pause, srtStamp(start), err)
		if p != nil && !p.busy {
			return tr, fmt.Errorf("%w (%v)", errPathLate, err)
		}
	}
	if err == nil {
		m.queue.answered()
	}
	return tr, err
}
