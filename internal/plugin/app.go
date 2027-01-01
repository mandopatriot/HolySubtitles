// Package plugin implements the HolySubtitles plugin for HolyArrs (the
// command in the repository root runs Main). It has two jobs, sharing the
// owner's Whisper server one upload at a time.
//
// As a subtitle site (sources.subtitles) it offers a subtitle for each
// wanted language spoken in a tagged dialogue track, and when HolyArrs picks
// one it sends that track to Whisper in chunks and answers with an SRT.
//
// As a sync tool, when HolyArrs saves or upgrades a subtitle, it reads short
// pieces of the video's sound, asks Whisper what is said and when, fits one
// offset and an optional frame-rate change, and calls HolyArrs's own Sync
// fix when the fit is sure.
//
// It reads events on standard input, keeps its state in HOLYARRS_PLUGIN_DATA
// and stops cleanly on SIGTERM or when standard input ends.
package plugin

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"runtime/debug"
	"sync"
	"syscall"
	"time"
)

// checkFunc checks one located subtitle against the audio and syncs it when
// sure. It is filled in by the audio steps; tests replace it.
type checkFunc func(ctx context.Context, c Candidate, loc Located) error

// memoryTargetMiB is the Go runtime's memory target, below HolyArrs's usual
// cap of 512 MiB for a plugin, so garbage is collected well before the cap.
const memoryTargetMiB = 256

// app holds the running plugin.
type app struct {
	dataDir string
	set     Settings
	ha      *HolyArrs
	folders []Folder
	check   checkFunc
	checker *checker // check is its method
	out     io.Writer
	// jobTimeout is the per-job time limit (job_timeout_minutes).
	jobTimeout time.Duration

	// retryWaits is the wait before each retry of a sync stopped by the
	// time limit or a Whisper timeout.
	retryWaits []time.Duration

	mu sync.Mutex
	st State
	// written wakes noteWritten when sync is off and writing on, for an
	// event added to st.Written; nil otherwise.
	written chan struct{}
	// labels names titles and episodes for the pages (titlelabel.go).
	labels *labeler
	// refreshMu runs one refresh-list action at a time, so its limits hold.
	refreshMu sync.Mutex
	// refreshLeft are the reports, by key and with their time, whose subtitle a
	// press left as it was. refreshMu guards it.
	refreshLeft map[string]int64

	inFlight map[Job]bool
	wake     chan struct{}
	// clock is the time Check this title's subtitles limits go by.
	clock func() time.Time

	// site is the subtitle site, nil when transcribe is off or there is no
	// Whisper address.
	site *siteServer
	// detect checks untagged tracks' languages for the site; nil with it.
	detect *langDetector

	// queue is the one Whisper upload queue; status keeps what the status
	// page shows of recent work, and pages serves that page.
	queue  *asrQueue
	status *statusLog
	// library is nil without library_paths.
	library *pathLibrary
	pages   *pageServer
	// reports keeps each check's report (reports/ in the data folder).
	reports *reportStore
	// scrub takes secrets, addresses and folder paths out of a note.
	scrub func(string) string
}

func newApp(dataDir string, set Settings, ha *HolyArrs, folders []Folder, out io.Writer) (*app, error) {
	st, err := loadState(dataDir)
	damaged := errors.Is(err, errBadState)
	if damaged {
		// Stopping here would stop every start until someone deletes it.
		if rerr := os.Rename(filepath.Join(dataDir, stateFile), filepath.Join(dataDir, stateFile+".bad")); rerr != nil {
			return nil, errors.Join(err, rerr)
		}
		fmt.Fprintf(out, "%v; kept as %s.bad, and the plugin starts with an empty queue\n", err, stateFile)
	} else if err != nil {
		return nil, err
	}
	a := &app{dataDir: dataDir, set: set, ha: ha, folders: folders, out: out,
		st: st, inFlight: map[Job]bool{}, wake: make(chan struct{}, 1), retryWaits: retryWaits, clock: time.Now,
		jobTimeout: time.Duration(set.JobTimeoutMinutes) * time.Minute}
	a.st.running = a.inFlight
	// One queue for every upload: sync and transcription never reach the
	// server at once.
	q := newASRQueue()
	a.queue = q
	var roots []string
	for _, f := range folders {
		roots = append(roots, f.Path)
	}
	a.scrub = newScrubber([]string{ha.Token, set.APIKey}, []string{set.ASRURL, ha.Base}, append(roots, dataDir))
	a.status = newStatusLog(dataDir, a.scrub, a.logf)
	a.reports = newReportStore(dataDir, a.logf)
	if damaged {
		a.st.Gens = a.reports.gens()
		a.saveLocked() // the next start finds no state.json to miss them in
	}
	a.pages = newPageServer(ha, a.statusData, a.logf)
	a.pages.check = a.menuCheck
	a.pages.checkList, a.pages.checkOne = a.menuList, a.menuCheckOne
	a.pages.reports = a.reports
	a.labels = newLabeler(ha, time.Now, a.logf)
	a.labels.folders = folders
	a.pages.label = a.labels.label
	a.pages.refresh = a.refresh
	a.checker = &checker{ha: ha, queue: q, dataDir: dataDir, checkOnly: set.CheckOnly, turnDown: set.TurnDown, logf: a.logf, open: openVideo, folders: folders, heard: heardVideos{dataDir, set.ASRURL}}
	k := a.checker
	k.heard.prune()
	if set.ASRURL != "" {
		w := newWhisper(set.ASRURL).withKey(set.APIKey)
		w.Logf = a.logf
		if len(set.LibraryPaths) > 0 {
			a.library = newLibrary(set.LibraryPaths, folders, a.logf)
			w.library = a.library
		}
		k.asr = w
		q.watchDown(w.probe, a.logf)
		if set.Transcribe {
			a.detect = newLangDetector(dataDir, w, q, openVideo, a.logf)
			s := &searcher{set: set, folders: folders, tracks: newTrackCache(openVideo), wait: searchWait, logf: a.logf, detect: a.detect, gen: a.gen, wrote: a.reports.wrote, centre: w.centreAlone}
			mk := &maker{dataDir: dataDir, folders: folders, open: openVideo, asr: w, server: set.ASRURL, queue: q, cache: newMadeCache(dataDir), logf: a.logf, detect: a.detect, reports: a.reports}
			a.site = newSiteServer(ha, s, mk, a.logf, a.jobTimeout)
			a.site.done = func(e makeEntry) { a.status.addMake(e) }
		}
	}
	if a.site != nil && !set.Sync || len(a.st.Written) > 0 {
		// No sync worker runs, but a written subtitle HolyArrs saved still
		// needs its ids in its report (noteWritten). Ones waiting from
		// before are noted whatever the settings are now.
		a.written = make(chan struct{}, 1)
	}
	k.synced = a.recordSync
	a.check = k.check // with no address no worker runs, so it is never called
	return a, nil
}

func (a *app) logf(format string, args ...any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	fmt.Fprintf(a.out, format+"\n", args...)
}

// saveLocked writes the state; a.mu must be held.
func (a *app) saveLocked() {
	if err := a.st.save(a.dataDir); err != nil {
		fmt.Fprintf(a.out, "could not save state: %v\n", err)
	}
}

func (a *app) poke() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// queueCheckTitles queues the check_titles list once per saved value.
func (a *app) queueCheckTitles() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.set.CheckTitlesRaw == "" && a.st.CheckTitlesDone != "" {
		a.st.CheckTitlesDone = "" // cleared: the same list typed in again is a new one
		a.saveLocked()
	}
	if a.set.CheckTitlesRaw != "" && a.set.CheckTitlesRaw != a.st.CheckTitlesDone {
		if !a.set.Sync {
			fmt.Fprintln(a.out, "check_titles: sync is off; nothing queued")
			return
		}
		a.st.CheckTitlesDone, a.st.CheckTitlesLeft = a.set.CheckTitlesRaw, len(a.set.CheckTitles)
		fmt.Fprintf(a.out, "check_titles: queued %d titles\n", len(a.set.CheckTitles))
		a.saveLocked()
	}
	a.queueTitlesLeftLocked()
}

// queueTitlesLeftLocked queues what is left of the check_titles list while
// the queue is under recheckBatch; finish calls it again as jobs end. a.mu
// must be held.
func (a *app) queueTitlesLeftLocked() {
	left := min(a.st.CheckTitlesLeft, len(a.set.CheckTitles))
	if left == 0 || !a.set.Sync {
		return
	}
	for ; left > 0 && len(a.st.Pending) < recheckBatch; left-- {
		a.st.push(Job{TitleID: a.set.CheckTitles[len(a.set.CheckTitles)-left], Manual: true})
	}
	a.st.CheckTitlesLeft = left
	a.saveLocked()
}

// recordSync remembers a subtitle row this plugin's sync created.
func (a *app) recordSync(r SyncedRow) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.st.recordSync(r)
	a.saveLocked()
}

// ours is the set of subtitle ids in files that this plugin synced, now.
func (a *app) ours(files []FileView) map[int64]bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.st.ours(files)
}

// queueRechecks queues a re-check of every subtitle this plugin synced, once
// each time recheck_synced is switched on.
func (a *app) queueRechecks() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.queueRechecksLocked()
}

// queueRechecksLocked starts the re-checks when recheck_synced was switched
// on, and queues the next batch of them while the queue is under
// recheckBatch; finish calls it again as jobs end. a.mu must be held.
func (a *app) queueRechecksLocked() {
	switch {
	case !a.set.RecheckSynced:
		if a.st.RecheckQueued || a.st.RecheckNext != 0 || a.st.RecheckEnd != 0 {
			a.st.RecheckQueued, a.st.RecheckNext, a.st.RecheckEnd = false, 0, 0
			a.saveLocked()
		}
		return
	case !a.set.Sync:
		if !a.st.RecheckQueued {
			fmt.Fprintln(a.out, "recheck_synced: sync is off; nothing queued")
		}
		return
	case !a.st.RecheckQueued:
		a.st.RecheckQueued, a.st.RecheckNext, a.st.RecheckEnd = true, 0, len(a.st.Synced)
	}
	if a.st.RecheckNext >= a.st.RecheckEnd {
		return
	}
	// A title already waiting for a check_titles run checks these rows too.
	whole := map[int64]bool{}
	for _, j := range a.st.Pending {
		if j.wholeTitle() {
			whole[j.TitleID] = true
		}
	}
	n := 0
	for ; a.st.RecheckNext < a.st.RecheckEnd && len(a.st.Pending) < recheckBatch; a.st.RecheckNext++ {
		r := a.st.Synced[a.st.RecheckNext]
		if whole[r.TitleID] {
			continue
		}
		a.st.push(Job{TitleID: r.TitleID, FileID: r.FileID, Path: r.Path, SubtitleID: r.SubtitleID, Manual: true, Again: true})
		n++
	}
	if left := a.st.RecheckEnd - a.st.RecheckNext; left > 0 {
		fmt.Fprintf(a.out, "recheck_synced: queued %d subtitles this plugin synced, %d more as the queue empties\n", n, left)
	} else {
		fmt.Fprintf(a.out, "recheck_synced: queued %d subtitles this plugin synced\n", n)
	}
	a.saveLocked()
}

// handleLine reads one event line and queues its job.
func (a *app) handleLine(raw []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	before := a.st.Highest
	j, err := a.st.readEvent(raw)
	took := j != nil // one that came late leaves Highest as it was
	if j != nil && !a.set.Sync {
		fmt.Fprintf(a.out, "sync is off; %s not checked\n", j)
		if a.site != nil && j.FileID > 0 {
			if d := a.st.addWritten(*j); d != nil { // the next save of that subtitle brings it again
				fmt.Fprintf(a.out, "written-subtitle queue full: %s's report keeps no ids until its next save\n", d)
			}
			select {
			case a.written <- struct{}{}:
			default:
			}
		}
		j = nil
	}
	switch {
	case j != nil:
		if d := a.st.push(*j); d != nil {
			fmt.Fprintf(a.out, "queue full: dropped %s\n", d)
		}
		fmt.Fprintf(a.out, "queued %s\n", j)
	case errors.Is(err, errSkip):
		fmt.Fprintln(a.out, err)
	case err != nil:
		fmt.Fprintf(a.out, "%v\n", err)
	}
	if took || a.st.Highest != before {
		a.saveLocked()
	}
	if j != nil {
		a.poke()
	}
}

// A sync that was cut off (stoppedByLimit), or whose Library folder was away
// or title being moved (errFolderAway, errMoving), is tried again by itself, at most maxRetries times, after
// each wait in retryWaits.
const maxRetries = 2

var retryWaits = []time.Duration{30 * time.Minute, 2 * time.Hour}

// waitingLocked is how many jobs wait or run, also those put off.
func (a *app) waitingLocked() int { return len(a.st.Pending) + len(a.st.Left) + len(a.st.Later) }

// next takes the oldest pending job that is due and not already running, one
// that was put off only when there is no other. When there is none, wait is how
// long until the next one is due (0: none is).
func (a *app) next() (j Job, ok bool, wait time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now().UnixMilli()
	var late *Job
	for _, j := range a.st.Pending {
		if a.inFlight[j] || a.fileRunning(j) {
			continue
		}
		// Longer than any retry waits: the clock was put back.
		if d := j.NotBefore - now; d > 0 && d <= retryWaits[maxRetries-1].Milliseconds() {
			if wait == 0 || time.Duration(d)*time.Millisecond < wait {
				wait = time.Duration(d) * time.Millisecond
			}
			continue
		}
		if j.Late {
			if late == nil {
				late = &j
			}
			continue
		}
		a.inFlight[j] = true
		return j, true, 0
	}
	if late != nil {
		a.inFlight[*late] = true
		return *late, true, 0
	}
	return Job{}, false, wait
}

// fileRunning says whether another job for j's subtitle file, or for its whole
// title, is running: two at once could both sync it, also when they are for two
// videos that share it. a.mu must be held.
func (a *app) fileRunning(j Job) bool {
	for k := range a.inFlight {
		if k.sameFile(j) {
			return true
		}
	}
	return false
}

// sameFile says whether k and j may be for the same subtitle file.
func (k Job) sameFile(j Job) bool {
	return k.TitleID == j.TitleID && (k.wholeTitle() || j.wholeTitle() || k.Path == j.Path)
}

// finish removes a job that ran to its end and queues its retries, in one
// save, so nothing is lost or run twice. A job cut off by a stop stays queued
// for the next start, and its retries are not queued.
func (a *app) finish(j Job, stopped bool, retries []Job) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.inFlight, j)
	if stopped {
		return
	}
	a.st.done(j)
	a.queueLeftLocked()
	a.queueTitlesLeftLocked()
	a.queueRechecksLocked()
	a.queueLaterLocked()
	for _, r := range retries {
		last := a.lastTry(r)
		r.Tries++
		if last {
			fmt.Fprintf(a.out, "%s: not tried again, after %d retries\n", r, maxRetries)
			continue
		}
		wait := a.retryWaits[r.Tries-1]
		r.NotBefore = time.Now().Add(wait).UnixMilli()
		if r.Manual && len(a.st.Pending) >= recheckBatch {
			a.st.Left = append(a.st.Left, r)
		} else if d := a.st.push(r); d != nil {
			fmt.Fprintf(a.out, "queue full: dropped %s\n", d)
		}
		fmt.Fprintf(a.out, "%s: tried again in %s\n", r, wait)
	}
	a.saveLocked()
}

// queueLeftLocked queues what is in Left while the queue is under
// recheckBatch. a.mu must be held; the caller saves.
func (a *app) queueLeftLocked() {
	for len(a.st.Left) > 0 && len(a.st.Pending) < recheckBatch {
		a.st.push(a.st.Left[0])
		a.st.Left = a.st.Left[1:]
	}
}

// queueLaterLocked queues what a full queue put off, last of all and only
// while the queue is under recheckBatch. a.mu must be held; the caller saves.
func (a *app) queueLaterLocked() {
	for len(a.st.Later) > 0 && len(a.st.Pending) < recheckBatch {
		a.st.push(a.st.Later[0]) // takes it out of Later
	}
}

// lastTry says whether j is not tried again when it is cut off.
func (a *app) lastTry(j Job) bool { return j.Tries >= min(maxRetries, len(a.retryWaits)) }

// giveUp is note, saying so when job j was cut off and isn't tried again.
func (a *app) giveUp(j Job, note string) string {
	if a.lastTry(j) {
		return fmt.Sprintf("not tried again, after %d retries: %s", maxRetries, note)
	}
	return note
}

// addUnchecked gives job j, which ended before c was checked, a row on the
// status page, where nothing would show it otherwise.
func (a *app) addUnchecked(j Job, c Candidate, err error) {
	c.TitleID = j.TitleID
	e := syncEntryFor(c, &syncOutcome{}, err, time.Now())
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrTwoCopies) {
		e.Outcome = "left alone"
	}
	if errors.Is(err, ErrTwoCopies) {
		a.reports.remove(c.SubtitleID) // it may be of the other copy
	}
	e.Note = scrubPaths(e.Note, c.SubRel, c.VideoRel)
	a.status.addSync(e)
}

// worker runs jobs until ctx ends.
//
// A stopped job stays queued for the next start, so the stop must be checked
// before taking a job: otherwise next() hands the same job back at once and
// the worker spins on it forever.
func (a *app) worker(ctx context.Context) {
	for ctx.Err() == nil {
		j, ok, wait := a.next()
		if !ok {
			var due <-chan time.Time
			var t *time.Timer
			if wait > 0 {
				t = time.NewTimer(wait)
				due = t.C
			}
			select {
			case <-ctx.Done():
			case <-a.wake:
			case <-due:
			}
			if t != nil {
				t.Stop()
			}
			continue
		}
		jctx, cancel := withJobClock(ctx, a.jobTimeout)
		var retries []Job
		if err := a.guarded(func() error { retries = a.runJob(jctx, j); return nil }); err != nil {
			a.logf("%s: %v", j, err)
			if ctx.Err() == nil { // else it stays in the queue for the next start
				a.status.addSync(syncEntry{At: time.Now().Unix(), TitleID: j.TitleID, FileID: j.FileID, File: j.Path, Outcome: "failed", Note: errCrashed.Error()})
			}
		}
		timedOut := errors.Is(jctx.Err(), context.DeadlineExceeded)
		cancel()
		if timedOut {
			a.logf("%s: stopped at the time limit of %s", j, a.jobTimeout)
		}
		a.finish(j, ctx.Err() != nil, retries)
		a.poke() // let another worker look at the queue
	}
}

// stoppedByLimit says whether err, or the job's ctx, means the job was cut
// off by the time limit, a Whisper timeout, windows lost to the connection
// (errCutOff), HolyArrs failing or a disk error, rather than checked: such a
// sync is tried again. A subtitle a rule left alone never is.
func stoppedByLimit(ctx context.Context, err error) bool {
	if errors.Is(err, errRule) || errors.Is(err, errCrashed) {
		return false
	}
	return errors.Is(err, errASRTimeout) || errors.Is(err, errCutOff) || holyArrsFailing(err) || diskError(err) || errors.Is(ctx.Err(), context.DeadlineExceeded)
}

// retryOf is the job that tries c again by itself. The tries of a whole title
// were at reading it, not at c.
func retryOf(j Job, c Candidate) Job {
	r := Job{EventID: j.EventID, TitleID: j.TitleID, Kind: j.Kind, FileID: c.FileID, Path: c.SubRel, SubtitleID: c.SubtitleID, Manual: j.Manual, Tries: j.Tries, Again: j.Again, Late: j.Late}
	if j.wholeTitle() {
		r.Tries = 0
	}
	return r
}

var errCrashed = errors.New("dropped after a crash in the plugin; the log has the cause, please report it")

// guarded runs do, and turns a crash in it into errCrashed: it costs one job,
// not the plugin. HolyArrs turns a crashed plugin off, and the job, still in
// the queue, would crash the next start as well.
func (a *app) guarded(do func() error) error { return guarded(a.logf, do) }

// guarded is app.guarded for work outside the sync queue.
func guarded(logf func(string, ...any), do func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			logf("crash: %v\n%s", p, debug.Stack())
			err = errCrashed
		}
	}()
	return do()
}

// runJob picks, locates and checks the subtitles of one job. It returns the
// jobs to try again: subtitles that were cut off or whose folder is away.
func (a *app) runJob(ctx context.Context, j Job) (retry []Job) {
	files, err := a.ha.patient().TitleSubtitles(ctx, j.TitleID)
	if err != nil {
		a.logf("%s: %v", j, err)
		if stoppedByLimit(ctx, err) {
			retry = append(retry, j) // nothing was checked: all of it again
			if !a.lastTry(j) {
				return retry
			}
			err = errors.New(a.giveUp(j, err.Error()))
		}
		if !errors.Is(ctx.Err(), context.Canceled) {
			c := Candidate{FileID: j.FileID, SubRel: j.Path}
			if c.SubRel == "" {
				c.SubRel = fmt.Sprintf("title %d", j.TitleID)
			}
			a.addUnchecked(j, c, err)
		}
		return retry
	}
	a.reports.noteGone(j.TitleID, files)
	a.reports.noteVersions(j.TitleID, files)
	var cands []Candidate
	if j.wholeTitle() {
		// It may have taken the place of a written subtitle's own event.
		for _, f := range files {
			for _, r := range f.Subtitles {
				if r.Made != nil && *r.Made == madeTranscribed && r.State == "present" && r.RelativePath != nil {
					a.referenceWritten(files, Job{TitleID: j.TitleID, FileID: f.FileID, SubtitleID: r.ID, Path: *r.RelativePath})
				}
			}
		}
		var skipped []string
		cands, skipped = pickForTitle(files, a.set, a.ours(files))
		for _, s := range skipped {
			a.logf("%s: %s", j, s)
		}
	} else {
		a.referenceWritten(files, j)
		c, err := pickForEvent(files, j, a.set, a.ours(files))
		if err != nil {
			a.logf("%s: %v", j, err)
			if j.Manual && !j.Late {
				a.addUnchecked(j, Candidate{FileID: j.FileID, SubRel: j.Path}, err)
			}
			return
		}
		cands = []Candidate{c}
	}
	told := false       // one row is enough for a title in a folder that isn't approved
	var away []Job      // retries of subtitles in a folder that is away, or being moved
	var awayGave func() // the row for when it isn't tried again
	found := false
	for _, c := range cands {
		if ctx.Err() != nil {
			if stoppedByLimit(ctx, nil) {
				retry = append(retry, retryOf(j, c)) // never reached
			}
			continue
		}
		c.TitleID, c.Late = j.TitleID, j.Late
		loc, err := locateIn(a.folders, files, c.VideoRel, c.SubRel)
		if err != nil {
			a.logf("%s: %s: %v", j, c, err)
			switch {
			case errors.Is(err, errFolderAway), errors.Is(err, errMoving):
				if len(away) == 0 { // one row is enough for a title
					awayGave = func() { a.addUnchecked(j, c, errors.New(a.giveUp(j, err.Error()))) }
				}
				away = append(away, retryOf(j, c))
			case errors.Is(err, ErrTwoCopies) || j.Manual && !told:
				// Two copies stop every check in both folders.
				a.addUnchecked(j, c, err)
				told = true
			}
			continue
		}
		found = true
		if c.Held != "" && !heldThere(a.folders, loc.Folder, c.Held) {
			a.logf("%s: %s: %v", j, c, errUndone)
			if j.Manual {
				a.addUnchecked(j, c, errUndone)
			}
			continue
		}
		video, _ := stampOf(loc.Video) // before the check: one saved over it meanwhile is another
		out := &syncOutcome{}
		err = a.guarded(func() error { return a.check(withOutcome(ctx, out), c, loc) })
		if errors.Is(err, errCrashed) {
			out = &syncOutcome{} // half filled
		}
		// A check cut off by the plugin stopping stays queued and isn't
		// recorded, unless its sync or turn-down still went through; one
		// stopped by the time limit is, as failed.
		if !errors.Is(ctx.Err(), context.Canceled) || out.Synced || out.TurnedDown {
			e := syncEntryFor(c, out, err, time.Now())
			e.Folder = loc.Folder
			if err != nil && !out.TurnedDown && !errors.Is(err, errCrashed) && errors.Is(ctx.Err(), context.DeadlineExceeded) {
				e.Outcome, e.Note = "failed", fmt.Sprintf("stopped at the time limit of %s", a.jobTimeout)
			}
			if err != nil && stoppedByLimit(ctx, err) {
				e.Note = a.giveUp(retryOf(j, c), e.Note)
			}
			e.Note = scrubPaths(e.Note, c.SubRel, c.VideoRel)
			a.status.addSync(e)
			if rep := out.Report; rep != nil {
				rep.finish(c, e, out, clip(a.scrub(e.Note), statusNoteMax))
				rep.Video = video
				a.reports.put(rep)
			} else {
				a.reports.remove(c.SubtitleID)
			}
		}
		if err != nil {
			a.logf("%s: %s: %v", j, c, err)
			if stoppedByLimit(ctx, err) {
				retry = append(retry, retryOf(j, c))
			}
		}
	}
	if len(away) > 0 && !found {
		if a.lastTry(j) {
			awayGave()
		}
		return []Job{j} // a title stays one job in the queue
	}
	return append(retry, away...)
}

// stopRead is how long a stop goes on reading events, within the 5 seconds
// HolyArrs gives the plugin to end. It closes the stream before it sends the
// stop, so what is left there ends sooner.
const stopRead = time.Second

// run reads events from r and runs jobs until r ends or ctx is done. The
// events already sent are still read and queued then: HolyArrs counts them
// as delivered and doesn't send them again.
func (a *app) run(ctx context.Context, r io.Reader) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.queueCheckTitles()
	var pagesDone sync.WaitGroup
	pagesDone.Add(1)
	go func() { defer pagesDone.Done(); a.pages.run(ctx) }()
	defer func() { cancel(); pagesDone.Wait() }()
	a.queueRechecks()
	var wg sync.WaitGroup
	workers := a.set.Jobs
	if a.set.ASRURL == "" || !a.set.Sync {
		workers = 0 // jobs wait in the queue until the address is set
	}
	if a.site != nil {
		wg.Add(1)
		go func() { defer wg.Done(); a.site.run(ctx) }()
		wg.Add(1)
		go func() { defer wg.Done(); a.detect.run(ctx) }()
	}
	for range workers {
		wg.Add(1)
		go func() { defer wg.Done(); a.worker(ctx) }()
	}
	if a.written != nil {
		wg.Add(1)
		go func() { defer wg.Done(); a.noteWritten(ctx) }()
	}
	a.poke()

	type read struct {
		line []byte
		err  error
	}
	lines := make(chan read)
	ended := make(chan struct{})
	defer close(ended)
	go func() {
		br := bufio.NewReader(r)
		for {
			b, err := br.ReadBytes('\n')
			select {
			case lines <- read{b, err}:
			case <-ended:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	var readErr error
	stopped, over := ctx.Done(), (<-chan time.Time)(nil)
loop:
	for {
		select {
		case <-stopped:
			stopped, over = nil, time.After(stopRead)
		case <-over:
			break loop
		case rd := <-lines:
			if len(rd.line) > 0 {
				a.handleLine(rd.line)
			}
			if errors.Is(rd.err, io.EOF) {
				break loop // HolyArrs is stopping the plugin
			}
			if rd.err != nil {
				readErr = rd.err
				break loop
			}
		}
	}
	cancel()
	wg.Wait()
	a.mu.Lock()
	a.saveLocked()
	a.mu.Unlock()
	return readErr
}

// buildHash is the commit the program was built from, as Go stamps it, cut
// to 12 characters, with "-dirty" when the tree had uncommitted changes.
func buildHash(info *debug.BuildInfo) string {
	if info == nil {
		return "unknown"
	}
	rev, dirty := "", false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev == "" {
		return "unknown"
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	if dirty {
		rev += "-dirty"
	}
	return rev
}

// Main runs the plugin: it reads its settings and HolyArrs's details from
// the environment, events from standard input, and stops on SIGTERM. The
// whisper-subtitles command in the repository root calls it.
func Main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	fail := func(err error) {
		fmt.Fprintln(os.Stderr, "whisper-subtitles:", err)
		os.Exit(1)
	}
	set, warns := readSettings(os.Getenv)
	for _, w := range warns {
		fmt.Println(w)
	}
	ha, err := newHolyArrs(os.Getenv("HOLYARRS_PLUGIN_TARGET"), os.Getenv("HOLYARRS_PLUGIN_TOKEN"))
	if err != nil {
		fail(err)
	}
	folders, err := parseFolders(os.Getenv("HOLYARRS_PLUGIN_FOLDERS"))
	if err != nil {
		fail(err)
	}
	dataDir := os.Getenv("HOLYARRS_PLUGIN_DATA")
	if dataDir == "" {
		fail(errors.New("HOLYARRS_PLUGIN_DATA is empty"))
	}
	// Reading is bounded well below HolyArrs's usual cap of 512 MiB, and the
	// target only makes the collector work harder if something grows.
	debug.SetMemoryLimit(memoryTargetMiB << 20)
	cleanWindowFiles(dataDir) // windows a stop left behind
	cleanTempFiles(dataDir)   // and half-written files
	if err := newMadeCache(dataDir).prune(); err != nil {
		fmt.Println("cleaning the data folder:", err)
	}
	a, err := newApp(dataDir, set, ha, folders, os.Stdout)
	if err != nil {
		fail(err)
	}
	info, _ := debug.ReadBuildInfo()
	a.logf("whisper-subtitles started (build %s): %d folders, sync %t (%d jobs at once, check only %t, %d jobs waiting), subtitle site %t",
		buildHash(info), len(folders), set.Sync, set.Jobs, set.CheckOnly, a.waitingLocked(), a.site != nil)
	if set.ASRURL == "" {
		a.logf("set the Whisper server address before subtitles can be checked or written")
	} else if err := newWhisper(set.ASRURL).withKey(set.APIKey).Ready(ctx); err != nil {
		a.logf("%s", set.notReady(err))
	} else {
		a.logf("Whisper server %s is ready", set.ASRURL)
	}
	if err := a.run(ctx, os.Stdin); err != nil {
		fail(fmt.Errorf("reading events: %w", err))
	}
	a.logf("whisper-subtitles stopped")
}

// writtenQueue is how many saved-subtitle events wait for noteWritten.
const writtenQueue = maxPending

// writtenTries is how many failed HolyArrs reads drop a waiting event, and
// writtenWait the wait after the first, doubled after each up to
// writtenMaxWait.
const (
	writtenTries   = 8
	writtenWait    = 30 * time.Second
	writtenMaxWait = 10 * time.Minute
)

// noteWritten keeps, with sync off, what a sync job's referenceWritten
// would: the title and subtitle ids of each subtitle this plugin wrote once
// HolyArrs saved it, which name it on the status page and let the refresh
// list write it again, and its reference checks. It changes nothing in
// HolyArrs. Its events wait in st.Written, so ones still waiting at a stop
// are noted after the next start.
func (a *app) noteWritten(ctx context.Context) {
	for {
		a.mu.Lock()
		j, ok, wait := a.st.nextWritten(time.Now().UnixMilli())
		a.mu.Unlock()
		if !ok {
			var due <-chan time.Time
			var t *time.Timer
			if wait > 0 {
				t = time.NewTimer(wait)
				due = t.C
			}
			select {
			case <-ctx.Done():
			case <-a.written:
			case <-due:
			}
			if t != nil {
				t.Stop()
			}
			if ctx.Err() != nil {
				return
			}
			continue
		}
		files, err := a.ha.TitleSubtitles(ctx, j.TitleID)
		if ctx.Err() != nil {
			return // still waiting at the next start
		}
		var retry *Job
		if err != nil {
			// A 404 too: HolyArrs also answers it when its own read failed.
			what := j
			what.Tries = 0 // counted against writtenTries, not a sync's retries
			if j.Tries+1 >= writtenTries {
				a.logf("%s: reading it for its written report: %v; dropped after %d tries", what, err, writtenTries)
			} else {
				r := j
				r.Tries++
				w := min(writtenWait<<(r.Tries-1), writtenMaxWait)
				r.NotBefore = time.Now().Add(w).UnixMilli()
				retry = &r
				a.logf("%s: reading it for its written report: %v; trying again in %s", what, err, w)
			}
		} else if err := a.guarded(func() error { a.reports.noteVersions(j.TitleID, files); a.referenceWritten(files, j); return nil }); err != nil {
			a.logf("%s: %v", j, err)
		}
		a.mu.Lock()
		a.st.doneWritten(j, retry)
		a.saveLocked()
		a.mu.Unlock()
	}
}

// referenceWritten adds the reference checks to the written report of the
// subtitle a job names, when it is one this plugin wrote from the audio
// and the same video has a subtitle a person made, in any language, to
// compare with. HolyArrs saves a written subtitle after the make, and only
// its event, or a check of the whole title, names the title, so this is
// where the other subtitles can be listed.
func (a *app) referenceWritten(files []FileView, j Job) {
	if a.reports == nil {
		return
	}
	for _, f := range files {
		if f.FileID != j.FileID || f.RelativePath == "" {
			continue
		}
		named := rowOf(f, j)
		if named == nil {
			return
		}
		var written, ref *SubRow
		for i := range f.Subtitles {
			r := &f.Subtitles[i]
			if r.Place != "beside" || r.State != "present" || r.RelativePath == nil || *r.RelativePath == "" || !retimeFormats[format(*r.RelativePath)] {
				continue
			}
			switch {
			case r.ID == named.ID && !r.Forced && r.Made != nil && *r.Made == madeTranscribed:
				written = r
			case r.Made == nil && !r.Forced && ref == nil:
				ref = r
			}
		}
		if written == nil {
			return
		}
		rep, ok := a.reports.getWrite(f.FileID, written.Language)
		if !ok {
			return
		}
		// The ids the refresh list needs to write it again, saved now
		// whatever the reference checks do.
		if rep.SubtitleID != written.ID || rep.TitleID != j.TitleID {
			rep.SubtitleID, rep.TitleID, rep.SHA256 = written.ID, j.TitleID, ""
			// Its event comes as HolyArrs saves it, but may have waited for days
			// behind other checks. Then, and without one, the file may be one a
			// person repaired, so asChecked goes by its time.
			at := written.SavedAt
			if loc, err := locateIn(a.folders, files, f.RelativePath, *written.RelativePath); err == nil && j.EventID != 0 &&
				(at == nil || time.Since(*at) < time.Minute || written.asSaved(loc.Sub)) {
				if _, sum, err := readSub(loc.Sub); err == nil {
					rep.SHA256 = fmt.Sprintf("%x", sum)
				}
			}
			a.reports.putWrite(rep)
		}
		if ref == nil || rep.Ref != nil {
			return
		}
		read := func(rel string) ([]Cue, error) {
			loc, err := locateIn(a.folders, files, f.RelativePath, rel)
			if err != nil {
				return nil, err
			}
			b, _, err := readSub(loc.Sub)
			if err != nil {
				return nil, err
			}
			return readCues(b, format(rel))
		}
		w, err := read(*written.RelativePath)
		if err != nil {
			a.logf("%s: reading the written subtitle for its report: %v", j, err)
			return
		}
		r, err := read(*ref.RelativePath)
		if err != nil {
			a.logf("%s: reading the reference %s: %v", j, path.Base(*ref.RelativePath), err)
			return
		}
		rep.addReference(w, r, *ref.RelativePath, ref.Language)
		a.reports.putWrite(rep)
		a.logf("%s: written report compared with %s (%s): %d lines run together, %d windows with dropped dialogue, %d notes over speech",
			j, path.Base(*ref.RelativePath), ref.Language, rep.Ref.RunOns, len(rep.Ref.Dropouts), rep.Ref.Notes)
		return
	}
}
