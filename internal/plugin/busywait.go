package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// When an upload hasn't been answered within its time limit, the plugin
// asks the server's GET /status (Whisper Pro ASR) why. A server busy with
// another client's long job (a whole film from Bazarr), or one that still
// has this upload queued behind another client's task, isn't stuck: the
// upload keeps waiting instead of timing out, and so doesn't start the
// 5/10/20 minute pauses a timeout brings. An idle server, one working only
// on this upload, or one with no /status, times out as before.
const (
	busyWaitMax   = 75 * time.Minute // the most one upload waits, all in
	busyRecheck   = 2 * time.Minute  // how often /status is read while waiting
	busyLogEvery  = 10 * time.Minute // a "still waiting" line at most this often
	longJobSec    = 600              // another task this long (s of audio) is a long job
	statusTimeout = 20 * time.Second
	// statusMaxBytes caps what is read of /status. It is read as a stream
	// and stops right after "tasks", before the history of finished tasks
	// (with their full text) that comes later; the cap only guards a
	// server that sends something else.
	statusMaxBytes = 4 << 20
)

// statusTask is one task in /status, as far as waiting needs it.
type statusTask struct {
	Filename      string  `json:"filename"`
	Status        string  `json:"status"`
	VideoDuration float64 `json:"video_duration"` // seconds of audio
}

// readStatusTasks reads the "tasks" list of a /status answer, stopping
// right after it. ok is false for anything that isn't a JSON object with
// a "tasks" list.
func readStatusTasks(r io.Reader) (tasks []statusTask, ok bool) {
	dec := json.NewDecoder(r)
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, false
		}
		if key, _ := t.(string); key == "tasks" {
			if err := dec.Decode(&tasks); err != nil {
				return nil, false
			}
			return tasks, true
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return nil, false
		}
	}
	return nil, false
}

// busyWith says whether tasks show the server busy with someone else's
// work while this upload (its file name, ours) waits, and names that work
// by file name and length only.
func busyWith(tasks []statusTask, ours string) (bool, string) {
	var mine *statusTask
	var longest *statusTask
	others := 0
	for i := range tasks {
		t := &tasks[i]
		if t.Status != "active" && t.Status != "queued" {
			continue
		}
		if t.Filename == ours {
			mine = t
			continue
		}
		others++
		if longest == nil || t.VideoDuration > longest.VideoDuration {
			longest = t
		}
	}
	if others == 0 {
		return false, "" // idle, or working only on this upload
	}
	why := fmt.Sprintf("%s, %s of audio", longest.Filename, (time.Duration(longest.VideoDuration) * time.Second).Round(time.Second))
	switch {
	case mine == nil || mine.Status == "queued":
		return true, why // this upload waits behind another client's task
	case longest.Status == "active" && longest.VideoDuration >= longJobSec:
		return true, why // another client's long job runs alongside
	}
	return false, ""
}

// serverBusy asks /status whether the server is busy with someone else's
// work while the upload ours waits. Any failure (no /status, not 200, not
// the expected JSON) counts as not busy, so the upload times out as before.
// The read gets at most limit.
func (w *Whisper) serverBusy(ctx context.Context, ours string, limit time.Duration) (bool, string) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.Base+"/status", nil)
	if err != nil {
		return false, ""
	}
	req.Header.Set("Accept", "application/json")
	c := *w.HTTP
	c.Timeout = 0 // ctx bounds it
	resp, err := c.Do(req)
	if err != nil {
		return false, ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, ""
	}
	tasks, ok := readStatusTasks(io.LimitReader(resp.Body, statusMaxBytes))
	if !ok {
		return false, ""
	}
	return busyWith(tasks, ours)
}

// watchUpload is an upload's time limit. After limit it reads /status:
// while the server is busy with someone else's work, the upload keeps
// waiting (read again every busyRecheck) up to busyWaitMax in all;
// otherwise, or then, expired is set and cancel stops the upload. who
// names the upload in the log. stop ends the watch.
func (w *Whisper) watchUpload(ctx context.Context, cancel context.CancelFunc, expired *atomic.Bool, limit time.Duration, ours, who string) (stop func()) {
	start := time.Now()
	maxWait, every := w.busyMax, w.busyEvery
	if maxWait <= 0 {
		maxWait = busyWaitMax
	}
	if every <= 0 {
		every = busyRecheck
	}
	var mu sync.Mutex
	var t *time.Timer
	stopped := false
	var lastLog time.Time
	lastWhy := ""
	check := func() {
		// The read of /status counts toward the cap, so a slow one can't
		// carry the upload past it.
		left := maxWait - time.Since(start)
		busy, why := false, ""
		if left > 0 {
			busy, why = w.serverBusy(ctx, ours, min(statusTimeout, left))
		}
		waited := time.Since(start)
		if busy && waited+every <= maxWait && ctx.Err() == nil {
			if why != lastWhy || time.Since(lastLog) >= busyLogEvery {
				w.logf("%s: Whisper server busy with a long job (%s), waiting; this upload has waited %s, at most %s", who, why, waited.Round(time.Second), maxWait)
				lastWhy, lastLog = why, time.Now()
			}
			mu.Lock()
			if !stopped {
				t.Reset(every)
			}
			mu.Unlock()
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if !stopped {
			expired.Store(true)
			cancel()
		}
	}
	mu.Lock()
	t = time.AfterFunc(limit, check)
	mu.Unlock()
	return func() {
		mu.Lock()
		stopped = true
		t.Stop()
		mu.Unlock()
	}
}
