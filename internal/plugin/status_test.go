package plugin

import (
	"bytes"
	"context"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestScrub(t *testing.T) {
	s := newScrubber([]string{"hpt_secret123"}, []string{"http://whisper.lan:9000/", "http://127.0.0.1:6262"}, []string{"/data/shows", "/config/plugins/x/data"})
	for in, want := range map[string]string{
		"Bearer hpt_secret123 refused":                                   "[hidden] refused",
		"the token hpt_secret123 leaked":                                 "the token [hidden] leaked",
		"whisper: http://whisper.lan:9000 answered 500":                  "whisper: [server] answered 500",
		"POST http://127.0.0.1:6262/api/v1/subtitles/5/sync: 409":        "POST [server]/api/v1/subtitles/5/sync: 409",
		"another host https://example.org/a?b=c failed":                  "another host [server] failed",
		"can't read /data/shows/Show (2020)/Season 01/E01.mkv: EOF":      "can't read E01.mkv: EOF",
		"open /config/plugins/x/data/window-123.mka: no space":           "open window-123.mka: no space",
		"open /tmp/other/thing.srt: denied":                              "open thing.srt: denied",
		"key 0123456789abcdef0123456789abcdef in the way":                "key [hidden] in the way",
		"a stream hms_ABCdef123 and hk_xyz":                              "a stream [hidden] and [hidden]",
		"its score 85 is at or above the movie threshold 86":             "its score 85 is at or above the movie threshold 86",
		"2 of 12 windows were lost to the connection (unexpected EOF)":   "2 of 12 windows were lost to the connection (unexpected EOF)",
		"subtitle 12 (en, Film/Film.en.srt): sync -3310 ms, 1/2 windows": "subtitle 12 (en, Film/Film.en.srt): sync -3310 ms, 1/2 windows",
	} {
		if got := s(in); got != want {
			t.Errorf("scrub(%q)\n = %q\nwant %q", in, got, want)
		}
	}
	if got := scrubPaths("can't read Show (2020)/Season 01/E01.en.srt here", "Show (2020)/Season 01/E01.en.srt"); got != "can't read E01.en.srt here" {
		t.Errorf("scrubPaths = %q", got)
	}
}

// Go's lookup and certificate errors print a server's name without its
// address, and a certificate's other names. None is kept. A server called
// whisper doesn't take the word out of the plugin's own notes.
func TestScrubHosts(t *testing.T) {
	s := newScrubber(nil, []string{"https://whisper.lan:9000/asr", "http://127.0.0.1:6262"}, nil)
	one := newScrubber(nil, []string{"http://whisper:9000"}, nil)
	six := newScrubber(nil, []string{"http://[fd00::5]:9000"}, nil)
	noHost := &net.DNSError{Err: "no such host", Name: "whisper.lan", IsNotFound: true}
	noHost1 := &net.DNSError{Err: "no such host", Name: "whisper", Server: "127.0.0.11:53", IsNotFound: true}
	// A name in Subject Alternative Name (2.5.29.17) is what Go goes by.
	san := []pkix.Extension{{Id: []int{2, 5, 29, 17}}}
	cert := func(host string, names ...string) string {
		return x509.HostnameError{Certificate: &x509.Certificate{DNSNames: names, Extensions: san}, Host: host}.Error()
	}
	for _, c := range []struct {
		scrub    func(string) string
		in, want string
	}{
		{s, "whisper: " + noHost.Error(), "whisper: lookup [server]: no such host"},
		{s, cert("whisper.lan", "nas.home", "proxy.home"), "x509: certificate is valid for other names, not [server]"},
		{s, cert("whisper.lan"), "x509: certificate is not valid for any names, but wanted to match [server]"},
		{s, "dial tcp: Whisper.lan:9000: refused", "dial tcp: [server]: refused"},
		{s, "read tcp 127.0.0.1:40022->127.0.0.1:6262: reset", "read tcp [server]->[server]: reset"},
		{s, "http://whisper.lan:9001/x answered 404", "[server] answered 404"},
		{one, "whisper: " + noHost1.Error(), "whisper: lookup [server] on 127.0.0.11:53: no such host"},
		{one, cert("whisper", "nas"), "x509: certificate is valid for other names, not [server]"},
		{one, cert("whisper"), "x509: certificate is not valid for any names, but wanted to match [server]"},
		{one, "no route to whisper:9000", "no route to [server]"},
		{six, "dial tcp [fd00::5]:9000: connect: no route to host", "dial tcp [server]: connect: no route to host"},
		{six, "certificate for fd00::5 because", "certificate for [server] because"},
		{one, "whisper: the server failed on the upload twice", "whisper: the server failed on the upload twice"},
	} {
		if got := c.scrub(c.in); got != c.want {
			t.Errorf("scrub(%q)\n = %q\nwant %q", c.in, got, c.want)
		}
	}
}

func TestStatusLog(t *testing.T) {
	dir := t.TempDir()
	scrub := newScrubber(nil, []string{"http://whisper.lan:9000"}, []string{"/data/movies"})
	l := newStatusLog(dir, scrub, t.Logf)
	for i := range statusKeep + 7 {
		l.addSync(syncEntry{At: int64(i), File: "Film (2001)/Film.en.srt", Outcome: "failed", Note: "http://whisper.lan:9000 answered 500 for /data/movies/Film (2001)/Film.mkv"})
		l.addMake(makeEntry{At: int64(i), File: "Film (2001)/Film.mkv", Outcome: "written", Cues: i})
	}
	syncs, makes := l.recent()
	if len(syncs) != statusKeep || len(makes) != statusKeep {
		t.Fatalf("kept %d syncs and %d makes, want %d", len(syncs), len(makes), statusKeep)
	}
	if syncs[0].At != statusKeep+6 || syncs[statusKeep-1].At != 7 || makes[0].Cues != statusKeep+6 {
		t.Errorf("not newest first: %d..%d", syncs[0].At, syncs[statusKeep-1].At)
	}
	if syncs[0].File != "Film.en.srt" || makes[0].File != "Film.mkv" {
		t.Errorf("files %q %q, want file names only", syncs[0].File, makes[0].File)
	}
	if syncs[0].Note != "[server] answered 500 for Film.mkv" {
		t.Errorf("note %q", syncs[0].Note)
	}
	// Saved, and read back the same after a restart.
	again := newStatusLog(dir, scrub, t.Logf)
	s2, m2 := again.recent()
	if len(s2) != statusKeep || s2[0] != syncs[0] || m2[0] != makes[0] {
		t.Errorf("after a restart: %d syncs, first %+v", len(s2), s2[0])
	}
	b, _ := os.ReadFile(filepath.Join(dir, statusFile))
	if bytes.Contains(b, []byte("/data/movies")) || bytes.Contains(b, []byte("whisper.lan")) {
		t.Errorf("%s holds a path or address: %s", statusFile, b)
	}
	// An unreadable file starts over.
	os.WriteFile(filepath.Join(dir, statusFile), []byte("{"), 0o600)
	if s, m := newStatusLog(dir, scrub, t.Logf).recent(); len(s)+len(m) != 0 {
		t.Error("an unreadable status file was used")
	}
}

func TestSyncEntryFor(t *testing.T) {
	c := Candidate{TitleID: 4, Language: "en", SubRel: "Show/S01/E05.en.srt"}
	at := time.Unix(1000, 0)
	fix := SyncFix{OffsetMS: -3310, Breaks: []SyncBreak{{603042, -5700}, {1320500, -9190}}}
	e := syncEntryFor(c, &syncOutcome{Fix: fix, Unconfirmed: 6, Synced: true}, nil, at)
	if e.Outcome != "synced" || e.OffsetMs != -3310 || e.Breaks != 2 || e.Unconfirmed != 6 || e.At != 1000 || e.TitleID != 4 || e.File != c.SubRel {
		t.Errorf("synced: %+v", e)
	}
	e = syncEntryFor(c, &syncOutcome{Fix: SyncFix{OffsetMS: 1200, FromFPS: 25, ToFPS: 23.976}, CheckOnly: true}, nil, at)
	if e.Outcome != "would sync" || e.FromFPS != 25 || e.ToFPS != 23.976 || e.OffsetMs != 1200 {
		t.Errorf("check only: %+v", e)
	}
	rule := fmt.Errorf("%w: its timing was already changed once", errRule)
	e = syncEntryFor(c, &syncOutcome{}, rule, at)
	if e.Outcome != "left alone" || e.Note != "its timing was already changed once" || e.OffsetMs != 0 {
		t.Errorf("left alone: %+v", e)
	}
	e = syncEntryFor(c, &syncOutcome{Fix: fix}, errors.New("sync: HolyArrs answered 409"), at)
	if e.Outcome != "failed" || e.Note != "sync: HolyArrs answered 409" || e.Breaks != 0 {
		t.Errorf("failed: %+v", e)
	}
	// A check that found nothing to change and returned nil is left alone.
	if e := syncEntryFor(c, &syncOutcome{}, nil, at); e.Outcome != "left alone" || e.Note != "nothing to change" {
		t.Errorf("nothing to change: %+v", e)
	}
}

// readStatusPage reads the status written into status.html or
// status-inline.html back into a statusData.
func readStatusPage(t *testing.T, f pageFile) statusData {
	t.Helper()
	if f.Status != http.StatusOK || f.Type != "text/html" {
		t.Fatalf("the page answered %d %s", f.Status, f.Type)
	}
	return readStatus(t, string(f.Body), "<script>window.whisperStatus = ", ";</script>")
}

// readStatus reads the status between open and end in s.
func readStatus(t *testing.T, s, open, end string) statusData {
	t.Helper()
	i := strings.Index(s, open)
	if i < 0 || strings.Contains(s, statusMark) || strings.Count(s, open) != 1 {
		t.Fatalf("no status in it, or the mark is left: %q", clip(s, 200))
	}
	rest := s[i+len(open):]
	j := strings.Index(rest, end)
	if j < 0 {
		t.Fatal("the status doesn't end")
	}
	var d statusData
	if err := json.Unmarshal([]byte(rest[:j]), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestPageFiles(t *testing.T) {
	p := newPageServer(nil, func() any {
		return statusData{Now: 5, Syncs: []syncEntry{{File: "</script><b>x</b>\u2028", Note: "a & b"}}}
	}, t.Logf)
	for _, name := range []string{statusHTML, statusInline} {
		f := p.file(name)
		page := statusPage
		if name == statusInline {
			page = statusInlinePage
		}
		if strings.Count(string(f.Body), "</script>") != strings.Count(string(page), "</script>")+1 || bytes.Contains(f.Body, []byte("<b>")) {
			t.Errorf("%s holds raw markup from the data", name)
		}
		if d := readStatusPage(t, f); d.Now != 5 || d.Syncs[0].File != "</script><b>x</b>\u2028" || d.Syncs[0].Note != "a & b" {
			t.Errorf("%s read back %+v", name, d)
		}
		for _, mark := range []string{statusHeadMark, statusTailMark} {
			if bytes.Contains(f.Body, []byte(mark)) {
				t.Errorf("%s keeps %s", name, mark)
			}
		}
		// Both pick the theme before the first paint.
		if !bytes.Contains(f.Body, []byte(statusHead)) || bytes.Index(f.Body, []byte(statusHead)) > bytes.Index(f.Body, []byte("<body>")) {
			t.Errorf("%s has no head.js in its head", name)
		}
	}
	f := p.file(statusDataJS)
	if f.Status != http.StatusOK || f.Type != "text/javascript" || bytes.ContainsAny(f.Body, "<>&\u2028") {
		t.Errorf("status-data.js: %d %s %q", f.Status, f.Type, f.Body)
	}
	if d := readStatus(t, string(f.Body), "whisperStatusArrived(", ");\n"); d.Now != 5 || d.Syncs[0].File != "</script><b>x</b>\u2028" {
		t.Errorf("status-data.js read back %+v", d)
	}
	if f := p.file(statusCSS); f.Status != http.StatusOK || f.Type != "text/css" || !bytes.Equal(f.Body, statusStyle) {
		t.Errorf("status.css: %d %s", f.Status, f.Type)
	}
	if f := p.file(statusJS); f.Status != http.StatusOK || f.Type != "text/javascript" || !bytes.Equal(f.Body, statusScript) {
		t.Errorf("status.js: %d %s", f.Status, f.Type)
	}
	if !bytes.Contains(statusShell, []byte(statusMark)) {
		t.Error("status.html has no place for the status")
	}
	for _, bad := range []string{"", "status.html/", "../status.html", "/status.html", "x/status.html", "secret.json", "status.json", "head.js", "page/status.js", "STATUS.JS"} {
		if f := p.file(bad); f.Status != http.StatusNotFound || len(f.Body) != 0 {
			t.Errorf("%q answered %d", bad, f.Status)
		}
	}
}

// The page renders data with textContent only. status.html loads only its
// own two files; status-inline.html, for HolyArrs before 1.4.0, whose
// Cross-Origin-Resource-Policy blocks them, loads none.
func TestPageLoads(t *testing.T) {
	code := statusHead + string(statusScript)
	for _, risky := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "fetch(", "XMLHttpRequest", "href=", "url(", ".src", "src="} {
		if strings.Contains(code, risky) {
			t.Errorf("the page's script uses %s", risky)
		}
	}
	if strings.Contains(string(statusStyle), "url(") || strings.Contains(string(statusStyle), "@import") {
		t.Error("status.css loads a file")
	}
	loads := regexp.MustCompile(`(?:src|href)="([^"]*)"|setAttribute\('src', '([^']*)'\)`)
	got := func(page string) (out []string) {
		for _, m := range loads.FindAllStringSubmatch(page, -1) {
			out = append(out, m[1]+m[2])
		}
		return out
	}
	if l := got(string(statusPage) + string(statusScript)); !slices.Equal(l, []string{statusCSS, reportJS, statusJS, statusDataJS}) {
		t.Errorf("status.html loads %q", l)
	}
	if l := got(string(statusInlinePage)); !slices.Equal(l, []string{statusDataJS}) {
		// status.js names status-data.js but loads it only outside the inline page.
		t.Errorf("status-inline.html loads %q", l)
	}
	if !strings.Contains(string(statusInlinePage), "window.whisperInline = true") || !strings.Contains(string(statusInlinePage), string(statusScript)) || !strings.Contains(string(statusInlinePage), string(statusStyle)) {
		t.Error("status-inline.html doesn't hold its style and script")
	}
	// The title links open only Library pages, by number.
	if !strings.Contains(string(statusScript), "open: '/library/' + id") {
		t.Error("status.js opens no Library page")
	}
}

// fakePages is HolyArrs's side of the pages hook.
type fakePages struct {
	t        *testing.T
	declared atomic.Value // []byte
	puts     atomic.Int32
	refuse   atomic.Int32 // refuse this many calls with 403
	jobs     chan hookJob
	answers  chan hookAnswer
	srv      *httptest.Server
}

func newFakePages(t *testing.T) *fakePages {
	f := &fakePages{t: t, jobs: make(chan hookJob, 8), answers: make(chan hookAnswer, 8)}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.URL.Path != pagesHookPath {
			http.Error(w, `{"error":"no"}`, http.StatusNotFound)
			return
		}
		if f.refuse.Load() > 0 {
			f.refuse.Add(-1)
			http.Error(w, `{"error":"this plugin may not use pages.add"}`, http.StatusForbidden)
			return
		}
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			f.declared.Store(b)
			f.puts.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case http.MethodGet:
			select {
			case j := <-f.jobs:
				json.NewEncoder(w).Encode(j)
			case <-time.After(20 * time.Millisecond):
				w.WriteHeader(http.StatusNoContent)
			case <-r.Context().Done():
			}
		case http.MethodPost:
			var a hookAnswer
			json.NewDecoder(r.Body).Decode(&a)
			f.answers <- a
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakePages) ask(id, path string) pageFile {
	f.t.Helper()
	b, _ := json.Marshal(map[string]string{"path": path})
	f.jobs <- hookJob{ID: id, Op: "file", Payload: b}
	select {
	case a := <-f.answers:
		if a.Job != id || a.Error != "" {
			f.t.Fatalf("answer %+v", a)
		}
		var p pageFile
		if err := json.Unmarshal(a.Data, &p); err != nil {
			f.t.Fatal(err)
		}
		return p
	case <-time.After(10 * time.Second):
		f.t.Fatalf("no answer to %s", path)
	}
	return pageFile{}
}

// The page is declared, refused until pages.add is approved (logged once),
// and its files answered over the hook.
func TestPageServerHook(t *testing.T) {
	f := newFakePages(t)
	f.refuse.Store(3)
	ha, err := newHolyArrs(f.srv.URL, "tok")
	if err != nil {
		t.Fatal(err)
	}
	log := &syncBuf{}
	p := newPageServer(ha, func() any { return statusData{Now: 42} }, func(format string, a ...any) { fmt.Fprintf(log, format+"\n", a...) })
	p.authWait, p.firstBackoff, p.maxBackoff = 10*time.Millisecond, 10*time.Millisecond, 20*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); p.run(ctx) }()
	defer func() { cancel(); <-done }()

	if got := f.ask("j1", statusHTML); readStatusPage(t, got).Now != 42 {
		t.Errorf("status.html: %+v", got)
	}
	if got := f.ask("j2", "status.js"); got.Status != 200 || !bytes.Equal(got.Body, statusScript) {
		t.Errorf("status.js answered %d", got.Status)
	}
	if got := f.ask("j3", "../../state.json"); got.Status != 404 {
		t.Errorf("a path outside answered %d", got.Status)
	}
	var decl []map[string]any
	if err := json.Unmarshal(f.declared.Load().([]byte), &decl); err != nil || len(decl) != 1 || decl[0]["id"] != "status" || decl[0]["file"] != statusHTML || decl[0]["title"] != "HolySubtitles" ||
		fmt.Sprint(decl[0]["sidebar"]) != "map[section:activity]" {
		t.Errorf("declared %s", f.declared.Load())
	}
	if n := strings.Count(log.String(), "refused the status page"); n != 1 {
		t.Errorf("%d refusal lines; log:\n%s", n, log)
	}
	if !strings.Contains(log.String(), "accepts the status page again") {
		t.Errorf("log:\n%s", log)
	}
}

// A crash while a page file is made is answered as an error, and the next
// file as usual.
func TestPageServerCrash(t *testing.T) {
	f := newFakePages(t)
	ha, _ := newHolyArrs(f.srv.URL, "tok")
	log := &syncBuf{}
	p := newPageServer(ha, func() any { panic("in the status") }, func(format string, a ...any) { fmt.Fprintf(log, format+"\n", a...) })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); p.run(ctx) }()
	defer func() { cancel(); <-done }()
	if got := f.ask("j1", statusHTML); got.Status != http.StatusInternalServerError {
		t.Errorf("status.html answered %d", got.Status)
	}
	if got := f.ask("j2", statusJS); got.Status != http.StatusOK {
		t.Errorf("status.js answered %d", got.Status)
	}
	if !strings.Contains(log.String(), "crash: in the status") {
		t.Errorf("log:\n%s", log)
	}
}

// A page file's answer is sent again after a 429, as after a 5xx, and not
// after another 4xx.
func TestPageAnswerTries(t *testing.T) {
	for status, want := range map[int]int32{http.StatusTooManyRequests: 2, http.StatusBadGateway: 2, http.StatusNotFound: 1} {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if posts.Add(1) == 1 {
				w.WriteHeader(status)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		ha, _ := newHolyArrs(srv.URL, "tok")
		p := newPageServer(ha, nil, t.Logf)
		p.answerWait = time.Millisecond
		p.answer(context.Background(), "j1", pageFile{Status: http.StatusOK})
		if posts.Load() != want {
			t.Errorf("after a %d it was sent %d times, want %d", status, posts.Load(), want)
		}
		srv.Close()
	}
}

func TestASRState(t *testing.T) {
	q := newASRQueueWith(time.Minute, time.Hour)
	if s := q.state(); s.State != "up" || s.Uploading || !s.Since.IsZero() {
		t.Errorf("idle: %+v", s)
	}
	release, err := q.acquire(context.Background(), prioMake)
	if err != nil {
		t.Fatal(err)
	}
	waiting := make(chan struct{})
	go func() {
		r, err := q.acquireNoting(context.Background(), prioSync, func(asrPrio, int) { close(waiting) })
		if err == nil {
			r()
		}
	}()
	<-waiting
	waitFor(t, "a sync to wait", func() bool { return q.state().Waiting[prioSync] == 1 })
	if s := q.state(); !s.Uploading || s.Holder != prioMake || doingWords[s.Holder] != "writing" {
		t.Errorf("writing: %+v", s)
	}
	release()
	waitFor(t, "the queue to empty", func() bool { s := q.state(); return !s.Uploading && s.Waiting[prioSync] == 0 })
	before := time.Now()
	q.timedOut()
	if s := q.state(); s.State != "busy" || s.Since.Before(before) || s.Until.Sub(s.Since) < time.Minute-time.Second {
		t.Errorf("busy: %+v", s)
	}
	first := q.state().Since
	q.timedOut() // the pause doubles; it began at the first timeout
	if s := q.state(); s.Since != first || s.Until.Sub(s.Since) < 2*time.Minute-time.Second {
		t.Errorf("busy again: %+v (began %v)", s, first)
	}
	q.answered() // an answer ends the pause count, never the start time shown
	if s := q.state(); s.State == "busy" && s.Since.After(s.Until) {
		t.Errorf("busy after an answer: since %v after until %v", s.Since, s.Until)
	}
	q.logf = t.Logf
	q.wentDown(errASRDown)
	if s := q.state(); s.State != "away" || s.Since.IsZero() {
		t.Errorf("away: %+v", s)
	}
	q.cameBack()
	q.answered()
	q.until = time.Time{}
	if s := q.state(); s.State != "up" {
		t.Errorf("back: %+v", s)
	}
}

func TestDataUsage(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, madeDirName), 0o700)
	os.MkdirAll(filepath.Join(dir, workDirName, "w1"), 0o700)
	os.WriteFile(filepath.Join(dir, madeDirName, "a.srt"), make([]byte, 1000), 0o600)
	os.WriteFile(filepath.Join(dir, madeDirName, "a.json"), make([]byte, 24), 0o600)
	os.WriteFile(filepath.Join(dir, workDirName, "w1", "chunk-000.json"), make([]byte, 300), 0o600)
	os.WriteFile(filepath.Join(dir, detectFile), make([]byte, 50), 0o600)
	os.WriteFile(filepath.Join(dir, stateFile), make([]byte, 7), 0o600)
	os.WriteFile(filepath.Join(dir, "other"), make([]byte, 2), 0o600)
	os.MkdirAll(filepath.Join(dir, reportsDirName), 0o700)
	os.WriteFile(filepath.Join(dir, reportsDirName, "52.json"), make([]byte, 40), 0o600)
	os.MkdirAll(filepath.Join(dir, heardDirName), 0o700)
	os.WriteFile(filepath.Join(dir, heardDirName, "a.json"), make([]byte, 60), 0o600)
	all, parts := dataUsage(dir)
	total := all.Bytes
	want := map[string]int64{"Finished subtitles": 1024, "Unfinished subtitles": 300, "Language checks": 50, "Waiting syncs and settings": 7, "This page's history": 0, "Sync reports": 40, "Heard in the last day": 60}
	if len(parts) != len(want) {
		t.Fatalf("parts %+v", parts)
	}
	for _, p := range parts {
		if want[p.Name] != p.Bytes {
			t.Errorf("%s: %d bytes, want %d", p.Name, p.Bytes, want[p.Name])
		}
	}
	if total != 1024+300+50+7+2+40+60 || all.Approx {
		t.Errorf("total %+v", all)
	}
	for _, p := range parts {
		if p.Approx {
			t.Errorf("%s marked approximate", p.Name)
		}
	}
	if all, parts := dataUsage(filepath.Join(dir, "missing")); all.Bytes != 0 || len(parts) != len(want) {
		t.Errorf("missing folder: %+v %+v", all, parts)
	}
	// Each walk has its own budget: a part past it is marked approximate,
	// and the parts after it are still counted in full.
	w := filepath.Join(dir, workDirName, "w2")
	os.MkdirAll(w, 0o700)
	for i := range dataMaxEntries + 10 {
		os.WriteFile(filepath.Join(w, fmt.Sprintf("c%05d", i)), []byte("x"), 0o600)
	}
	all, parts = dataUsage(dir)
	for _, p := range parts {
		switch {
		case p.Name == "Unfinished subtitles" && (!p.Approx || p.Bytes < 300):
			t.Errorf("big part: %+v", p)
		case p.Name != "Unfinished subtitles" && (p.Approx || want[p.Name] != p.Bytes):
			t.Errorf("%s after the big part: %+v", p.Name, p)
		}
	}
	if !all.Approx || all.Bytes == 0 {
		t.Errorf("total of a big folder: %+v", all)
	}
}

// The page's data names files only: no folder, address or token, even when
// a note had them.
func TestStatusDataNoSecrets(t *testing.T) {
	dir := t.TempDir()
	set := readySettings()
	set.Transcribe = true
	a, _ := testApp(t, set, dir)
	a.queue.probe = nil
	lib := a.folders[0].Path
	a.status.addSync(syncEntry{TitleID: 42, File: "Tin Harbor (2016)/Tin Harbor (2016).en.srt", Outcome: "failed",
		Note: "can't read " + lib + "/Tin Harbor (2016)/Tin Harbor (2016).mkv via " + set.ASRURL + " with tok"})
	a.status.addMake(makeEntry{File: "Tin Harbor (2016)/Tin Harbor (2016).mkv", Outcome: "failed", Note: "POST " + a.ha.Base + "/x: refused"})
	b, err := json.Marshal(a.statusData())
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{lib, dir, "whisper.test", a.ha.Base, "Tin Harbor (2016)/", `"tok"`, " tok"} {
		if bytes.Contains(b, []byte(secret)) {
			t.Errorf("status data holds %q: %s", secret, b)
		}
	}
	var d statusData
	json.Unmarshal(b, &d)
	if d.Server.State != "up" || !d.Settings.Sync || !d.Settings.Transcribe || d.Syncs[0].File != "Tin Harbor (2016).en.srt" || len(d.Data.Parts) != 7 {
		t.Errorf("status data %s", b)
	}
	a.set.ASRURL = ""
	if d := a.statusData().(statusData); d.Server.State != "unset" {
		t.Errorf("no address: %+v", d.Server)
	}
}

// While nothing is uploaded, the page itself finds out that the server isn't
// there, as with a wrong address or key, and that it is back.
func TestStatusServerIdle(t *testing.T) {
	a, _ := testApp(t, readySettings(), t.TempDir())
	answer, asked := error(errASRDown), 0
	a.queue.probe = func(context.Context) error { asked++; return answer }
	server := func() statusServer { return a.statusData().(statusData).Server }
	if s := server(); s.State != "away" || s.Since == 0 || s.Key {
		t.Errorf("not there: %+v", s)
	}
	if s := server(); s.State != "away" || asked != 1 {
		t.Errorf("a moment later: %+v, asked %d times", s, asked)
	}
	a.queue.probeEvery = 0
	// At an address HolyArrs lets no plugin reach, the page says that.
	was := a.set.ASRURL
	a.set.ASRURL = "http://192.0.2.5:9000"
	if s := server(); s.State != "away" || !s.Name {
		t.Errorf("an IP address: %+v", s)
	}
	answer = nil
	if s := server(); s.State != "up" || s.Name {
		t.Errorf("an IP address that is reached all the same: %+v", s)
	}
	answer = errASRDown
	if a.set.ASRURL = was; server().Name {
		t.Error("a name needs no name")
	}
	answer = errASRKey
	if s := server(); s.State != "away" || !s.Key {
		t.Errorf("wants a key: %+v", s)
	}
	a.queue.wentDown(errASRDown) // noticed by an upload that has since given up
	answer = nil
	if s := server(); s.State != "up" || s.Key {
		t.Errorf("back: %+v", s)
	}
	// No answer in time may be a server at work for another program: it isn't
	// called away, and one that is away already still is.
	a.queue.probe = func(ctx context.Context) error { <-ctx.Done(); return errASRDown }
	if s := server(); s.State != "silent" || s.Since == 0 {
		t.Errorf("slow: %+v", s)
	}
	a.queue.wentDown(errASRKey)
	if s := server(); s.State != "away" || !s.Key {
		t.Errorf("slow, wanting a key: %+v", s)
	}
	a.queue.probe = func(context.Context) error { asked++; return answer }
	server()
	// An upload's answer says more than the last look, and one under way is
	// not disturbed.
	answer = errASRDown
	server()
	a.queue.probeEvery = time.Hour
	a.queue.answered()
	if s := server(); s.State != "up" {
		t.Errorf("after an upload was answered: %+v", s)
	}
	release, err := a.queue.acquire(context.Background(), prioSync)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	a.queue.probeEvery, asked = 0, 0
	if s := server(); s.State != "up" || s.Doing != "syncing" || asked != 0 {
		t.Errorf("while uploading: %+v, asked %d times", s, asked)
	}
}

// runJob records what each check found.
func TestRunJobRecordsSyncs(t *testing.T) {
	a, _ := testApp(t, readySettings(), t.TempDir())
	fix := SyncFix{OffsetMS: -3310, Breaks: []SyncBreak{{603042, -5700}, {1320500, -9190}}}
	var mu sync.Mutex
	result := error(nil)
	a.check = func(ctx context.Context, c Candidate, loc Located) error {
		mu.Lock()
		defer mu.Unlock()
		o := outcomeOf(ctx)
		if result == nil {
			o.Fix, o.Unconfirmed, o.Synced = fix, 6, true
		}
		return result
	}
	j := Job{EventID: 1, TitleID: 42, Kind: "movie", FileID: 311, Path: "Tin Harbor (2016)/Tin Harbor (2016).en.srt"}
	a.runJob(context.Background(), j)
	mu.Lock()
	result = fmt.Errorf("%w: can't read %s: EOF", errRule, filepath.Join(a.folders[0].Path, "Tin Harbor (2016)/Tin Harbor (2016).en.srt"))
	mu.Unlock()
	a.runJob(context.Background(), j)
	syncs, _ := a.status.recent()
	if len(syncs) != 2 {
		t.Fatalf("recorded %+v", syncs)
	}
	if s := syncs[1]; s.Outcome != "synced" || s.Breaks != 2 || s.Unconfirmed != 6 || s.OffsetMs != -3310 || s.TitleID != 42 || s.File != "Tin Harbor (2016).en.srt" {
		t.Errorf("synced entry %+v", s)
	}
	if s := syncs[0]; s.Outcome != "left alone" || s.Note != "can't read Tin Harbor (2016).en.srt: EOF" {
		t.Errorf("left-alone entry %+v", s)
	}
	// A check cut off by the plugin stopping isn't recorded: it stays queued.
	ctx, cancel := context.WithCancel(context.Background())
	called := false
	a.check = func(context.Context, Candidate, Located) error {
		called = true
		cancel()
		return context.Canceled
	}
	a.runJob(ctx, j)
	if syncs, _ := a.status.recent(); !called || len(syncs) != 2 {
		t.Errorf("a stopped check was recorded (called %t): %+v", called, syncs[0])
	}
	// One stopped by the time limit is, as failed.
	a.check = func(ctx context.Context, c Candidate, loc Located) error {
		<-ctx.Done() // the limit passes while the check runs
		return fmt.Errorf("a window: %w", ctx.Err())
	}
	a.jobTimeout = 3 * time.Hour
	tctx, tcancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer tcancel()
	a.runJob(tctx, j)
	if syncs, _ := a.status.recent(); len(syncs) != 3 || syncs[0].Outcome != "failed" || !strings.Contains(syncs[0].Note, "stopped at the time limit of 3h0m0s") {
		t.Errorf("a time-limit cut-off: %+v", syncs[0])
	}
	// A sync that finished just as the limit passed stays synced.
	a.check = func(ctx context.Context, c Candidate, loc Located) error {
		<-ctx.Done()
		o := outcomeOf(ctx)
		o.Fix, o.Synced = SyncFix{OffsetMS: 900}, true
		return nil
	}
	tctx2, tcancel2 := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer tcancel2()
	a.runJob(tctx2, j)
	if syncs, _ := a.status.recent(); len(syncs) != 4 || syncs[0].Outcome != "synced" || syncs[0].OffsetMs != 900 {
		t.Errorf("a sync done at the limit: %+v", syncs[0])
	}
}

// The subtitle site records each make it writes.
func TestSiteRecordsMakes(t *testing.T) {
	r := newSiteRig(t, 300_000)
	got := make(chan makeEntry, 2)
	r.srv.mu.Lock()
	r.srv.done = func(e makeEntry) { got <- e }
	r.srv.mu.Unlock()
	readMade(t, r.hook.answer(r.hook.push("make", r.req)))
	select {
	case e := <-got:
		if e.Outcome != "written" || e.Cues < 10 || e.Language != r.req.Language || e.File != r.req.Path || e.At == 0 {
			t.Errorf("entry %+v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no make recorded")
	}
	if n, running := r.srv.queued(); n != 0 || running != nil {
		t.Errorf("queue after the make: %d, %+v", n, running)
	}
}

// A subtitle written past a damaged part of the video says so in its row and
// its report.
func TestSiteDamagedVideo(t *testing.T) {
	r := newSiteRig(t, 3_600_000)
	got := make(chan makeEntry, 2)
	r.srv.mu.Lock()
	r.av.broken = [][2]int64{{1_270_000, 1_382_000}}
	r.srv.mk.reports = newReportStore(t.TempDir(), t.Logf)
	r.srv.done = func(e makeEntry) { got <- e }
	r.srv.mu.Unlock()
	readMade(t, r.hook.answer(r.hook.push("make", r.req)))
	const want = "The video is damaged from 21:10 to 23:02, so nothing is written there. Check that it plays there, or get the file again."
	if e := <-got; e.Outcome != "written" || e.Note != want {
		t.Errorf("row %+v, want the note %q", e, want)
	}
	rep, ok := r.srv.mk.reports.getWrite(r.req.FileID, r.req.Language)
	if !ok || rep.Damage != want {
		t.Fatalf("report %+v", rep)
	}
	var unread [][2]int64
	for _, ch := range rep.Chunks {
		unread = append(unread, ch.Unread...)
	}
	if len(unread) != 1 || unread[0] != r.av.broken[0] {
		t.Errorf("unread in the report's pieces: %v, want %v", unread, r.av.broken)
	}
	if s := newScrubber([]string{"tok"}, []string{"http://whisper:9000"}, []string{"/data/movies"})(want); s != want {
		t.Errorf("the page shows %q", s)
	}
}

// A page answer HolyArrs failed to take is sent again; one it refused (4xx)
// is not.
func TestPageAnswerRetry(t *testing.T) {
	var posts atomic.Int32
	fail := atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		if code := fail.Load(); code != 0 && posts.Load() == 1 {
			http.Error(w, `{"error":"try again"}`, int(code))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	ha, _ := newHolyArrs(srv.URL, "tok")
	log := &syncBuf{}
	p := newPageServer(ha, nil, func(f string, a ...any) { fmt.Fprintf(log, f+"\n", a...) })
	p.answerWait = time.Millisecond
	fail.Store(http.StatusServiceUnavailable)
	p.answer(context.Background(), "j1", pageFile{Status: 404})
	if n := posts.Load(); n != 2 || log.String() != "" {
		t.Errorf("after a 503: %d posts; log %q", n, log)
	}
	posts.Store(0)
	fail.Store(http.StatusNotFound)
	p.answer(context.Background(), "j2", pageFile{Status: 404})
	if n := posts.Load(); n != 1 || !strings.Contains(log.String(), "answering a status page ask") {
		t.Errorf("after a 404: %d posts; log %q", n, log)
	}
}
