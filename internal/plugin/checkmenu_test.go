package plugin

import (
	"bytes"
	"context"
	"encoding/json"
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

// menuApp is an app whose HolyArrs knows title 42 (a movie), 43 (a show)
// and 7 (an artist), and counts the title lookups it gets.
func menuApp(t *testing.T, set Settings) (*app, *syncBuf, *atomic.Int32, *time.Time) {
	t.Helper()
	var lookups atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.Method != http.MethodGet {
			http.Error(w, `{"error":"no"}`, http.StatusUnauthorized)
			return
		}
		titles := map[string]string{
			"/api/v1/titles/42": `{"id":42,"kind":"movie","name":"Tin Harbor","ids":{}}`,
			"/api/v1/titles/43": `{"id":43,"kind":"show","name":"Night Ferry"}`,
			"/api/v1/titles/7":  `{"id":7,"kind":"artist","name":"Someone"}`,
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/titles/") && !strings.HasSuffix(r.URL.Path, "/subtitles") {
			lookups.Add(1)
		}
		if b, ok := titles[r.URL.Path]; ok {
			io.WriteString(w, b)
			return
		}
		http.Error(w, `{"error":"no such Title"}`, http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	ha, err := newHolyArrs(srv.URL, "tok")
	if err != nil {
		t.Fatal(err)
	}
	log := &syncBuf{}
	a, err := newApp(t.TempDir(), set, ha, library(t), log)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	a.clock = func() time.Time { return now }
	return a, log, &lookups, &now
}

func TestMenuCheck(t *testing.T) {
	ctx := context.Background()
	a, log, lookups, now := menuApp(t, readySettings())

	if got := a.menuCheck(ctx, 42); got.State != "queued" {
		t.Fatalf("first ask: %+v", got)
	}
	if len(a.st.Pending) != 1 || a.st.Pending[0] != (Job{TitleID: 42, Manual: true}) {
		t.Errorf("queued %+v, want one whole-title check of 42", a.st.Pending)
	}
	if !strings.Contains(log.String(), "title 42 (Tin Harbor): its subtitles are queued for a check from its menu") {
		t.Errorf("log:\n%s", log)
	}
	// Queued: asked again, it is not queued twice, and HolyArrs isn't asked.
	// The 10-minute gap is cleared first, so only the queue says "already".
	delete(a.st.MenuQueued, 42)
	before := lookups.Load()
	if got := a.menuCheck(ctx, 42); got.State != "already" || !strings.Contains(got.Text, "being checked") || len(a.st.Pending) != 1 || lookups.Load() != before {
		t.Errorf("while queued: %+v, %d queued, %d lookups", got, len(a.st.Pending), lookups.Load()-before)
	}
	// Running counts too.
	a.st.Pending = nil
	a.inFlight[Job{TitleID: 42, Manual: true}] = true
	if got := a.menuCheck(ctx, 42); got.State != "already" || !strings.Contains(got.Text, "being checked") {
		t.Errorf("while running: %+v", got)
	}
	delete(a.inFlight, Job{TitleID: 42, Manual: true})
	a.st.MenuQueued[42] = now.UnixMilli()
	// Done, but asked again within 10 minutes: already, with when.
	*now = now.Add(4 * time.Minute)
	if got := a.menuCheck(ctx, 42); got.State != "already" || !strings.Contains(got.Text, "4 minutes ago") || len(a.st.Pending) != 0 {
		t.Errorf("4 minutes later: %+v", got)
	}
	*now = now.Add(7 * time.Minute)
	if got := a.menuCheck(ctx, 42); got.State != "queued" {
		t.Errorf("11 minutes later: %+v", got)
	}
	// A show is checked; an artist, an unknown id and a wrong answer are not.
	if got := a.menuCheck(ctx, 43); got.State != "queued" {
		t.Errorf("show: %+v", got)
	}
	for _, id := range []int64{7, 999} {
		if got := a.menuCheck(ctx, id); got.State != "unknown" {
			t.Errorf("title %d: %+v", id, got)
		}
	}
	if len(a.st.Pending) != 2 {
		t.Errorf("queued %+v", a.st.Pending)
	}
}

// One subtitle of the title waiting, tried again later or being checked says
// nothing of the others: Check now still queues them all.
func TestMenuCheckOneSubtitleQueued(t *testing.T) {
	one := Job{TitleID: 43, FileID: 70, Path: "Show/S01E01.en.srt", SubtitleID: 700, Manual: true}
	later := one
	later.Tries, later.NotBefore = 1, time.Now().Add(time.Hour).UnixMilli()
	event := Job{EventID: 5, TitleID: 43, Kind: "episode", FileID: 71, Path: "Show/S01E02.en.srt"}
	for _, j := range []Job{one, later, event} {
		for _, runs := range []bool{false, true} {
			a, _, _, _ := menuApp(t, readySettings())
			a.st.Pending = []Job{j}
			if runs {
				a.inFlight[j] = true
			}
			if got := a.menuCheck(context.Background(), 43); got.State != "queued" || !slices.Contains(a.st.Pending, Job{TitleID: 43, Manual: true}) {
				t.Errorf("%s, running %t: %+v, queue %v", j, runs, got, a.st.Pending)
			}
		}
	}
}

// At most menuPerHour asks reach HolyArrs in an hour, unknown titles
// included, so a looping page can't keep it or the queue busy.
func TestMenuCheckLimit(t *testing.T) {
	ctx := context.Background()
	a, _, lookups, now := menuApp(t, readySettings())
	for i := range menuPerHour {
		if got := a.menuCheck(ctx, int64(1000+i)); got.State != "unknown" {
			t.Fatalf("ask %d: %+v", i, got)
		}
	}
	if got := a.menuCheck(ctx, 42); got.State != "limited" || !strings.Contains(got.Text, "10 checks were asked for") || lookups.Load() != menuPerHour || len(a.st.Pending) != 0 {
		t.Errorf("over the limit: %+v, %d lookups", got, lookups.Load())
	}
	*now = now.Add(time.Hour)
	if got := a.menuCheck(ctx, 42); got.State != "queued" {
		t.Errorf("an hour later: %+v", got)
	}
}

// Times left from before the clock was put back don't hold up a check until
// they come round again.
func TestMenuCheckClockPutBack(t *testing.T) {
	ctx := context.Background()
	a, _, _, now := menuApp(t, readySettings())
	b, _, bNow := oneRig(t, siteRow())
	for i := range menuPerHour {
		a.st.MenuAsks = append(a.st.MenuAsks, now.Add(time.Duration(5+i)*time.Hour).UnixMilli())
		b.st.MenuAsks = append(b.st.MenuAsks, bNow.Add(time.Duration(5+i)*time.Hour).UnixMilli())
	}
	a.st.MenuQueued = map[int64]int64{42: now.Add(5 * time.Hour).UnixMilli()}
	b.st.MenuSubQueued = map[int64]int64{700: bNow.Add(5 * time.Hour).UnixMilli()}
	if l := b.menuList(ctx, 7); len(l.Rows) != 1 || !l.Rows[0].OK {
		t.Errorf("listed %+v", l)
	}
	if got := a.menuCheck(ctx, 42); got.State != "queued" || len(a.st.MenuAsks) != 1 {
		t.Errorf("title: %+v, asks kept %v", got, a.st.MenuAsks)
	}
	if got := b.menuCheckOne(ctx, 7, 700); got.State != "queued" || len(b.st.MenuAsks) != 1 {
		t.Errorf("one subtitle: %+v, asks kept %v", got, b.st.MenuAsks)
	}
}

func TestMenuCheckOff(t *testing.T) {
	ctx := context.Background()
	set := readySettings()
	set.Sync = false
	a, _, lookups, _ := menuApp(t, set)
	if got := a.menuCheck(ctx, 42); got.State != "off" || lookups.Load() != 0 || len(a.st.Pending) != 0 {
		t.Errorf("sync off: %+v", got)
	}
	set = readySettings()
	set.ASRURL = ""
	a, _, lookups, _ = menuApp(t, set)
	if got := a.menuCheck(ctx, 42); got.State != "off" || lookups.Load() != 0 {
		t.Errorf("no server: %+v", got)
	}
}

// An address that can't be used isn't called missing: the owner did set one.
func TestAddressNotUsable(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct{ url, state, says string }{
		{"", "unset", "Set the Whisper server address"},
		{"whisper.example.lan:9000", "bad", "can't be used"},
	} {
		set, _ := readSettings(env(map[string]string{"ASR_URL": c.url}))
		a, _, _, _ := menuApp(t, set)
		if d := a.statusData().(statusData); d.Server.State != c.state {
			t.Errorf("%q: status page says %q, want %q", c.url, d.Server.State, c.state)
		}
		for _, got := range []checkAnswer{a.menuCheck(ctx, 42), a.menuCheckOne(ctx, 42, 700)} {
			if got.State != "off" || !strings.Contains(got.Text, c.says) {
				t.Errorf("%q: %+v", c.url, got)
			}
		}
	}
	if !strings.Contains(string(statusScript), "s.state === 'bad'") {
		t.Error("status.js says nothing of an address that can't be used")
	}
}

func TestCheckPageFiles(t *testing.T) {
	var asked []int64
	p := newPageServer(nil, func() any { return statusData{} }, t.Logf)
	// Without a check function there is no check page at all.
	for _, f := range []string{checkHTML, checkJS, "check-42.js"} {
		if got := p.ask(context.Background(), f); got.Status != http.StatusNotFound {
			t.Errorf("no check: %s answered %d", f, got.Status)
		}
	}
	if d := p.decl(); len(d) != 1 || d[0].ID != statusPageID || d[0].OnTitles != nil {
		t.Errorf("no check: declared %+v", d)
	}
	p.check = func(_ context.Context, id int64) checkAnswer {
		asked = append(asked, id)
		return checkAnswer{"queued", `</script><b>"x"</b>`}
	}
	d := p.decl()
	if len(d) != 2 || d[1].ID != checkPageID || d[1].File != checkHTML || d[1].Title != "Check this title's subtitles" || fmt.Sprint(d[1].OnTitles) != "[movie show]" {
		t.Errorf("declared %+v", d)
	}
	// HolyArrs lists a plugin's pages sorted by id and the card's Open
	// button takes the first, so the status page's id must sort first.
	ids := []string{d[0].ID, d[1].ID}
	if d[0].ID != statusPageID || !slices.IsSorted(ids) || checkPageID != "title-check" {
		t.Errorf("page ids %v: the status page must sort first", ids)
	}
	if f := p.ask(context.Background(), checkHTML); f.Status != http.StatusOK || f.Type != "text/html" ||
		!bytes.Contains(f.Body, []byte(statusHead)) || !bytes.Contains(f.Body, []byte(`href="status.css"`)) || !bytes.Contains(f.Body, []byte(`src="check.js"`)) ||
		bytes.Contains(f.Body, []byte(statusHeadMark)) || bytes.Contains(f.Body, []byte("check-")) {
		t.Errorf("check.html: %d %s", f.Status, f.Type)
	}
	if f := p.ask(context.Background(), checkJS); f.Status != http.StatusOK || f.Type != "text/javascript" || !bytes.Equal(f.Body, checkScript) {
		t.Errorf("check.js: %d", f.Status)
	}
	f := p.ask(context.Background(), "check-42.js")
	if f.Status != http.StatusOK || f.Type != "text/javascript" || bytes.ContainsAny(f.Body, "<>") {
		t.Fatalf("check-42.js: %d %q", f.Status, f.Body)
	}
	var a checkAnswer
	if s := string(f.Body); !strings.HasPrefix(s, "whisperCheckAnswer(") || json.Unmarshal([]byte(strings.TrimSuffix(strings.TrimPrefix(s, "whisperCheckAnswer("), ");\n")), &a) != nil || a.Text != `</script><b>"x"</b>` {
		t.Errorf("check-42.js read back %+v from %q", a, f.Body)
	}
	// Only a plain id queues anything.
	for _, bad := range []string{"check-0.js", "check-042.js", "check-4a.js", "check--4.js", "check-1234567890123.js", "check-42.js.js", "x/check-42.js", "check-42.JS", "check-.js"} {
		if f := p.ask(context.Background(), bad); f.Status != http.StatusNotFound {
			t.Errorf("%q answered %d", bad, f.Status)
		}
	}
	if fmt.Sprint(asked) != "[42]" {
		t.Errorf("checked %v", asked)
	}
	// After HolyArrs refused on_titles, the page is gone.
	p.noMenu = true
	if f := p.ask(context.Background(), "check-42.js"); f.Status != http.StatusNotFound || len(p.decl()) != 1 {
		t.Errorf("no menu: %d, %+v", f.Status, p.decl())
	}
}

// check.js queues only from a click: check-<id>.js from the Check now
// click, check-<id>-<subtitle>.js from checkOne, which only a row's Check
// click calls. As the page loads it reads only the title's reports and its
// subtitle list, which queue nothing. It renders with textContent.
func TestCheckScriptLoadsOnClick(t *testing.T) {
	s := string(checkScript)
	whole := "setAttribute('src', 'check-' + id + '.js')"
	one := "setAttribute('src', 'check-' + id + '-' + sub + '.js')"
	goClick := strings.Index(s, "$('go').addEventListener('click'")
	if goClick < 0 || strings.Count(s, whole) != 1 || strings.Index(s, whole) < goClick {
		t.Error("check.js must load check-<id>.js only inside the Check now click handler")
	}
	def := strings.Index(s, "function checkOne(")
	if def < 0 || strings.Count(s, one) != 1 || strings.Index(s, one) < def || strings.Count(s, "checkOne(") != 2 ||
		!strings.Contains(s, "b.addEventListener('click', function () { checkOne(r.id, b); });") {
		t.Error("check.js must load check-<id>-<subtitle>.js only from checkOne, called only from a row's click")
	}
	if strings.Count(s, "setAttribute('src'") != 4 || strings.Count(s, "setAttribute('src', 'report-title-'") != 1 ||
		strings.Count(s, "setAttribute('src', 'check-list-'") != 1 {
		t.Error("check.js loads a file it shouldn't")
	}
	for _, risky := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "fetch(", "XMLHttpRequest", "location.href =", ".src"} {
		if strings.Contains(s, risky) {
			t.Errorf("check.js uses %s", risky)
		}
	}
	// The id from the address is a plain number by its pattern, then a
	// positive safe integer, and only that number reaches the file name and
	// the path.
	for _, want := range []string{
		"/[?&]title_id=([1-9][0-9]{0,11})(?:&|$)/",
		"var n = m ? parseInt(m[1], 10) : 0;",
		"var id = Number.isSafeInteger(n) && n > 0 ? n : 0;",
		"s.setAttribute('src', 'check-' + id + '.js');",
		"path: '/api/v1/titles/' + id }",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("check.js lacks %q", want)
		}
	}
	if strings.Contains(s, "m[1] +") || strings.Contains(s, "+ m[1]") || strings.Contains(s, "location.search +") {
		t.Error("check.js puts the address's own text into a URL")
	}
}

// pageDeclRun runs the page server against a HolyArrs that refuses a page
// list holding any of refuse, as a strict decoder does, and returns what
// was declared and logged.
func pageDeclRun(t *testing.T, refuse ...string) (puts []string, log string) {
	t.Helper()
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			puts = append(puts, string(b))
			mu.Unlock()
			for _, f := range refuse {
				if bytes.Contains(b, []byte(`"`+f+`"`)) {
					http.Error(w, `{"error":"not valid: json: unknown field \"`+f+`\""}`, http.StatusBadRequest)
					return
				}
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			time.Sleep(20 * time.Millisecond)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	ha, _ := newHolyArrs(srv.URL, "tok")
	lb := &syncBuf{}
	p := newPageServer(ha, func() any { return statusData{} }, func(f string, a ...any) { fmt.Fprintf(lb, f+"\n", a...) })
	p.check = func(context.Context, int64) checkAnswer { return checkAnswer{} }
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	p.run(ctx)
	mu.Lock()
	defer mu.Unlock()
	return append([]string(nil), puts...), lb.String()
}

const (
	sidebarLeftOut = "declaring it without a sidebar place"
	menuLeftOut    = "Check this title's subtitles is left out"
)

// HolyArrs 1.4.1 and newer take the whole list at once: the status page with
// its place in Activity, and the check page in the title menu.
func TestPageDeclSidebar(t *testing.T) {
	puts, log := pageDeclRun(t)
	if len(puts) != 1 || !strings.Contains(puts[0], `{"id":"status","title":"HolySubtitles","file":"status.html","sidebar":{"section":"activity"}}`) ||
		!strings.Contains(puts[0], `"on_titles":["movie","show"]`) || strings.Count(puts[0], "sidebar") != 1 {
		t.Errorf("declared %q", puts)
	}
	if strings.Contains(log, sidebarLeftOut) || strings.Contains(log, menuLeftOut) {
		t.Errorf("log:\n%s", log)
	}
}

// HolyArrs 1.4.0 reads page lists strictly and has no sidebar field: the
// list goes again without it, keeping the title menu page.
func TestPageDeclHolyArrs140(t *testing.T) {
	puts, log := pageDeclRun(t, "sidebar")
	if len(puts) != 2 || !strings.Contains(puts[0], `"sidebar"`) || strings.Contains(puts[1], "sidebar") ||
		!strings.Contains(puts[1], `"on_titles":["movie","show"]`) || !strings.Contains(puts[1], `"id":"status"`) {
		t.Errorf("declared %q", puts)
	}
	if strings.Count(log, sidebarLeftOut) != 1 || strings.Contains(log, menuLeftOut) {
		t.Errorf("log:\n%s", log)
	}
}

// HolyArrs before 1.4.0 refuses sidebar and on_titles: the plugin drops the
// sidebar place, then the check page, and declares the status page alone,
// logging each once.
func TestPageDeclOldHolyArrs(t *testing.T) {
	puts, log := pageDeclRun(t, "sidebar", "on_titles")
	if len(puts) != 3 || !strings.Contains(puts[0], `"on_titles":["movie","show"]`) || strings.Contains(puts[1], "sidebar") ||
		strings.Contains(puts[2], "check") || strings.Contains(puts[2], "sidebar") || !strings.Contains(puts[2], `"id":"status"`) {
		t.Errorf("declared %q", puts)
	}
	if strings.Count(log, sidebarLeftOut) != 1 || strings.Count(log, menuLeftOut) != 1 {
		t.Errorf("log:\n%s", log)
	}
}

// A restart keeps the 10-minute gap and the hourly count.
func TestMenuCheckSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	a, _, _, now := menuApp(t, readySettings())
	if got := a.menuCheck(ctx, 42); got.State != "queued" {
		t.Fatalf("first ask: %+v", got)
	}
	for i := range menuPerHour - 2 {
		a.menuCheck(ctx, int64(1000+i))
	}
	b, err := newApp(a.dataDir, a.set, a.ha, a.folders, &syncBuf{})
	if err != nil {
		t.Fatal(err)
	}
	b.clock = func() time.Time { return now.Add(2 * time.Minute) }
	b.st.Pending = nil // the check ran
	if got := b.menuCheck(ctx, 42); got.State != "already" || !strings.Contains(got.Text, "2 minutes ago") {
		t.Errorf("after a restart: %+v", got)
	}
	if got := b.menuCheck(ctx, 43); got.State != "queued" {
		t.Errorf("the tenth ask: %+v", got)
	}
	if got := b.menuCheck(ctx, 2000); got.State != "limited" {
		t.Errorf("the eleventh ask after a restart: %+v", got)
	}
}
