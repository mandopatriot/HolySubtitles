package plugin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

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
	// cutPauseMs is how far from its planned end a chunk may end instead.
	cutPauseMs = 7_000
	// echoSlackMs: a segment at the start of a chunk that starts this much
	// before the end of the last kept one has the previous chunk's speech
	// in it, heard again.
	echoSlackMs = 200
	// sameWordMs is how far apart the two hearings of a word may put it;
	// sameWordsMs for two words or more in a row that came without times.
	sameWordMs  = 1000
	sameWordsMs = 5000
	// Whisper makes up a lone thanks or "you" where audio starts: at an
	// upload's start and at each engineStepMs the engine decodes in. Such a
	// line starting within edgeSlackMs of one is dropped.
	engineStepMs = 30_000
	edgeSlackMs  = 250
)

// edgeFillers are the whole lines, lowercased and without punctuation, that
// are dropped at a piece edge. Anywhere else they are kept: people say them.
var edgeFillers = map[string]bool{"you": true, "thank you": true, "thank": true, "thanks for watching": true, "thank you for watching": true}

// fillerLine says whether text is one of edgeFillers.
func fillerLine(text string) bool {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	return edgeFillers[strings.Join(words, " ")]
}

// atEdge says whether relMs, a time inside an upload, is within
// edgeSlackMs of the upload's start or of a engineStepMs mark in it.
func atEdge(relMs int64) bool {
	if relMs < 0 {
		return false
	}
	m := relMs % engineStepMs
	return m <= edgeSlackMs || engineStepMs-m <= edgeSlackMs
}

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
	upload, win, err := cut(max(0, start-chunkPadMs))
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
	last := ownEnd+chunkPadMs >= dur // the upload reaches the end
	var tr Transcript
	giveUp := giveUpOf(ctx)
	for {
		err = m.queue.send(ctx, prioMake, nil, giveUp, func() error {
			var err error
			tr, err = m.asr.TranscribeChunk(ctx, upload, lang)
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
			return chunkFile{}, err
		}
		m.logf("Whisper gave no answer in time; no uploads for %s, then the chunk at %s is sent again: %v", pause, srtStamp(start), err)
	}
	if err != nil {
		return chunkFile{}, err
	}
	m.queue.answered()
	// The make's settled word timing, or this chunk's own if it can tell;
	// until then DTW is assumed (decideWordTiming's default).
	var timing string
	var lead float64
	sure := settled != nil
	if tr.Words {
		wt := decideWordTiming([]Transcript{tr})
		if settled != nil {
			wt = *settled
		}
		tr, lead, sure = moveWords(tr, wt.lead), wt.lead, wt.sure
		timing = wt.why
		// A mixed answer's reason already says how each mark moved (also
		// when restored from a kept chunk); one figure would be wrong.
		if !wt.perSegment && !strings.Contains(timing, " moved ") {
			timing = fmt.Sprintf("%s; word times moved %+.2f s", wt.why, wt.lead)
		}
	} else if settled != nil {
		timing, lead = settled.why, settled.lead
	}
	next := dur
	switch {
	case win.BrokenTo > 0:
		// The video can't be read from here to BrokenTo, where the next
		// chunk starts: this one keeps all it heard. A line that starts
		// after the sound is made up.
		ownEnd, next = win.EndMs, min(max(win.BrokenTo, start+1000), dur)
	case last:
		ownEnd = math.MaxInt64 // the last chunk keeps everything after start
	default:
		ownEnd = cutInPause(tr, win.BaseMs, ownEnd, win.EndMs)
		next = ownEnd
	}
	if win.BaseMs >= start {
		prev, left = nil, nil // no sound from before the cut is in it, so nothing is heard again
	}
	kept, dropped, fillers := ownSegments(tr, win.BaseMs, start, ownEnd, prev, left)
	if win.BrokenTo > 0 {
		endBy(kept, win.EndMs)
	}
	ch := chunkFile{Start: start, Next: next, Segs: kept, Timing: timing, Lead: lead, Settled: sure, Server: serverHash(m.server)}
	if win.BrokenAtStart && win.BaseMs-start > 1000 { // no chunk before it met this damage
		ch.damaged(start, win.BaseMs)
	}
	if win.BrokenTo > 0 {
		ch.damaged(min(win.EndMs, next), next)
	}
	var heard []tSeg
	for _, s := range byStart(tr.Segments) {
		if seg := segAt(s, win.BaseMs); !notSpeech(s) && seg.Text != "" {
			heard = append(heard, seg)
			if seg.StartMs >= ownEnd && win.BrokenTo == 0 {
				ch.Left = append(ch.Left, seg)
			}
		}
	}
	if n := lostWords(left, heard, append(slices.Clone(prev[max(0, len(prev)-3):]), kept...)); n > 1 {
		ch.Notes = append(ch.Notes, fmt.Sprintf("%d words heard in both chunks around %s are in neither one's lines", n, srtStamp(start)))
	}
	if dropped > 0 {
		ch.Notes = append(ch.Notes, droppedNote+strconv.Itoa(dropped))
	}
	if len(fillers) > 0 {
		ch.Notes = append(ch.Notes, fillers...)
		ch.Notes = append(ch.Notes, fillerNote+strconv.Itoa(len(fillers)))
	}
	if tr.Overruns > 0 {
		ch.Notes = append(ch.Notes, fmt.Sprintf("%d segments ran past the audio and were dropped", tr.Overruns))
	}
	return ch, nil
}

// endBy ends the segments said before end no later than that: Whisper can have
// the last line run on past the sound, over what the video has damaged after it.
func endBy(segs []tSeg, end int64) {
	for i, s := range segs {
		if s.StartMs >= end {
			continue
		}
		segs[i].EndMs = min(s.EndMs, end)
		for j, w := range s.Words {
			if w.StartMs < end {
				segs[i].Words[j].EndMs = min(w.EndMs, end)
			}
		}
	}
}

// cutInPause is where a chunk planned to end at end ends: in the middle of
// the widest pause Whisper heard within cutPauseMs of it, the nearest one when
// several are as wide. heardTo is where the upload ends.
func cutInPause(tr Transcript, baseMs, end, heardTo int64) int64 {
	lo, hi := end-cutPauseMs, min(end+cutPauseMs, heardTo)
	best, width := end, int64(-1)
	pause := func(from, to int64) {
		from, to = max(from, lo), min(to, hi)
		mid := (from + to) / 2
		if w := to - from; w > width || w == width && abs64(mid-end) < abs64(best-end) {
			best, width = mid, w
		}
	}
	said := baseMs
	for _, s := range byStart(tr.Segments) {
		if notSpeech(s) || cleanText(s.Text) == "" {
			continue
		}
		seg := segAt(s, baseMs)
		if seg.StartMs >= said {
			pause(said, seg.StartMs)
		}
		said = max(said, saidTo(seg))
	}
	pause(said, hi)
	return best
}

func byStart(segs []Segment) []Segment {
	segs = slices.Clone(segs)
	sort.SliceStable(segs, func(i, j int) bool { return segs[i].Start < segs[j].Start })
	return segs
}

// segAt is s in the video's time: the upload starts at baseMs.
func segAt(s Segment, baseMs int64) tSeg {
	at := func(sec float64) int64 { return baseMs + int64(math.Round(sec*1000)) }
	seg := tSeg{StartMs: at(s.Start), EndMs: at(s.End), Text: cleanText(s.Text)}
	for _, w := range s.Words {
		if w.End == 0 {
			continue // sent without times, in a line that starts with the upload
		}
		seg.Words = append(seg.Words, tWord{StartMs: at(w.Start), EndMs: at(w.End), Text: w.Word})
	}
	return seg
}

// saidTo is when a segment's last word ends: the segment's own end often
// runs on into the pause after it.
func saidTo(s tSeg) int64 {
	if n := len(s.Words); n > 0 {
		return max(s.StartMs, s.Words[n-1].EndMs)
	}
	return s.EndMs
}

// ownSegments keeps the speech of one chunk: segments Whisper did not mark
// as not speech, with text, starting in [start, ownEnd), what is left of those
// across the cut at start (restOf), and what the chunk before left to this one
// though it is said before the cut (leftBehind). prev is the speech kept
// before, and left what that chunk heard after the cut.
// Times move from the upload's to the video's by baseMs. dropped counts the
// not-speech segments; fillers describes each filler line dropped at a piece
// edge.
func ownSegments(tr Transcript, baseMs, start, ownEnd int64, prev, left []tSeg) (kept []tSeg, dropped int, fillers []string) {
	before, theirs := endOf(prev), wordsOfAll(left[:min(3, len(left))])
	segs := byStart(tr.Segments)
	for i, s := range segs {
		seg := segAt(s, baseMs)
		if seg.StartMs < start && saidTo(seg) <= start {
			var next []tWord
			for j := i + 1; j < len(segs) && len(next) == 0; j++ {
				if !notSpeech(segs[j]) {
					next, _ = wordsIn(segAt(segs[j], baseMs))
				}
			}
			if seg, theirs = before.leftBehind(seg, next, theirs); seg.Text == "" {
				continue // the chunk before has it
			}
		}
		if seg.StartMs >= ownEnd {
			continue // the next chunk's
		}
		if notSpeech(s) {
			dropped++
			continue
		}
		if seg.Text == "" {
			continue
		}
		if rel := int64(math.Round(s.Start * 1000)); fillerLine(seg.Text) && atEdge(rel) {
			fillers = append(fillers, fmt.Sprintf("dropped %q at %s, %.1f s into the upload", seg.Text, srtStamp(seg.StartMs), float64(rel)/1000))
			continue
		}
		if seg.StartMs < start+chunkPadMs && seg.StartMs < before.echo {
			if seg = before.restOf(seg); seg.Text == "" {
				continue // heard again across the cut
			}
		}
		kept = append(kept, seg)
	}
	return kept, dropped, fillers
}

// keptEnd is how the speech kept before a cut ends: its last words, whether
// they came with times, and when the last one ends. A segment that starts
// before echo has some of them in it, heard again.
type keptEnd struct {
	words     []tWord
	timed     bool
	end, echo int64
}

func endOf(kept []tSeg) keptEnd {
	e := keptEnd{timed: true, end: -1, echo: -1}
	kept = slices.Clone(kept[max(0, len(kept)-3):])
	slices.SortStableFunc(kept, func(a, b tSeg) int { return cmp.Compare(saidTo(a), saidTo(b)) })
	for _, s := range kept {
		ws, ok := wordsIn(s)
		e.words, e.timed, e.end = append(e.words, ws...), e.timed && ok, saidTo(s)
	}
	if n := len(e.words); n > 0 {
		e.echo = max(e.end-echoSlackMs, (e.words[n-1].StartMs+e.words[n-1].EndMs)/2)
	}
	return e
}

// restOf is what a segment heard across a cut adds to the speech kept before
// it: the words after that speech's last ones, or those after its end when
// these aren't in it. Its Text is "" when nothing is left.
func (e keptEnd) restOf(s tSeg) tSeg {
	words, timed := wordsIn(s)
	from := 0
	for from < len(words) && (words[from].StartMs+words[from].EndMs)/2 < e.end {
		from++
	}
	// Where s says the last words again: most of them in a row, and of
	// those the nearest in time.
	tail := e.words
	run, near := 0, int64(0)
	for i := range words {
		n := 0
		for n <= i && n < len(tail) && sameWord(words[i-n].Text, tail[len(tail)-1-n].Text) {
			n++
		}
		if n == 0 {
			continue
		}
		most := int64(sameWordMs)
		if n > 1 && !(timed && e.timed) {
			most = sameWordsMs
		}
		if d := abs64(words[i].EndMs - tail[len(tail)-1].EndMs); d < most && (n > run || n == run && d < near) {
			run, near, from = n, d, i+1
		}
	}
	return s.from(words, from)
}

// leftBehind is the end of a segment before the cut that the chunk before
// heard too, but as the first words after it: theirs, what that chunk left to
// this one. A word that stands alone in a pause can be put at either end of
// it. It is "" when that chunk has the segment, or didn't hear it at all. next
// is what this chunk heard next: when that starts with the same words, they
// are said there. The second result is what remains of theirs.
func (e keptEnd) leftBehind(s tSeg, next, theirs []tWord) (tSeg, []tWord) {
	same := func(a, b tWord) bool { return sameWord(a.Text, b.Text) }
	words, _ := wordsIn(s)
	for from, w := range words {
		rest := words[from:]
		n := len(rest)
		if n > len(theirs) || !slices.EqualFunc(rest, theirs[:n], same) {
			continue
		}
		if (w.StartMs+w.EndMs)/2 < e.end || theirs[0].StartMs-w.StartMs > sameWordsMs ||
			n <= len(e.words) && slices.EqualFunc(rest, e.words[len(e.words)-n:], same) {
			break // the last words that chunk kept, or others
		}
		if len(next) > 0 && same(next[0], theirs[0]) && (n == len(theirs) || !same(next[0], theirs[n])) {
			break
		}
		return s.from(words, from), theirs[n:]
	}
	return tSeg{}, theirs
}

// wordsOfAll is the words of several segments in a row.
func wordsOfAll(segs []tSeg) (out []tWord) {
	for _, s := range segs {
		ws, _ := wordsIn(s)
		out = append(out, ws...)
	}
	return out
}

// from is what is left of a segment, whose words are words, from one of them
// on. Its Text is "" when that has no word in it.
func (s tSeg) from(words []tWord, from int) tSeg {
	if from == 0 {
		return s
	}
	rest := tSeg{EndMs: s.EndMs}
	var b strings.Builder
	for i, w := range words[from:] {
		if i == 0 {
			rest.StartMs = w.StartMs
		}
		b.WriteString(w.Text)
	}
	rest.Text = cleanText(b.String())
	if !hasWords(rest.Text) {
		return tSeg{}
	}
	// Words move with their server's timing (moveWords) and the segment's
	// end doesn't: a short word alone could end before it starts.
	rest.EndMs = max(rest.EndMs, words[len(words)-1].EndMs, rest.StartMs+1)
	for _, w := range s.Words {
		if w.StartMs >= rest.StartMs {
			rest.Words = append(rest.Words, w)
		}
	}
	return rest
}

// lostWords counts the words the chunk before left to this one (left), that
// this one heard too (heard), and that neither wrote (kept).
func lostWords(left, heard, kept []tSeg) int {
	in := func(segs []tSeg, w tWord) bool {
		return slices.ContainsFunc(segs, func(s tSeg) bool {
			if s.EndMs < w.StartMs-sameWordMs || s.StartMs > w.StartMs+sameWordMs {
				return false
			}
			ws, _ := wordsIn(s)
			return slices.ContainsFunc(ws, func(x tWord) bool { return abs64(x.StartMs-w.StartMs) < sameWordMs && sameWord(x.Text, w.Text) })
		})
	}
	n := 0
	for _, s := range left {
		ws, _ := wordsIn(s)
		for _, w := range ws {
			if in(heard, w) && !in(kept, w) {
				n++
			}
		}
	}
	return n
}

// wordsIn is a segment's words, and whether their times are the server's own.
func wordsIn(s tSeg) ([]tWord, bool) {
	if ws := timedText(s); ws != nil {
		return ws, true
	}
	return spreadText(s), false
}

// spreadText is a segment's words when none came with times: its time is
// shared by their letters. In a script written without spaces each letter is a
// word.
func spreadText(s tSeg) []tWord {
	text := []rune(s.Text)
	at := func(i int) int64 { return s.StartMs + (s.EndMs-s.StartMs)*int64(i)/int64(len(text)) }
	var out []tWord
	from := 0
	for i := range text {
		if i+1 == len(text) || text[i] == ' ' || unspacedRune(text[i+1]) {
			out = append(out, tWord{StartMs: at(from), EndMs: at(i + 1), Text: string(text[from : i+1])})
			from = i + 1
		}
	}
	return out
}

func sameWord(a, b string) bool {
	x, _ := lettersOf([]rune(a))
	y, _ := lettersOf([]rune(b))
	return len(x) > 0 && slices.Equal(x, y)
}
