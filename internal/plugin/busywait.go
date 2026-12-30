package plugin

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
)

// HolyArrs's proxy ends a plugin's connection 10 minutes after it began,
// answered or not, so an upload gets a little less (asrUploadTimeout). When that
// runs out, the plugin asks the server's GET /status (Whisper Pro ASR) why. A
// server busy with another client's long job (a whole film from Bazarr), or one
// that still has this upload queued behind another client's task, isn't stuck:
// the plugin hangs up and sends the upload again at once, with none of the
// 5/10/20 minute pauses a timeout brings. It has to stand in the server's queue
// when that job ends, since a client with a list sends its next film seconds
// later. An idle server, one that twice had only this upload, or one with no
// /status, times out.
const (
	busyWaitMax = 75 * time.Minute // the most one upload waits, every try together
	longJobSec  = 600              // another task this long (s of audio) is a long job
	// statusTimeout and the time limit of an upload stay under the proxy's
	// 10 minutes together.
	statusTimeout = 15 * time.Second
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

// readStatusKey reads the value of want in a /status answer into v, such as
// its "tasks" list, stopping right after it. ok is false for anything that
// isn't a JSON object with such a value.
func readStatusKey(r io.Reader, want string, v any) (ok bool) {
	dec := json.NewDecoder(r)
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return false
		}
		if key, _ := t.(string); key == want {
			return dec.Decode(v) == nil
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return false
		}
	}
	return false
}

// busyWith says whether tasks show the server busy with someone else's
// work while this upload (its file name, ours) waits, and names that work
// by file name and length only. It is busy when this upload is listed as
// queued behind another task, or when another client's task of at least
// longJobSec of audio is running (with this upload running beside it, or
// not listed yet). A task that long is never ours: a window asked for by path
// has its film's name, and so has another client's job on that film.
func busyWith(tasks []statusTask, ours string) (bool, string) {
	var mine, longest, longestActive *statusTask
	for i := range tasks {
		t := &tasks[i]
		if t.Status != "active" && t.Status != "queued" {
			continue
		}
		if t.Filename == ours && t.VideoDuration < longJobSec {
			mine = t
			continue
		}
		if longest == nil || t.VideoDuration > longest.VideoDuration {
			longest = t
		}
		if t.Status == "active" && (longestActive == nil || t.VideoDuration > longestActive.VideoDuration) {
			longestActive = t
		}
	}
	switch {
	case longest == nil:
		return false, "" // idle, or working only on this upload
	case mine != nil && mine.Status == "queued":
		return true, taskWhy(longest) // waits behind another client's task
	case longestActive != nil && longestActive.VideoDuration >= longJobSec:
		return true, taskWhy(longestActive) // another client's long job runs
	}
	return false, ""
}

// taskWhy names a task for the log: its file name, with anything that
// isn't printable taken out and at most 120 characters, and its length.
func taskWhy(t *statusTask) string {
	name := strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, t.Filename)
	if r := []rune(name); len(r) > 120 {
		name = string(r[:120]) + "…"
	}
	return fmt.Sprintf("%s, %s of audio", name, (time.Duration(t.VideoDuration) * time.Second).Round(time.Second))
}

type busyStartKey struct{}

// withBusyStart marks when an upload's first try began, unless a caller
// already did, so the cap counts every try of one upload together.
func withBusyStart(ctx context.Context) context.Context {
	if _, ok := ctx.Value(busyStartKey{}).(time.Time); ok {
		return ctx
	}
	return context.WithValue(ctx, busyStartKey{}, time.Now())
}

func busyStart(ctx context.Context) time.Time {
	if t, ok := ctx.Value(busyStartKey{}).(time.Time); ok {
		return t
	}
	return time.Now()
}

// serverBusy asks /status whether the server is busy with someone else's
// work while the upload ours waits. Any failure (no /status, not 200, not
// the expected JSON) counts as not busy, so the upload times out. alone says
// that the server has ours and works on nothing else. The read gets at most
// limit.
func (w *Whisper) serverBusy(ctx context.Context, ours string, limit time.Duration) (busy bool, why string, alone bool) {
	var tasks []statusTask
	if w.getStatus(ctx, limit, "tasks", &tasks) != nil {
		return false, "", false
	}
	busy, why = busyWith(tasks, ours)
	for _, t := range tasks {
		if t.Filename == ours && t.VideoDuration < longJobSec {
			alone = alone || t.Status == "active" || t.Status == "queued"
		} else if t.Status == "active" {
			return busy, why, false
		}
	}
	return busy, why, alone
}

// errNotInStatus is a GET /status that was answered, but without the key.
var errNotInStatus error = markErr("in it")

// getStatus reads key's value in GET /status into v, within limit.
func (w *Whisper) getStatus(ctx context.Context, limit time.Duration, key string, v any) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.Base+"/status", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	c := *w.HTTP
	c.Timeout = 0 // ctx bounds it
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("it answered %d", resp.StatusCode)
	}
	if !readStatusKey(io.LimitReader(resp.Body, statusMaxBytes), key, v) {
		return fmt.Errorf("no %s %w", key, errNotInStatus)
	}
	return nil
}

// uploadEnd is how an upload's time limit ended it: expired, and then why the
// server was busy with someone else's work, or that it worked on this alone.
type uploadEnd struct {
	expired, alone atomic.Bool
	busy           atomic.Pointer[string]
}

// watchUpload is an upload's time limit. After limit it reads /status, while
// the upload is still there to be listed, and then ends the upload with
// cancel. stop ends the watch.
func (w *Whisper) watchUpload(ctx context.Context, cancel context.CancelFunc, end *uploadEnd, limit time.Duration, ours string) (stop func()) {
	t := time.AfterFunc(limit, func() {
		defer cancel()
		defer end.expired.Store(true)
		// The read of /status counts toward the cap, so a slow one can't
		// carry the upload past it.
		left := w.busyLeft(ctx)
		if left <= 0 {
			return
		}
		// The timer's own goroutine, outside the job's guard: a crash here
		// ends the upload as one whose server isn't busy.
		_ = guarded(w.logf, func() error {
			busy, why, alone := w.serverBusy(ctx, ours, min(statusTimeout, left))
			if busy {
				end.busy.Store(&why)
			}
			end.alone.Store(alone)
			return nil
		})
	})
	return func() { t.Stop() }
}

// busyLeft is what is left of the wait of ctx's upload.
func (w *Whisper) busyLeft(ctx context.Context) time.Duration {
	return cmp.Or(w.busyMax, busyWaitMax) - time.Since(busyStart(ctx))
}
