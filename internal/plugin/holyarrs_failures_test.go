package plugin

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// failWith answers every call with status; 0 drops the connection and -1
// never answers.
func failWith(w http.ResponseWriter, r *http.Request, status int) {
	switch status {
	case 0:
		panic(http.ErrAbortHandler)
	case -1:
		io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	default:
		http.Error(w, `{"error":"failed"}`, status)
	}
}

// What each failure of HolyArrs does, on reading the title and on the Sync
// call: a passing one is tried again, a 4xx is final.
func TestHolyArrsFailures(t *testing.T) {
	for _, c := range []struct {
		status int
		retry  bool
	}{{400, false}, {401, false}, {403, false}, {404, false}, {409, false}, {422, false}, {429, true}, {500, true}, {503, true}, {0, true}, {-1, true}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { failWith(w, r, c.status) }))
		ha, _ := newHolyArrs(srv.URL, "tok")
		ha.HTTP.Timeout = 200 * time.Millisecond
		_, read := ha.TitleSubtitles(context.Background(), 42)
		_, sync := ha.Sync(context.Background(), 700, SyncFix{OffsetMS: 500})
		for call, err := range map[string]error{"reading": read, "syncing": fmt.Errorf("sync: %w", sync)} {
			if got := stoppedByLimit(context.Background(), err); err == nil || got != c.retry {
				t.Errorf("%s, HolyArrs answers %d: %v; tried again %t, want %t", call, c.status, err, got, c.retry)
			}
		}
		srv.CloseClientConnections()
		srv.Close()
	}
}
