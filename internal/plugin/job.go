package plugin

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"whisper-subtitles/internal/media"
)

// Limits for the audio check (plan sections 3 and 5).
const (
	uploadCapBytes = 64 << 20 // one window's upload
	minWindowMs    = 30_000   // a window shorter than this is not sent
	backoffFirst   = 5 * time.Minute
	backoffMax     = 60 * time.Minute
)

// videoExts are the containers read today. MP4 and others are skipped with
// a log line until they are built.
var videoExts = map[string]bool{".mkv": true, ".webm": true, ".mk3d": true}

// video is what the check reads from a video file.
type video interface {
	Duration() int64 // ms
	AllTracks() []media.Track
	Extract(t media.Track, startMs, durMs, maxBytes int64, w io.Writer) (media.Window, error)
}

type mkvVideo struct {
	*media.MKV
	path string
	size int64
}

func (v mkvVideo) Duration() int64          { return v.DurationMs }
func (v mkvVideo) AllTracks() []media.Track { return v.Tracks }

// stopWith makes reading v end with ctx: HolyArrs kills a plugin 5 s after
// asking it to stop.
func stopWith(ctx context.Context, v video) {
	if s, ok := v.(interface{ StopWith(context.Context) }); ok {
		s.StopWith(ctx)
	}
}

// openVideo opens a Matroska or WebM file for reading as a stream.
func openVideo(p string) (video, io.Closer, error) {
	if !videoExts[strings.ToLower(filepath.Ext(p))] {
		return nil, nil, fmt.Errorf("%w: the %s container is not supported yet (MKV and WebM are)", errRule, filepath.Ext(p))
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	m, err := media.OpenMKV(f, fi.Size())
	if diskError(err) {
		f.Close()
		return nil, nil, fmt.Errorf("can't read %s: %w", filepath.Base(p), err) // for now: tried again
	}
	if err != nil {
		f.Close()
		return nil, nil, fmt.Errorf("%w: can't read %s: %v", errRule, filepath.Base(p), err)
	}
	return mkvVideo{m, p, fi.Size()}, f, nil
}

// transcriber is the Whisper client as the check uses it.
type transcriber interface {
	Transcribe(ctx context.Context, path, lang string) (Transcript, error)
}

// checker checks one subtitle against the audio and syncs it when sure.
type checker struct {
	ha        *HolyArrs
	asr       transcriber
	queue     *asrQueue
	dataDir   string
	checkOnly bool
	// turnDown turns down a fetched subtitle the integrity check finds
	// doesn't match the speech or ends early (turn_down_misfits).
	turnDown bool
	logf     func(format string, args ...any)
	open     func(path string) (video, io.Closer, error)
	// folders are the approved ones, to find another video that has the same
	// subtitle file (otherCut).
	folders []Folder
	// synced, when set, is told of each subtitle row a sync created.
	synced func(SyncedRow)
	heard  heardVideos
}

// readSub reads a subtitle file (at most maxSubBytes) and its SHA-256. One
// that is gone since it was located is tried again: its title may be moving.
func readSub(p string) ([]byte, [32]byte, error) {
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, [32]byte{}, fmt.Errorf("%w: the subtitle's file is gone, though HolyArrs still lists it there, as while it moves the title", errCutOff)
	}
	if err != nil {
		return nil, [32]byte{}, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxSubBytes+1))
	if err != nil {
		return nil, [32]byte{}, err
	}
	if len(b) > maxSubBytes {
		return nil, [32]byte{}, fmt.Errorf("%w: the subtitle is over %d bytes", errRule, maxSubBytes)
	}
	return b, sha256.Sum256(b), nil
}

// errHearAnew ends a check that would turn a subtitle down by kept pieces.
var errHearAnew = errors.New("the video has to be heard anew")

// check is the app's checkFunc. HolyArrs never takes a subtitle again that was
// turned down, so one bad hearing mustn't do that to every subtitle of the
// video for a day: the last word is with pieces heard for this one.
func (k *checker) check(ctx context.Context, c Candidate, loc Located) error {
	err := k.checkBy(ctx, c, loc, true)
	if errors.Is(err, errHearAnew) {
		k.logf("%s: what was heard earlier would turn it down, so the video is heard anew", c)
		*outcomeOf(ctx) = syncOutcome{}
		err = k.checkBy(ctx, c, loc, false)
	}
	return err
}

// checkBy checks c, by the kept pieces of its video if it may and there are any.
func (k *checker) checkBy(ctx context.Context, c Candidate, loc Located, mayKept bool) (err error) {
	b, sum, err := readSub(loc.Sub)
	if err != nil {
		return err
	}
	cues, err := readCues(b, c.Format)
	if err != nil {
		return fmt.Errorf("%w: %v", errRule, err)
	}
	cues = spacedCues(latinCues(cues, c.Language), c.Language)
	state := videoState(loc.Video)
	loc.video = state
	v, closer, err := k.open(loc.Video)
	if err != nil {
		return err
	}
	defer closer.Close()
	stopWith(ctx, v)
	ch, none := media.PickAudio(v.AllTracks(), c.Language)
	lang := ""
	if !ch.Untagged {
		lang = media.BaseLanguage(ch.Track.Language)
	}
	if none != nil {
		if ch.Track, lang, err = k.voiceTrack(ctx, c, v, none); err != nil {
			return err
		}
	}
	// Kept windows without word times would count as lost here, so they are
	// heard anew.
	var wins []WindowText
	look := k.checkOnly
	use := heardUse(c.Language, sum, look)
	other := heardUse(c.Language, sum, !look)
	words := none == nil // by the voice it doesn't matter which words were said
	// Told nothing, listen goes by the subtitle's language when Whisper takes
	// that for others: pieces heard for one of those are no use here.
	told := lang
	if lang == "" && closeLanguages(c.Language, c.Language) {
		told = "?" + media.BaseLanguage(c.Language)
	}
	if with, kept := k.heard.of(ctx, loc.Video, state, ch.Track, told, use); mayKept && kept != nil && loseWordless(kept, c.Language) == 0 {
		ctx, wins = with, kept
		outcomeOf(ctx).kept = true
		k.logf("%s: checked by what was heard of this video less than a day ago", c)
		defer func() {
			// A check that is tried again goes by them again.
			if !words || err != nil && (ctx.Err() != nil || stoppedByLimit(ctx, err)) {
				return
			}
			// The next one of this subtitle hears the video, also when Check only
			// was turned on or off in between, but for the sync after a look.
			uses := []string{use, other}
			if outcomeOf(ctx).CheckOnly {
				uses = uses[:1]
			}
			if err := k.heard.used(loc.Video, state, ch.Track, told, uses...); err != nil && !errors.Is(err, fs.ErrNotExist) {
				k.logf("%s: %v", c, err)
			}
		}()
	}
	durMs, err := windowDur(ch.Track)
	if err != nil {
		return err
	}
	if wins == nil {
		if wins, err = k.listen(ctx, c.String(), v, ch.Track, lang, c.Language, durMs); err != nil {
			return err
		}
		if n := loseWordless(wins, c.Language); n > 0 {
			k.logf("%s: %d of %d windows came back without word timings; they count as lost", c, n, len(wins))
		}
		ctx = k.timeWords(ctx, c, wins)
		heardFor := use
		if !words {
			heardFor = ""
		}
		if err := k.heard.keep(ctx, loc.Video, state, ch.Track, told, heardFor, wins); err != nil {
			k.logf("%s: what was heard couldn't be kept for other subtitles: %v", c, err)
		}
	}
	if lang == "" {
		lang = agreedLang(wins)
	}
	// From here on, every outcome keeps a report of what was heard and
	// decided (buildReport); runJob saves it with the outcome.
	var (
		repFit *FitResult
		repFix *SyncFix
		repIG  *integrity
		unsent string // why a fix was held back
	)
	defer func() {
		var held *unsentFix
		if outcomeOf(ctx).shared { // it stays as it is, and so it is measured
			held = FitResult{OffsetMs: repFix.OffsetMS, FromFPS: repFix.FromFPS}.unsent(unsentShared)
			for _, b := range repFix.Breaks {
				if held.Parts = true; abs64(b.OffsetMS) > abs64(held.Ms) {
					held.Ms = b.OffsetMS
				}
			}
			repFix = nil
		}
		if err != nil { // no fix was sent, so it is measured as it is
			repFix = nil
		}
		rep := buildReport(c, cues, slices.Concat(wins, outcomeOf(ctx).others), v.Duration(), repFit, repFix, repIG)
		rep.SHA256, rep.Folder = fmt.Sprintf("%x", sum), loc.Folder
		rep.MaybeSpeed, rep.Kept, rep.Unsent = outcomeOf(ctx).maybeSpeed, outcomeOf(ctx).kept, held
		if unsent != "" && !c.Machine { // a machine's is never synced, whatever it needs
			rep.Unsent = repFit.unsent(unsent)
		}
		outcomeOf(ctx).Report = rep
	}()
	if other := heardOther(wins, c.Language); (none != nil || ch.Untagged) && !c.Forced && !c.Machine && v.Duration() >= media.ShortMs && other != "" {
		why := whyNoWords(c.Language, v.AllTracks(), ch.Track, other)
		repIG = &integrity{byVoice: true, OtherVersion: why}
		say, fix, err := k.voiceAlone(ctx, c, v, ch.Track, lang, durMs, cues, wins, other)
		if err != nil {
			return err
		}
		why = say + "; " + why
		repIG.OtherVersion = why
		if fix != nil {
			repFix = fix
			return k.send(ctx, c, loc, &sum, *fix, why)
		}
		return fmt.Errorf("%w: %s", errRule, why)
	}
	words = true
	// An odd speed comes first: read without it, such a subtitle ends early or
	// late, and its pieces look like many breaks. At its speed it is judged like
	// any other: one for half of the film isn't synced.
	if none == nil && !c.Machine && !c.Forced {
		fix, r, why, all, err := k.oddSpeed(ctx, c, v, ch.Track, lang, durMs, cues, wins)
		if err != nil {
			return err
		}
		if r != nil {
			wins = all
			ig, heard, err := k.fits(ctx, c.String(), v, ch.Track, lang, c.Language, durMs, cues, wins, r)
			if err != nil {
				return err
			}
			repFit, repIG, wins = r, &ig, heard
			if len(ig.Flags) > 0 {
				k.logf("%s: not synced, though it %s", c, why)
				return k.misfit(ctx, c, loc, sum, ig)
			}
			repFix = &fix
			return k.send(ctx, c, loc, &sum, fix, why)
		}
	} else if !c.Machine && !c.Forced {
		noteSpeed(ctx, rateLook(cues, wins, c.Language), wins)
	}
	// A subtitle that plainly doesn't fit the speech is not synced: it is
	// reported, and turned down when the owner asked for that.
	// Text without spaces between words is matched by pairs of characters,
	// which the integrity check wasn't measured with, so it is only synced.
	if !c.Forced && !unspaced(cues, c.Language) {
		var ig integrity
		if ig, wins, err = k.fits(ctx, c.String(), v, ch.Track, lang, c.Language, durMs, cues, wins, nil); err != nil {
			return err
		}
		repFit, repIG = &ig.fit, &ig
		if c.Machine {
			ig = ig.without(integNoMatch)
		}
		if ig.has(integNoMatch) {
			why, audio, has, err := k.otherVersion(ctx, c, v.AllTracks())
			if err != nil {
				return err
			}
			if why != "" {
				ig = ig.without(integNoMatch)
				ig.OtherVersion = fmt.Sprintf("it doesn't follow the %s audio that was heard; %s", languageName(media.BaseLanguage(c.Language)), why)
				if len(ig.Flags) == 0 {
					say, fix, err := k.byVoice(ctx, c, v, cues, wins, ig.fit.before, audio, has)
					if err != nil {
						return err
					}
					why := ig.OtherVersion
					ig.OtherVersion += "; " + say
					if fix != nil {
						repFix = fix
						return k.send(ctx, c, loc, &sum, *fix, ig.OtherVersion)
					}
					// What the voice says comes first: the status page shows
					// that much of a note, and cuts a long one at its end.
					return fmt.Errorf("%w: %s; %.0f%% of the segments heard match one of its lines, so %s", errRule, say, 100*ig.Match, why)
				}
			}
		}
		if len(ig.Flags) > 0 {
			return k.misfit(ctx, c, loc, sum, ig)
		}
	}
	usual := slices.Clone(wins)
	// A refine that fails keeps the windows already heard for the report. A
	// machine translation is never synced, so no window is sent to find or
	// place its breaks.
	if !c.Machine {
		more, err := k.refine(ctx, c.String(), v, ch.Track, lang, c.Language, durMs, cues, wins)
		if err != nil {
			return err
		}
		wins = more
		if wins, err = k.hearQuiet(ctx, c.String(), v, ch.Track, lang, c.Language, durMs, cues, wins); err != nil {
			return err
		}
		// Its end windows count in the report whatever they decide.
		if wins, err = k.hearEnds(ctx, c.String(), v, ch.Track, lang, c.Language, durMs, cues, wins); err != nil {
			return err
		}
	}
	r := fitSubtitle(cues, c.Language, wins)
	repFit = &r
	if why, ok := tooShort(wins); ok {
		r.Reason = why
		return fmt.Errorf("%w: %s", errRule, r)
	}
	if !r.Sync {
		if why, ok := r.wrongPart(cues, c.Language, wins); ok {
			r.partOff, r.Reason = true, why
			r.partPieces, r.partMs = r.farPart(cues, c.Language, wins)
		} else if odd := r.oddPieces(wins); odd != "" {
			r.Reason += ", but " + odd // no semicolon: the pages show the part before one
		}
		// Too few windows, when lost windows could be why: the language rule
		// counts only when the lost ones could have made up the shortfall.
		lost, first := lostWindows(wins)
		langShort := r.LangWindows < fitMinLangWindows && r.LangWindows+lost >= fitMinLangWindows
		if lost > 0 && (r.TooFew || langShort) {
			return fmt.Errorf("%w: %d of %d windows were lost (%v); %s", errCutOff, lost, len(wins), first, r)
		}
		for _, w := range wins {
			if w.Err != nil && (r.TooFew || r.LangWindows < fitMinLangWindows) {
				return fmt.Errorf("%w: some windows couldn't be checked (%v); %s", errRule, w.Err, r)
			}
		}
		if r.TooFew && !c.Machine && repIG != nil && repIG.Judged && repIG.Match < dubLowMatch {
			// No score by the few lines that match, and the reason. HolyArrs
			// failing just now costs another try, not a score it shouldn't get.
			why, audio, has, err := k.otherVersion(ctx, c, v.AllTracks())
			if err != nil {
				return err
			}
			if why != "" {
				say, fix, err := k.byVoice(ctx, c, v, cues, usual, r.before, audio, has)
				if err != nil {
					return err
				}
				r.Reason = say + "; " + r.Reason + "; " + why
				why += "; " + say
				repIG.OtherVersion = fmt.Sprintf("only %.0f%% of the segments heard match one of its lines; %s", 100*repIG.Match, why)
				if fix != nil {
					repFix = fix
					return k.send(ctx, c, loc, &sum, *fix, repIG.OtherVersion)
				}
			}
		}
		return fmt.Errorf("%w: %s", errRule, r)
	}
	if lost, first := lostWindows(wins); lost > 0 && !c.Machine && r.lostPart(wins) {
		return fmt.Errorf("%w: %d of %d windows were lost (%v), so part of the film wasn't heard; no fix is sent for lines nobody heard", errCutOff, lost, len(wins), first)
	}
	if !c.Machine && r.lostPart(wins) { // damaged or refused: another try hears no more
		n, first := unheardWindows(wins)
		unsent = unsentPart
		r.Sync, r.Reason = false, fmt.Sprintf("%d of %d windows couldn't be heard (%v), so part of the film wasn't heard; no fix is sent for lines nobody heard", n, len(wins), first)
		return fmt.Errorf("%w: %s", errRule, r)
	}
	if why, ok := r.endUnheard(cues, v.Duration()); ok {
		unsent = unsentEnd
		r.Sync, r.Reason = false, why
		return fmt.Errorf("%w: %s", errRule, r)
	}
	if why, ok := r.oddEnd(); ok {
		unsent = unsentOdd
		r.Sync, r.Reason = false, why
		return fmt.Errorf("%w: %s", errRule, r)
	}
	if c.Machine {
		return fmt.Errorf("%w: %s", errRule, machineNote(r))
	}
	fix := SyncFix{OffsetMS: r.OffsetMs, FromFPS: r.FromFPS, ToFPS: r.ToFPS}
	if len(r.Segments) > 1 {
		if fix, wins, r, err = k.fixWithBreaks(ctx, c.String(), v, ch.Track, lang, c.Language, durMs, cues, wins, r); err != nil {
			if errors.Is(err, errRule) {
				unsent = unsentBreak
			}
			return err
		}
	}
	repFix = &fix
	return k.send(ctx, c, loc, &sum, fix, r.String())
}

// timeWords moves the words in wins to when they are said. How the server
// timed them is decided once for the check, from all its first windows, and
// applied to every window it hears later, by the context returned; an answer
// that names its own word_timing goes by that (moveWords).
func (k *checker) timeWords(ctx context.Context, c Candidate, wins []WindowText) context.Context {
	var trs []Transcript
	for _, w := range wins {
		if w.Err == nil && w.Tr.Words {
			trs = append(trs, w.Tr)
		}
	}
	if len(trs) == 0 {
		return ctx
	}
	wt := decideWordTiming(trs)
	if wt.perSegment {
		k.logf("%s: word timing: %s", c.String(), wt.why)
	} else {
		k.logf("%s: word timing: %s; word times moved %+.2f s", c.String(), wt.why, wt.lead)
	}
	for i := range wins {
		wins[i].Tr = moveWords(wins[i].Tr, wt.lead)
	}
	return withWordLead(ctx, wt.lead)
}

// send has HolyArrs sync the subtitle, whose file had the hash in sum when it
// was read, and puts the new file's there. why is for the log. A file that a
// video of another length has too is left as it is: the fix fits only this one.
func (k *checker) send(ctx context.Context, c Candidate, loc Located, sum *[32]byte, fix SyncFix, why string) error {
	others, err := k.unchanged(ctx, c, loc, *sum)
	if err != nil {
		return err
	}
	if len(others) > 0 {
		cut, err := k.otherCut(loc, others)
		if err != nil {
			return err
		}
		if cut != "" {
			outcomeOf(ctx).shared = true
			return fmt.Errorf("%w: only reported, as %s; the fix would be %s: %s", errRule, cut, fix, why)
		}
		// A sleeping disk takes seconds to read those headers.
		if _, err := k.unchanged(ctx, c, loc, *sum); err != nil {
			return err
		}
	}
	out := outcomeOf(ctx)
	out.Fix = fix
	if k.checkOnly {
		k.logf("%s: check only, would send %s: %s", c, fix, why)
		out.CheckOnly = true
		return nil
	}
	// HolyArrs may have synced it by the time a stop or the job's time limit
	// ends ctx, so the call gets a moment more to say so.
	sctx, cancel := afterStop(ctx)
	defer cancel()
	nr, err := k.ha.patient().Sync(sctx, c.SubtitleID, fix)
	if err != nil {
		return fmt.Errorf("sync %s: %w", fix, err)
	}
	out.Synced, out.NowID = true, nr.ID
	_, *sum, _ = readSub(loc.Sub) // the file the report is about from now on
	k.logf("%s: synced %s, now subtitle %d: %s", c, fix, nr.ID, why)
	if k.synced != nil {
		k.synced(SyncedRow{SubtitleID: nr.ID, TitleID: c.TitleID, FileID: c.FileID, Path: c.SubRel, CreatedAt: nr.CreatedAt})
	}
	if len(fix.Breaks) > 0 {
		// HolyArrs counts, for each break, the lines it left out and cut short.
		if b, err := json.Marshal(nr.Sync["breaks"]); err == nil && nr.Sync["breaks"] != nil {
			k.logf("%s: HolyArrs's breaks: %s", c, b)
		}
	}
	return nil
}

// syncGrace is how long a Sync call or a turn-down may run on after its job
// was ended. A stop leaves the plugin 5 seconds.
const syncGrace = 3 * time.Second

// afterStop is ctx for such a call: it ends syncGrace after ctx does.
func afterStop(ctx context.Context) (context.Context, context.CancelFunc) {
	sctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(syncGrace, cancel) })
	return sctx, func() { stop(); cancel() }
}

// machineNote says how far off a machine translation is and why it stays so.
// HolyArrs replaces one as soon as it finds a subtitle a person made, but its
// search leaves out every subtitle with a Sync fix, so a sync would keep the
// translation for good.
func machineNote(r FitResult) string {
	need := fmt.Sprintf("a shift of %+.1f s", float64(r.OffsetMs)/1000)
	if len(r.Segments) > 1 {
		parts := make([]string, len(r.Segments))
		for i, g := range r.Segments {
			parts[i] = fmt.Sprintf("%+.1f s", float64(g.OffsetMs)/1000)
		}
		need = "shifts of " + strings.Join(parts, ", ") + " in its parts"
	}
	if r.FromFPS != 0 {
		need = fmt.Sprintf("a frame-rate change from %g to %g fps and %s", r.FromFPS, r.ToFPS, need)
	}
	return "it needs " + need + ", but a machine translation isn't synced: HolyArrs would then keep it for good instead of one a person made. To keep it anyway, re-time it with HolyArrs's Sync fix"
}

// misfit reports a subtitle the integrity check flagged, and turns it down
// when turn_down_misfits is on, it doesn't match the speech or ends early,
// and HolyArrs fetched it from a site on its own. Too sparse alone is only
// reported: a forced subtitle HolyArrs didn't mark as forced reads the
// same. So is one that may run at an odd speed. The result is errRule, as the
// subtitle is left as it is here, unless HolyArrs failed just then: the check
// is tried again.
func (k *checker) misfit(ctx context.Context, c Candidate, loc Located, sum [32]byte, ig integrity) error {
	out := outcomeOf(ctx)
	out.Misfit = true
	why := ig.String()
	switch {
	case !k.turnDown:
	case !ig.has(integNoMatch) && !ig.has(integEndsEarly):
		why += " (only reported: a subtitle that is only too sparse is never turned down)"
	case out.maybeSpeed != "": // few segments match, but those lie on one speed
		why += " (only reported: it may run at another speed than the video)"
	case !c.Fetched:
		why += " (only reported: only a subtitle HolyArrs fetched from a site on its own, made by a person, is turned down)"
	case c.Late:
		why += " (only reported: this check had to wait for room in the queue)"
	default:
		others, err := k.unchanged(ctx, c, loc, sum)
		if err != nil {
			out.Misfit = false // what was checked is gone: nothing to report of it
			return err
		}
		if len(others) > 0 {
			why += " (only reported: another video has the same subtitle file, and it may fit that one)"
			break
		}
		if out.kept {
			return errHearAnew
		}
		if k.checkOnly {
			out.WouldTurnDown = true
			why += " (check only: would turn it down)"
			break
		}
		err = k.ha.patient().TurnDown(ctx, c.SubtitleID, "HolySubtitles: "+why)
		if holyArrsFailing(err) {
			return fmt.Errorf("%s (turning it down failed: %w)", why, err)
		}
		if err != nil {
			why += fmt.Sprintf(" (turning it down failed: %v)", err)
			break
		}
		out.TurnedDown = true
		why += "; turned down, so HolyArrs looks for another"
	}
	return fmt.Errorf("%w: %s", errRule, why) // runJob logs it
}

// diskError says whether err is the disk failing for now (a NAS that went
// away, a full disk), not a file that is gone, forbidden or damaged.
func diskError(err error) bool {
	var pe *fs.PathError
	return errors.As(err, &pe) && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrPermission)
}

// errCutOff is a check that could not finish because windows were lost to
// the connection to Whisper: it is tried again later, not left alone.
var errCutOff = errors.New("cut off")

// lostWindows counts the windows lost to the connection to Whisper (dropped,
// away, busy, wanting a key or refused by the proxy) or to the server failing
// on them twice, those without word timings (loseWordless), and those the
// disk failed on, with the first such error.
func lostWindows(wins []WindowText) (n int, first error) {
	for _, w := range wins {
		e := w.Err
		if errors.Is(e, errASRLost) || errors.Is(e, errASRDown) || errors.Is(e, errASRTimeout) || errors.Is(e, errASRForbidden) || errors.Is(e, errASRKey) || errors.Is(e, errASRFailed) || errors.Is(e, errNoWords) || diskError(e) {
			if n == 0 {
				first = e
			}
			n++
		}
	}
	return n, first
}

// errNoAudio is a window where the track has no audio, such as after its end.
// Nothing is said there, so it leaves no line unheard.
var errNoAudio = errors.New("no audio")

// unheardWindows counts the windows without an answer, whatever the reason,
// with the first error. lostWindows are the ones another try may still hear;
// a damaged part of the file or an upload the server refuses leaves its lines
// just as unheard, and it is not known what those lines are.
func unheardWindows(wins []WindowText) (n int, first error) {
	for _, w := range wins {
		if w.Err != nil && !errors.Is(w.Err, errNoAudio) {
			if n == 0 {
				first = w.Err
			}
			n++
		}
	}
	return n, first
}

// windowDur is how long a window of track t is: media.WindowMs, or less
// when the track's bitrate would fill an upload sooner.
func windowDur(t media.Track) (int64, error) {
	durMs := int64(media.WindowMs)
	if t.BPS > 0 {
		durMs = min(durMs, uploadCapBytes*8*1000/t.BPS)
	}
	if durMs < minWindowMs {
		return 0, fmt.Errorf("%w: the %s audio track runs at %d kb/s, so a %d MiB upload holds under %d s",
			errRule, t.CodecID, t.BPS/1000, uploadCapBytes>>20, minWindowMs/1000)
	}
	return durMs, nil
}

// listen sends the windows of track t to Whisper and returns what it heard
// in each. A window too short, empty or failed counts as failed; an upload
// that got no answer in time ends the check, since the server may be stuck.
func (k *checker) listen(ctx context.Context, who string, v video, t media.Track, lang, sub string, durMs int64) ([]WindowText, error) {
	starts := media.WindowStarts(v.Duration())
	if len(starts) == 0 {
		return nil, fmt.Errorf("%w: the video's duration is unknown", errRule)
	}
	order := make([]int, len(starts))
	for i := range order {
		order[i] = i
	}
	if lang == "" { // every third one first, so agreedLang goes by the whole film
		slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(a%3, b%3) })
	}
	wins := make([]WindowText, len(starts))
	for _, i := range order {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if l := agreedLang(wins); lang == "" && !takenFor(l, sub) {
			lang = l
		}
		w := k.window(ctx, fmt.Sprintf("%s, window %d of %d", who, i+1, len(starts)), v, t, starts[i], durMs, lang)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if errors.Is(w.Err, errASRTimeout) {
			return nil, w.Err
		}
		if errors.Is(w.Err, errASRKey) {
			return nil, fmt.Errorf("%w: %w", errCutOff, w.Err) // every other window would get it too
		}
		wins[i] = w
	}
	return wins, nil
}

// closeLanguages says whether a and b are languages Whisper takes for each
// other, so hearing one of them is no proof that it isn't the other.
func closeLanguages(a, b string) bool {
	a, b = media.BaseLanguage(a), media.BaseLanguage(b)
	return slices.ContainsFunc([][]string{{"hr", "bs", "sr"}, {"no", "nn"}, {"ms", "id"}, {"hi", "ur"}}, func(l []string) bool {
		return slices.Contains(l, a) && slices.Contains(l, b)
	})
}

// takenFor says whether a subtitle in sub may be of audio Whisper names lang: a
// close language, but not the same. Told lang, it names that for every piece,
// and the subtitle's words are never compared.
func takenFor(lang, sub string) bool {
	return media.BaseLanguage(lang) != media.BaseLanguage(sub) && closeLanguages(lang, sub)
}

// agreedLang is what a track without a language tag speaks, once that is
// plain: fitMinLangWindows of wins with speech were surely in it, and none named
// another, sure or not. A server that isn't told looks for the language of every
// window, which can take longer than writing it down. "" leaves it to the
// server for the whole check, as in a film in two languages.
func agreedLang(wins []WindowText) string {
	lang, n := "", 0
	for _, w := range wins {
		if w.Err != nil || silent(w) || w.Tr.Language == "" {
			continue
		}
		l := media.BaseLanguage(w.Tr.Language)
		if l == "" || lang != "" && l != lang {
			return ""
		}
		if lang = l; w.Tr.Probability >= fitLangProbMin {
			n++
		}
	}
	if n < fitMinLangWindows {
		return ""
	}
	return lang
}

// askOpen hears window w again without telling the server a language: told
// one, it answers in that one whatever is said. A close one counts as the one
// it was told, and as surely from half sure on: between such languages Whisper
// splits its certainty. Not for Nynorsk, which it often calls music. A lost
// answer ends the check for now, as for any window. A refused one (Err) says
// nothing about what is spoken there.
func (k *checker) askOpen(ctx context.Context, who string, v video, t media.Track, w WindowText, durMs int64) (WindowText, error) {
	who = fmt.Sprintf("%s, window at %s again without its language", who, srtStamp(w.BaseMs))
	open := k.window(ctx, who, v, t, w.BaseMs, durMs, "")
	if err := ctx.Err(); err != nil {
		return open, err
	}
	if errors.Is(open.Err, errASRTimeout) {
		return open, open.Err
	}
	// A server that fails on this piece has heard it once already.
	if n, first := lostWindows([]WindowText{open}); n > 0 && !errors.Is(open.Err, errASRFailed) {
		return open, fmt.Errorf("%w: a window heard again was lost (%v)", errCutOff, first)
	}
	if open.Err != nil {
		k.logf("%s: not heard: %v", who, open.Err)
	} else {
		k.logf("%s: heard %s %.2f", who, cmp.Or(open.Tr.Language, "no language"), open.Tr.Probability)
	}
	if open.Err == nil && closeLanguages(open.Tr.Language, w.Tr.Language) {
		music := media.BaseLanguage(open.Tr.Language) == "nn"
		open.Tr.Language = w.Tr.Language
		if open.Tr.Probability >= 0.5 && !music {
			open.Tr.Probability = max(open.Tr.Probability, w.Tr.Probability)
		}
	}
	return open, nil
}

// window cuts one window to a file in the data folder, uploads it and
// removes the file, or has the server read it by path (byPath). who names it
// in the log when it waits for the slot.
func (k *checker) window(ctx context.Context, who string, v video, t media.Track, startMs, durMs int64, lang string) WindowText {
	if p := byPath(ctx, who, k.asr, v, t, startMs, durMs); p != nil {
		var w WindowText
		if !p.refused(p.ask(func() error {
			w = k.sendWindow(ctx, who, p.start, func(ctx context.Context) (Transcript, error) { return p.transcribe(ctx, lang, true) })
			return w.Err
		})) {
			if durMs < media.WindowMs {
				w.cutMs = durMs // a large track is sent in shorter windows
			}
			return w
		}
	}
	f, err := newWindowFile(k.dataDir)
	if err != nil {
		return WindowText{BaseMs: startMs, Err: err}
	}
	defer os.Remove(f.Name())
	win, err := v.Extract(t, startMs, durMs, uploadCapBytes, f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
		return WindowText{BaseMs: startMs, Err: err}
	case win.BrokenTo > 0 && win.DurationMs() < minWindowMs:
		return WindowText{BaseMs: win.BaseMs, Err: fmt.Errorf("%w: the video is damaged at %s", media.ErrCorrupt, srtStamp(win.EndMs))}
	case win.Blocks == 0:
		return WindowText{BaseMs: startMs, Err: fmt.Errorf("%w at %d ms", errNoAudio, startMs)}
	case win.Capped && win.DurationMs() < minWindowMs:
		return WindowText{BaseMs: win.BaseMs, Err: fmt.Errorf("only %d ms fit in %d MiB", win.DurationMs(), uploadCapBytes>>20)}
	}
	w := k.sendWindow(ctx, who, win.BaseMs, func(ctx context.Context) (Transcript, error) { return k.asr.Transcribe(ctx, f.Name(), lang) })
	// Heard only in part: too large for one upload, or damaged in it or at
	// its start.
	if win.Capped || win.BrokenTo > 0 || win.BaseMs-startMs > 1000 {
		w.cutMs = win.DurationMs()
	} else if durMs < media.WindowMs {
		w.cutMs = durMs // a large track is sent in shorter windows
	}
	return w
}

// sendWindow asks for one window when its turn comes. Its answer counts from baseMs.
func (k *checker) sendWindow(ctx context.Context, who string, baseMs int64, ask func(context.Context) (Transcript, error)) WindowText {
	var tr Transcript
	var waitFrom time.Time
	err := k.queue.send(ctx, prioSync, func(holder asrPrio, ahead int) {
		waitFrom = time.Now()
		goes := fmt.Sprintf("%d uploads go", ahead)
		if ahead == 1 {
			goes = "1 upload goes"
		}
		k.logf("%s: waiting for the Whisper slot, held by %s (%s first)", who, holder, goes)
	}, nil, func() error {
		if !waitFrom.IsZero() {
			k.logf("%s: got the Whisper slot after %s", who, time.Since(waitFrom).Round(100*time.Millisecond))
			waitFrom = time.Time{}
		}
		var err error
		tr, err = ask(withUploadName(ctx, who))
		return err
	})
	switch {
	case errors.Is(err, errASRTimeout):
		k.logf("Whisper gave no answer in time; no uploads for %s: %v", k.queue.timedOut(), err)
	case err == nil:
		k.queue.answered()
	}
	if lead, ok := wordLeadFrom(ctx); ok && err == nil {
		tr = moveWords(tr, lead)
	}
	return WindowText{BaseMs: baseMs, Tr: latinHeard(tr), Err: err}
}

// unchanged checks, just before the sync, that the subtitle is still the one
// that was fitted: the same present row, never synced, and the same bytes. So
// is the video, or another file took its place, such as a better copy, and what
// was heard isn't of that one: the check is tried again.
// others are the title's other videos that have the file too.
func (k *checker) unchanged(ctx context.Context, c Candidate, loc Located, sum [32]byte) (others []FileView, err error) {
	files, err := k.ha.patient().TitleSubtitles(ctx, c.TitleID)
	if err != nil {
		return nil, err
	}
	var row *SubRow
	for _, f := range files {
		for i, r := range f.Subtitles {
			if r.ID == c.SubtitleID && f.FileID == c.FileID {
				row = &f.Subtitles[i]
			}
		}
	}
	switch {
	case row == nil:
		return nil, fmt.Errorf("%w: the subtitle is gone from HolyArrs since it was read", errRule)
	case row.State != "present" || row.RelativePath == nil:
		return nil, fmt.Errorf("%w: the subtitle changed in HolyArrs since it was read (now %s)", errRule, row.State)
	case *row.RelativePath != c.SubRel: // renamed with its video, so it is to be checked there
		return nil, fmt.Errorf("%w: the subtitle changed in HolyArrs since it was read (now %s)", errCutOff, row.State)
	case len(row.Sync) > 0 && !c.Again:
		return nil, fmt.Errorf("%w: its timing was changed since it was read", errRule)
	}
	_, now, err := readSub(loc.Sub)
	if err != nil {
		return nil, err
	}
	if now != sum {
		return nil, fmt.Errorf("%w: the file changed since it was read", errRule)
	}
	if loc.video != "" && loc.video != videoState(loc.Video) {
		return nil, fmt.Errorf("%w: the video changed while it was heard, or is gone", errCutOff)
	}
	return sharing(k.folders, loc.Folder, files, *row), nil
}

// sameCutMs is how far apart the lengths of two copies of one cut may be.
const sameCutMs = 1000

// otherCut says why a fix for the video in loc may not fit one of others, which
// have the same subtitle file, or "" when all of them are as long as it.
// HolyArrs doesn't say how long a video is, so each one's header is read.
func (k *checker) otherCut(loc Located, others []FileView) (string, error) {
	own, err := k.length(loc.Video)
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%w: the video is gone, though HolyArrs still lists it there, as while it moves the title", errCutOff)
	}
	if err != nil {
		return "", err
	}
	for _, f := range others {
		var ms int64
		p, _, err := resolveVideo(k.folders, loc.Folder, f.RelativePath)
		if err == nil {
			ms, err = k.length(p)
		}
		switch {
		case errors.Is(err, errFolderAway):
			return "", fmt.Errorf("%w: %v", errCutOff, err)
		case diskError(err):
			return "", err // for now: tried again
		}
		switch name := path.Base(f.RelativePath); {
		case own == 0 || ms == 0:
			return name + " has the same subtitle file, and whether both videos are as long can't be told", nil
		case abs64(ms-own) > sameCutMs:
			return fmt.Sprintf("%s has the same subtitle file and is %s long, this video %s", name, clockWord(ms), clockWord(own)), nil
		}
	}
	return "", nil
}

// length is how long a video says it is, in ms, and 0 when it doesn't. Of an
// MP4 that is all that is read today.
func (k *checker) length(p string) (int64, error) {
	if ext := strings.ToLower(filepath.Ext(p)); ext == ".mp4" || ext == ".m4v" {
		f, err := os.Open(p)
		if err != nil {
			return 0, err
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			return 0, err
		}
		return media.MP4Length(f, fi.Size())
	}
	v, closer, err := k.open(p)
	if err != nil {
		return 0, err
	}
	defer closer.Close()
	return v.Duration(), nil
}
