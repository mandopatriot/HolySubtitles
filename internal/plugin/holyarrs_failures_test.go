package plugin

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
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
// call: a passing one is tried again, a 4xx is final. A 401 is a stop: the
// token is ended first. A 400 of Sync with an unknown reason may be a full
// disk (TestSyncDiskErrorTriedAgain).
func TestHolyArrsFailures(t *testing.T) {
	for _, c := range []struct {
		status int
		retry  bool
	}{{400, false}, {401, true}, {403, false}, {404, false}, {409, false}, {422, false}, {429, true}, {500, true}, {503, true}, {0, true}, {-1, true}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { failWith(w, r, c.status) }))
		ha, _ := newHolyArrs(srv.URL, "tok")
		ha.HTTP.Timeout = 200 * time.Millisecond
		_, read := ha.TitleSubtitles(context.Background(), 42)
		_, sync := ha.Sync(context.Background(), 700, SyncFix{OffsetMS: 500})
		for call, err := range map[string]error{"reading": read, "syncing": sync} {
			// A 400 to a sync that is no known refusal can be HolyArrs's own
			// full disk (TestSyncDiskErrorTriedAgain has the known ones).
			want := c.retry || call == "syncing" && c.status == 400
			if got := stoppedByLimit(context.Background(), fmt.Errorf("sync: %w", err)); err == nil || got != want {
				t.Errorf("%s, HolyArrs answers %d: %v; tried again %t, want %t", call, c.status, err, got, want)
			}
		}
		srv.CloseClientConnections()
		srv.Close()
	}
}

// A long show answers with every subtitle track inside its videos: here
// 1,100 episodes with 45 tracks each, and one subtitle beside each.
func TestLongShowRead(t *testing.T) {
	row := `{"ID":%d,"CreatedAt":"2026-12-22T10:00:00.123Z","CreatedBy":{"kind":"system"},"UpdatedAt":"2026-12-22T10:00:00.123Z","UpdatedBy":{"kind":"system"},` +
		`"file_id":%d,"language":"en","forced":false,"hearing_impaired":false,"place":"%s","track_index":3,"codec":"subrip","score_parts":[],"origin":"found","state":"present","tries":0,"sync":{}`
	size := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		b.WriteString(`{"files":[`)
		id := 0
		for f := 1; f <= 1100; f++ {
			if f > 1 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"file_id":%d,"relative_path":"Show/%d.mkv","subtitles":[`, f, f)
			for range 45 {
				id++
				fmt.Fprintf(&b, row+"},", id, f, "built_in")
			}
			id++
			fmt.Fprintf(&b, row+`,"relative_path":"Show/%d.en.srt"}]}`, id, f, "beside", f)
		}
		b.WriteString(`],"wishes":[]}`)
		size = b.Len()
		io.WriteString(w, b.String())
	}))
	defer srv.Close()
	ha, _ := newHolyArrs(srv.URL, "tok")
	files, err := ha.TitleSubtitles(context.Background(), 42)
	if err != nil || len(files) != 1100 {
		t.Fatalf("%d files of an answer of %d bytes: %v", len(files), size, err)
	}
	if rs := files[1099].Subtitles; len(rs) != 46 || rs[45].Place != "beside" || *rs[45].RelativePath != "Show/1100.en.srt" {
		t.Errorf("the last file has %d rows", len(rs))
	}
}

// An answer over the limit is named, not taken for damaged JSON.
func TestAnswerTooLong(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"files":[`)
		io.CopyN(w, spaces{}, answerMax)
		io.WriteString(w, `]}`)
	}))
	defer srv.Close()
	ha, _ := newHolyArrs(srv.URL, "tok")
	if _, err := ha.TitleSubtitles(context.Background(), 42); err == nil || !strings.Contains(err.Error(), "over 64 MiB") {
		t.Errorf("got %v", err)
	}
}

type spaces struct{}

func (spaces) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	return len(p), nil
}

// overLimit answers the first n sends of each call with HolyArrs's 429,
// before the call reaches it.
type overLimit struct {
	n    int
	mu   sync.Mutex
	sent map[string]int
}

func (o *overLimit) RoundTrip(r *http.Request) (*http.Response, error) {
	o.mu.Lock()
	call := r.Method + " " + r.URL.Path
	o.sent[call]++
	over := o.sent[call]%(o.n+1) != 0
	o.mu.Unlock()
	if !over {
		return http.DefaultTransport.RoundTrip(r)
	}
	return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}, Request: r,
		Body: io.NopCloser(strings.NewReader(`{"error":"this plugin is calling too often; try again in a minute"}`))}, nil
}

// HolyArrs refuses calls over its limit of 600 a minute. The work in the
// queue waits for its turn: a check that took minutes isn't thrown away
// because of the call that ends it.
func TestQueueWaitsOutTheLimit(t *testing.T) {
	defer func(d time.Duration) { limitWait = d }(limitWait)
	limitWait = time.Millisecond
	cues := film(21, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 2500), cues)
	over := &overLimit{n: 3, sent: map[string]int{}}
	r.k.ha.HTTP.Transport = over
	a, err := newApp(t.TempDir(), readySettings(), r.k.ha, []Folder{{"movies", filepath.Dir(filepath.Dir(r.loc.Video))}}, r.log)
	if err != nil {
		t.Fatal(err)
	}
	a.check = r.k.check
	if again := a.runJob(context.Background(), Job{EventID: 1, TitleID: 7, Kind: "movie", FileID: 70, Path: r.c.SubRel}); len(again) != 0 {
		t.Errorf("tried again later: %v; log:\n%s", again, r.log)
	}
	if f := r.syncBody(t); abs64(f.OffsetMS-2500) > 100 {
		t.Errorf("synced by %s", f)
	}
	if n := over.sent["POST /api/v1/subtitles/700/sync"]; n != 4 {
		t.Errorf("the sync was sent %d times, want 4", n)
	}
	// A page doesn't wait: HolyArrs would have given it up.
	clear(over.sent)
	if _, err := a.ha.Title(context.Background(), 7); !holyArrsFailing(err) || over.sent["GET /api/v1/titles/7"] != 1 {
		t.Errorf("a page's call: %v, sent %d times", err, over.sent["GET /api/v1/titles/7"])
	}
}

// A call still over the limit after more than a minute, or cut off by a
// stop, gives up and is tried later like any other failure.
func TestLimitWaitEnds(t *testing.T) {
	defer func(d time.Duration) { limitWait = d }(limitWait)
	limitWait = time.Millisecond
	over := &overLimit{n: 1000, sent: map[string]int{}}
	ha, _ := newHolyArrs("http://127.0.0.1:1", "tok")
	ha.HTTP.Transport = over
	if err := ha.patient().TurnDown(context.Background(), 700, "x"); !holyArrsFailing(err) || over.sent["POST /api/v1/subtitles/700/turn-down"] != limitTries {
		t.Errorf("got %v after %v", err, over.sent)
	}
	limitWait = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := ha.patient().TitleSubtitles(ctx, 7); !holyArrsFailing(err) {
		t.Errorf("got %v", err)
	}
}
