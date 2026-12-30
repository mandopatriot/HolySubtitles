package plugin

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Two saves of one subtitle at once end in one sync, with HolyArrs up or
// away at first, whatever the number of workers.
func TestTwoEventsOneSync(t *testing.T) {
	for _, away := range []bool{false, true} {
		var syncs, reads atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/sync"):
				syncs.Add(1)
				io.WriteString(w, `{"id":9002}`)
			case !strings.HasSuffix(r.URL.Path, "/titles/42/subtitles"):
				http.Error(w, "{}", http.StatusNotFound)
			case reads.Add(1) <= 2 && away:
				http.Error(w, "{}", http.StatusServiceUnavailable)
			case syncs.Load() > 0: // HolyArrs marks the row it synced
				io.WriteString(w, strings.Replace(titleJSON, `"sync":{}`, `"sync":{"offset_ms":500}`, 1))
			default:
				io.WriteString(w, titleJSON)
			}
		}))
		ha, _ := newHolyArrs(srv.URL, "tok")
		set, log := readySettings(), &syncBuf{}
		set.Jobs = 4
		a, err := newApp(t.TempDir(), set, ha, library(t), log)
		if err != nil {
			t.Fatal(err)
		}
		a.retryWaits = []time.Duration{100 * time.Millisecond, 100 * time.Millisecond}
		a.check = func(ctx context.Context, c Candidate, loc Located) error {
			time.Sleep(50 * time.Millisecond)
			_, err := a.ha.Sync(ctx, c.SubtitleID, SyncFix{OffsetMS: 500})
			return err
		}
		stop := startApp(t, a, movieLine, strings.Replace(movieLine, "5120", "5121", 1))
		waitFor(t, "the queue to empty", func() bool { return reads.Load() >= 2 && len(pendingOf(a)) == 0 })
		stop()
		srv.Close()
		if syncs.Load() != 1 {
			t.Errorf("away %t: %d syncs, want 1; log:\n%s", away, syncs.Load(), log)
		}
	}
}

// A retry waits for its time, but not for one further off than any retry
// waits: the clock was put back since.
func TestNextClockPutBack(t *testing.T) {
	for wait, due := range map[time.Duration]bool{-time.Minute: true, time.Minute: false, 119 * time.Minute: false, 5 * time.Hour: true} {
		a, _ := testApp(t, readySettings(), t.TempDir())
		a.st.Pending = []Job{{TitleID: 42, FileID: 311, Path: "a.en.srt", Tries: 1, NotBefore: time.Now().Add(wait).UnixMilli()}}
		if _, ok, _ := a.next(); ok != due {
			t.Errorf("a retry due in %s: taken %t, want %t", wait, ok, due)
		}
	}
}

// A subtitle's own job waits for its whole title's, and the other way round;
// other subtitles don't.
func TestNextWaitsForSameSubtitle(t *testing.T) {
	a, _ := testApp(t, readySettings(), t.TempDir())
	one, title := Job{EventID: 1, TitleID: 42, FileID: 311, Path: "a.en.srt"}, Job{TitleID: 42, Manual: true}
	other, elsewhere := Job{EventID: 2, TitleID: 42, FileID: 311, Path: "a.fr.srt"}, Job{EventID: 3, TitleID: 43, FileID: 311, Path: "a.en.srt"}
	again, twin := one, one
	again.EventID = 4
	twin.EventID, twin.FileID = 5, 312 // another video that has the file too
	for _, c := range []struct {
		running, next Job
		waits         bool
	}{{one, again, true}, {one, twin, true}, {one, title, true}, {title, one, true}, {one, other, false}, {title, elsewhere, false}} {
		a.inFlight = map[Job]bool{c.running: true}
		a.st.Pending = []Job{c.running, c.next}
		if _, ok, _ := a.next(); ok == c.waits {
			t.Errorf("%s with %s running: taken %t", c.next, c.running, ok)
		}
	}
}
