package plugin

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"
)

// What each failure of the Whisper server does to a sync: tried again, never
// read as a subtitle in another language, and nothing synced.
func TestWhisperFailures(t *testing.T) {
	cues := film(35, filmMs)
	for _, status := range []int{401, 403, 429, 500, 502, 503, 504, 0, -1} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				io.WriteString(w, "ready")
				return
			}
			failWith(w, r, status)
		}))
		r := newRig(t, newFakeAV(cues, 1, 2500), cues)
		w := newWhisper(srv.URL)
		w.RetryWait, w.HTTP.Timeout = time.Millisecond, 200*time.Millisecond
		r.k.asr = w
		r.k.queue.watchDown(w.Ready, r.k.logf)
		if err := r.run(); err == nil || errors.Is(err, errRule) || !stoppedByLimit(context.Background(), err) {
			t.Errorf("Whisper answers %d: %v; want it tried again", status, err)
		}
		r.noSync(t)
		srv.CloseClientConnections()
		srv.Close()
	}
}

// A video that can't be read any more after 3 windows is tried again; one
// that is gone or damaged isn't.
func TestCheckDiskErrors(t *testing.T) {
	cues := film(35, filmMs)
	for _, c := range []struct {
		err   error
		retry bool
	}{{syscall.EIO, true}, {syscall.ESTALE, true}, {fs.ErrNotExist, false}, {fs.ErrPermission, false}} {
		av := newFakeAV(cues, 1, 2500)
		r := newRig(t, av, cues)
		n := 0
		av.onRead = func() error {
			if n++; n > 3 {
				return &fs.PathError{Op: "read", Path: "/data/Film.mkv", Err: c.err}
			}
			return nil
		}
		if err := r.run(); err == nil || stoppedByLimit(context.Background(), err) != c.retry {
			t.Errorf("%v: %v; want tried again %t", c.err, err, c.retry)
		} else if !strings.Contains(err.Error(), c.err.Error()) {
			t.Errorf("the reason doesn't say %q: %v", c.err, err)
		}
		r.noSync(t)
	}
}
