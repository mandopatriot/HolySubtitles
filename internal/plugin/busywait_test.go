package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const busyOK = `{"segments":[{"start":1,"end":2,"text":"Hello."}],"language":"en","language_probability":1,"video_duration_sec":90}`

// statusBody is a /status answer shaped as Whisper Pro ASR 1.6.2 sends it:
// scheduler, tasks, then telemetry and a history of 60 finished tasks with
// their full text, histBytes in all.
func statusBody(tasks []map[string]any, histBytes int) string {
	tj, _ := json.Marshal(tasks)
	var b strings.Builder
	fmt.Fprintf(&b, `{"version":"1.6.2","edition":"intel","uptime_sec":1.5,"scheduler":{"active":%d,"queued":0},"active_sessions":1,"tasks":%s,"telemetry_history":[{"timestamp":1,"system":{"cpu_percent":0}}],"history":[`, len(tasks), tj)
	text := strings.Repeat(`1\n00:00:00,000 --> 00:00:03,000\nSomeone else's line, word for word.\n\n`, 64)
	for i := 0; b.Len() < histBytes; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"task_id":"h%d","filename":"film-%d.mkv","status":"completed","live_text":"%s","result":{"text":"%s"}}`, i, i, text, text)
	}
	b.WriteString(`],"asr_engine":"INTEL-WHISPER"}`)
	return b.String()
}

func task(name, status string, dur float64) map[string]any {
	return map[string]any{"task_id": "t-" + name, "filename": name, "status": status, "stage": "Inference", "type": "Transcription",
		"endpoint": "/asr", "video_duration": dur, "caller_info": map[string]any{"ip": "192.0.2.9", "user_agent": "python-requests/2.32"}}
}

// countReader counts what is read through it.
type countReader struct {
	r io.Reader
	n int
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// The tasks are read from a real-shaped /status many times the size cap,
// and reading stops right after them, before the history's text.
func TestReadStatusTasks(t *testing.T) {
	body := statusBody([]map[string]any{task("Old Mill Road (1999).mkv", "active", 6250), task("window-1.mka", "queued", 120)}, 3*statusMaxBytes)
	cr := &countReader{r: strings.NewReader(body)}
	var tasks []statusTask
	ok := readStatusKey(io.LimitReader(cr, statusMaxBytes), "tasks", &tasks)
	if !ok || len(tasks) != 2 || tasks[0].Filename != "Old Mill Road (1999).mkv" || tasks[0].VideoDuration != 6250 || tasks[1].Status != "queued" {
		t.Fatalf("got %+v, %t", tasks, ok)
	}
	if cr.n > 64<<10 {
		t.Errorf("read %d bytes of %d; want to stop at the tasks", cr.n, len(body))
	}
	for name, s := range map[string]string{
		"empty":                  ``,
		"not an object":          `[{"tasks":[]}]`,
		"no tasks":               `{"scheduler":{"active":0}}`,
		"tasks not a list":       `{"tasks":{"filename":"x"}}`,
		"cut off in tasks":       `{"tasks":[{"filename":"x","status":"act`,
		"cut off before tasks":   `{"history":[{"text":"a lot`,
		"tasks after the cap":    `{"history":"` + strings.Repeat("x", statusMaxBytes) + `","tasks":[]}`,
		"HTML":                   `<html>Not Found</html>`,
		"tasks with wrong types": `{"tasks":[{"filename":3}]}`,
	} {
		if readStatusKey(io.LimitReader(strings.NewReader(s), statusMaxBytes), "tasks", &tasks) {
			t.Errorf("%s: read %+v", name, tasks)
		}
	}
	if ok := readStatusKey(strings.NewReader(`{"tasks":[]}`), "tasks", &tasks); !ok || len(tasks) != 0 {
		t.Errorf("an idle server: %+v, %t", tasks, ok)
	}
}

func TestBusyWith(t *testing.T) {
	st := func(name, status string, dur float64) statusTask { return statusTask{name, status, dur} }
	const ours = "window-7.mka"
	cases := []struct {
		name  string
		tasks []statusTask
		busy  bool
		why   string
	}{
		{"idle", nil, false, ""},
		{"only ours, active", []statusTask{st(ours, "active", 120)}, false, ""},
		{"only ours, queued", []statusTask{st(ours, "queued", 120)}, false, ""},
		{"ours queued behind a film", []statusTask{st("Old Mill Road (1999).mkv", "active", 6250), st(ours, "queued", 120)}, true, "Old Mill Road (1999).mkv, 1h44m10s of audio"},
		{"ours queued behind a short task", []statusTask{st("clip.mka", "active", 30), st(ours, "queued", 120)}, true, "clip.mka, 30s of audio"},
		{"ours not listed yet, film active", []statusTask{st("Old Mill Road (1999).mkv", "active", 6250)}, true, "Old Mill Road (1999).mkv, 1h44m10s of audio"},
		{"ours not listed yet, a short task active", []statusTask{st("clip.mka", "active", 30)}, false, ""},
		{"exactly 10 minutes is long", []statusTask{st(ours, "active", 120), st("ten.mkv", "active", 600)}, true, "ten.mkv, 10m0s of audio"},
		{"the active long job counts, not a longer queued one", []statusTask{st(ours, "active", 120), st("Episode.mkv", "active", 2700), st("Film.mkv", "queued", 7200)}, true, "Episode.mkv, 45m0s of audio"},
		{"ours active beside a film", []statusTask{st(ours, "active", 120), st("Old Mill Road (1999).mkv", "active", 6250)}, true, "Old Mill Road (1999).mkv, 1h44m10s of audio"},
		{"ours active, a short task beside it", []statusTask{st(ours, "active", 120), st("clip.mka", "active", 30)}, false, ""},
		{"ours active, a film queued after it", []statusTask{st(ours, "active", 120), st("Old Mill Road (1999).mkv", "queued", 6250)}, false, ""},
		{"a name cleaned for the log", []statusTask{st("evil\nFAKE LOG LINE\x1b[31m.mkv", "active", 6000)}, true, "evilFAKE LOG LINE[31m.mkv, 1h40m0s of audio"},
		{"another client has the same film", []statusTask{st(ours, "active", 6250), st(ours, "queued", 90)}, true, "window-7.mka, 1h44m10s of audio"},
		{"finished tasks don't count", []statusTask{st(ours, "active", 120), st("old.mkv", "completed", 6250)}, false, ""},
	}
	for _, c := range cases {
		busy, why := busyWith(c.tasks, ours)
		if busy != c.busy || why != c.why {
			t.Errorf("%s: %t %q, want %t %q", c.name, busy, why, c.busy, c.why)
		}
	}
}

// busyServer answers /asr after answerAfter, and /status with what
// status(ours) gives (404 when it is nil). ours is the uploaded file's name.
// With films, it is busy with someone else's film at those times, counted from
// its first upload: an upload is answered once none runs, and /status lists
// both. Like HolyArrs's proxy, it ends a connection cutAfter it began.
type busyServer struct {
	answerAfter, cutAfter time.Duration
	status                func(ours string) (string, bool)
	films                 [][2]time.Duration
	statusCalls           atomic.Int32
	mu                    sync.Mutex
	ours                  string
	began                 time.Time
	uploads, open         int
}

func (s *busyServer) filmRuns() bool {
	at := time.Since(s.began)
	return slices.ContainsFunc(s.films, func(f [2]time.Duration) bool { return at >= f[0] && at < f[1] })
}

func (s *busyServer) listed(ours string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ts []map[string]any
	mine := "active"
	if s.filmRuns() {
		ts, mine = append(ts, task("Old Mill Road (1999).mkv", "active", 6250)), "queued"
	}
	if s.open > 0 {
		ts = append(ts, task(ours, mine, 120))
	}
	return statusBody(ts, 1<<10), true
}

func (s *busyServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/asr":
		mr, err := r.MultipartReader()
		if err == nil {
			if p, err := mr.NextPart(); err == nil {
				s.mu.Lock()
				s.ours = p.FileName()
				if s.uploads++; s.uploads == 1 {
					s.began = time.Now()
				}
				s.open++
				s.mu.Unlock()
				defer func() {
					s.mu.Lock()
					s.open--
					s.mu.Unlock()
				}()
				io.Copy(io.Discard, p)
			}
		}
		answer := time.After(s.answerAfter)
		var cut <-chan time.Time
		if s.cutAfter > 0 {
			cut = time.After(s.cutAfter)
		}
		for {
			select {
			case <-answer:
				s.mu.Lock()
				waits := s.filmRuns()
				s.mu.Unlock()
				if waits {
					answer = time.After(5 * time.Millisecond)
					continue
				}
				io.WriteString(w, busyOK)
			case <-cut:
				if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
					c.Close()
				}
			case <-r.Context().Done():
			}
			return
		}
	case "/status":
		s.statusCalls.Add(1)
		s.mu.Lock()
		ours := s.ours
		s.mu.Unlock()
		if s.status == nil {
			http.NotFound(w, r)
			return
		}
		body, ok := s.status(ours)
		if !ok {
			http.Error(w, "no", http.StatusInternalServerError)
			return
		}
		io.WriteString(w, body)
	default:
		http.NotFound(w, r)
	}
}

// busyWhisper is a Whisper for srv with a 100 ms upload limit and at most max
// of waiting; logs gathers its log.
func busyWhisper(t *testing.T, srv *busyServer, max time.Duration) (*Whisper, *[]string, *sync.Mutex) {
	hs := httptest.NewServer(srv)
	t.Cleanup(hs.Close)
	w := newWhisper(hs.URL)
	w.HTTP.Timeout = 100 * time.Millisecond
	w.RetryWait = time.Millisecond
	w.busyMax = max
	var mu sync.Mutex
	var logs []string
	w.Logf = func(f string, a ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(f, a...))
		mu.Unlock()
	}
	return w, &logs, &mu
}

func queuedBehindFilm(ours string) (string, bool) {
	return statusBody([]map[string]any{task("Old Mill Road (1999).mkv", "active", 6250), task(ours, "queued", 120)}, 200<<10), true
}

// ms2 is from..to in ms.
func ms2(from, to int) [2]time.Duration {
	return [2]time.Duration{time.Duration(from) * time.Millisecond, time.Duration(to) * time.Millisecond}
}

// Behind another client's film, the plugin hangs up before HolyArrs's proxy
// does and sends the upload again at once, until the film is done, with a log
// line each time naming it by name and length.
func TestUploadWaitsWhileServerBusy(t *testing.T) {
	srv := &busyServer{answerAfter: 10 * time.Millisecond, cutAfter: 720 * time.Millisecond, films: [][2]time.Duration{ms2(0, 1000)}}
	srv.status = srv.listed
	w, logs, mu := busyWhisper(t, srv, 5*time.Second)
	w.HTTP.Timeout = 400 * time.Millisecond
	tr, err := w.Transcribe(withUploadName(context.Background(), "window at 01:33:00"), windowFile(t, []byte("mka")), "en")
	if err != nil || len(tr.Segments) != 1 {
		t.Fatalf("%v, %+v", err, tr)
	}
	mu.Lock()
	defer mu.Unlock()
	if srv.uploads != 3 || len(*logs) != 2 || srv.statusCalls.Load() != 2 {
		t.Errorf("%d uploads, %d reads of /status, log %q; want 3, 2 and 2 lines", srv.uploads, srv.statusCalls.Load(), *logs)
	}
	for _, l := range *logs {
		if !strings.Contains(l, "window at 01:33:00: Whisper server busy with a long job (Old Mill Road (1999).mkv, 1h44m10s of audio), sending it again") {
			t.Errorf("log %q", l)
		}
		if strings.Contains(l, "192.0.2.9") || strings.Contains(l, "python") {
			t.Errorf("log names the other client: %q", l)
		}
	}
}

// A server that can't finish an upload on its own in time, twice, is named as
// such.
func TestUploadTooSlow(t *testing.T) {
	srv := &busyServer{answerAfter: time.Minute, cutAfter: 180 * time.Millisecond}
	srv.status = srv.listed
	w, logs, mu := busyWhisper(t, srv, 5*time.Second)
	_, err := w.Transcribe(withUploadName(context.Background(), "window at 01:33:00"), windowFile(t, []byte("mka")), "en")
	mu.Lock()
	defer mu.Unlock()
	if !errors.Is(err, errASRTimeout) || srv.uploads != 2 || len(*logs) != 1 || !strings.Contains((*logs)[0], "window at 01:33:00: the Whisper server had nothing else to do and didn't finish this upload within 100ms, twice") {
		t.Errorf("%v after %d uploads, log %q", err, srv.uploads, *logs)
	}
}

// An upload the server is working on alone, an idle server, one with no
// /status or a broken one, times out at the limit as before.
func TestUploadTimesOutWhenNotBusy(t *testing.T) {
	for name, status := range map[string]func(string) (string, bool){
		"ours active alone": func(ours string) (string, bool) {
			return statusBody([]map[string]any{task(ours, "active", 120)}, 1<<10), true
		},
		"idle":          func(string) (string, bool) { return `{"tasks":[]}`, true },
		"no /status":    nil,
		"/status fails": func(string) (string, bool) { return "", false },
		"not the JSON":  func(string) (string, bool) { return `{"scheduler":{"active":1}}`, true },
		"ours beside a short task": func(ours string) (string, bool) {
			return statusBody([]map[string]any{task(ours, "active", 120), task("clip.mka", "active", 30)}, 1<<10), true
		},
	} {
		srv := &busyServer{answerAfter: time.Minute, status: status}
		w, logs, mu := busyWhisper(t, srv, 5*time.Second)
		start := time.Now()
		_, err := w.Transcribe(context.Background(), windowFile(t, []byte("mka")), "en")
		took := time.Since(start)
		if !errors.Is(err, errASRTimeout) || took > 2*time.Second {
			t.Errorf("%s: %v after %s; want a timeout at the limit", name, err, took)
		}
		mu.Lock()
		for _, l := range *logs {
			if strings.Contains(l, "busy") {
				t.Errorf("%s: logged %q", name, l)
			}
		}
		mu.Unlock()
	}
}

// Busy for longer than the cap: the upload times out at the cap.
func TestUploadBusyWaitCapped(t *testing.T) {
	srv := &busyServer{answerAfter: time.Minute, status: queuedBehindFilm}
	w, _, _ := busyWhisper(t, srv, 400*time.Millisecond)
	start := time.Now()
	_, err := w.Transcribe(context.Background(), windowFile(t, []byte("mka")), "en")
	took := time.Since(start)
	if !errors.Is(err, errASRTimeout) || took < 300*time.Millisecond || took > 3*time.Second {
		t.Errorf("%v after %s; want a timeout near the 400 ms cap", err, took)
	}
}

// A /status that never answers can't carry the upload past the cap.
func TestUploadBusyWaitStatusHangs(t *testing.T) {
	var looks atomic.Int32
	hang := make(chan struct{})
	srv := &busyServer{answerAfter: time.Minute, status: func(ours string) (string, bool) {
		if looks.Add(1) == 1 {
			return queuedBehindFilm(ours)
		}
		<-hang
		return "", false
	}}
	w, _, _ := busyWhisper(t, srv, 300*time.Millisecond)
	t.Cleanup(func() { close(hang) }) // before the server's Close, which waits for the handler
	start := time.Now()
	_, err := w.Transcribe(context.Background(), windowFile(t, []byte("mka")), "en")
	if took := time.Since(start); !errors.Is(err, errASRTimeout) || took > time.Second {
		t.Errorf("%v after %s; want a timeout near the 300 ms cap", err, took)
	}
}

// Every try of one upload shares the cap: a try that starts with the cap
// already used up (a resend after a long wait) times out at its limit.
func TestUploadBusyWaitOneCapPerUpload(t *testing.T) {
	srv := &busyServer{answerAfter: time.Minute, status: queuedBehindFilm}
	w, logs, mu := busyWhisper(t, srv, 400*time.Millisecond)
	ctx := context.WithValue(context.Background(), busyStartKey{}, time.Now().Add(-time.Second))
	start := time.Now()
	_, err := w.Transcribe(ctx, windowFile(t, []byte("mka")), "en")
	if took := time.Since(start); !errors.Is(err, errASRTimeout) || took > time.Second {
		t.Errorf("%v after %s; want a timeout at the 100 ms limit", err, took)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*logs) != 0 {
		t.Errorf("waited again: %q", *logs)
	}
	if got := withBusyStart(ctx).Value(busyStartKey{}); got != ctx.Value(busyStartKey{}) {
		t.Errorf("a later try restarted the cap")
	}
}

// The film finishes but the upload still gets no answer: it times out at
// the next look, without waiting out the cap.
func TestUploadBusyThenStuck(t *testing.T) {
	var looks atomic.Int32
	srv := &busyServer{answerAfter: time.Minute, status: func(ours string) (string, bool) {
		if looks.Add(1) <= 2 {
			return queuedBehindFilm(ours)
		}
		return statusBody([]map[string]any{task(ours, "active", 120)}, 1<<10), true
	}}
	w, _, _ := busyWhisper(t, srv, time.Minute)
	start := time.Now()
	_, err := w.Transcribe(context.Background(), windowFile(t, []byte("mka")), "en")
	if took := time.Since(start); !errors.Is(err, errASRTimeout) || took > 3*time.Second {
		t.Errorf("%v after %s", err, took)
	}
}

// Cancelled while waiting: the cancel is returned, not a timeout.
func TestUploadBusyWaitCancelled(t *testing.T) {
	srv := &busyServer{answerAfter: time.Minute, status: queuedBehindFilm}
	w, _, _ := busyWhisper(t, srv, time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := w.Transcribe(ctx, windowFile(t, []byte("mka")), "en")
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errASRTimeout) {
		t.Errorf("%v; want the job's own deadline", err)
	}
}

// A language check keeps its limit: it reads /status once, to say why it got no
// answer, and is never sent again to stay in the queue.
func TestDetectLanguageDoesNotWait(t *testing.T) {
	srv := &busyServer{answerAfter: time.Minute, status: queuedBehindFilm}
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/detect-language" {
			r.URL.Path = "/asr"
		}
		srv.ServeHTTP(w, r)
	}))
	t.Cleanup(hs.Close)
	w := newWhisper(hs.URL)
	w.detectLimit = 500 * time.Millisecond
	start := time.Now()
	_, _, err := w.DetectLanguage(context.Background(), windowFile(t, []byte("mka")))
	if !errors.Is(err, errASRQueued) || time.Since(start) > 2*time.Second || srv.statusCalls.Load() != 1 || srv.uploads != 1 {
		t.Errorf("%v after %s, /status read %d times", err, time.Since(start), srv.statusCalls.Load())
	}
}

type crashing struct{}

func (crashing) RoundTrip(*http.Request) (*http.Response, error) { panic("reading the status") }

// A crash while reading /status, in the timer's goroutine, ends the upload at
// its limit and not the plugin.
func TestWatchUploadCrash(t *testing.T) {
	log := &syncBuf{}
	w := newWhisper("http://whisper.test")
	w.HTTP = &http.Client{Transport: crashing{}}
	w.Logf = func(f string, a ...any) { fmt.Fprintf(log, f+"\n", a...) }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var end uploadEnd
	defer w.watchUpload(ctx, cancel, &end, time.Millisecond, "a.wav")()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the upload goes on")
	}
	if !end.expired.Load() || end.busy.Load() != nil || !strings.Contains(log.String(), "crash: reading the status") {
		t.Errorf("expired %v, busy %v, log %q", end.expired.Load(), end.busy.Load(), log)
	}
}
