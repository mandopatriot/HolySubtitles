package plugin

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The status page (pages.add). HolyArrs shows it in a sandboxed frame with
// no network of its own and asks the plugin for each file through the pages
// hook. It comes in two forms built from the same pieces in page/:
//
//   - status.html loads status.css, report.js and status.js as their own
//     files and then status-data.js every 15 s for the newest status, and
//     report-<subtitle id>.js when a report is opened. HolyArrs 1.4.0 and
//     newer serve plugin page files with Cross-Origin-Resource-Policy
//     cross-origin and Access-Control-Allow-Origin *, so the frame, whose
//     origin is opaque, can load them.
//   - status-inline.html holds its style and script, for older HolyArrs,
//     whose same-origin policy blocks every file the page loads. The status
//     is written into it, and it reloads itself to refresh.
//
// status.html sends the frame to status-inline.html when HolyArrs gives it
// no theme in its address (1.4.0 added both) or status.js fails to load.
const (
	pagesHookPath  = "/api/v1/plugin-hooks/pages"
	statusPageID   = "status"
	statusHTML     = "status.html"
	statusInline   = "status-inline.html"
	statusCSS      = "status.css"
	statusJS       = "status.js"
	statusDataJS   = "status-data.js"
	reportJS       = "report.js" // draws a report (HolyArrs 1.4.0+)
	statusPageMax  = 1 << 20
	statusMark     = "<!--whisper-status-->" // where a page takes the status
	statusHeadMark = "<!--whisper-head-->"
	statusTailMark = "<!--whisper-script-->"
	typeHTML       = "text/html"
	typeJS         = "text/javascript"
)

var (
	//go:embed page/status.html
	statusShell []byte
	//go:embed page/head.js
	statusHead string
	//go:embed page/status.css
	statusStyle []byte
	//go:embed page/status.js
	statusScript []byte
	//go:embed page/report.js
	reportScript []byte
)

// reportAsk and titleReportsAsk are the file names that answer with reports:
// one subtitle's (report-<subtitle id>.js, as whisperReport(report or
// null)) and a title's newest (report-title-<title id>.js, as
// whisperTitleReports([...])). Ids are plain numbers with no leading zero.
var (
	reportAsk       = regexp.MustCompile(`^report-([1-9][0-9]{0,11})\.js$`)
	titleReportsAsk = regexp.MustCompile(`^report-title-([1-9][0-9]{0,11})\.js$`)
	// writeReportAsk is a written subtitle's report, by file and language:
	// report-write-<file id>-<language>.js, as whisperWriteReport(report or
	// null).
	writeReportAsk = regexp.MustCompile(`^report-write-([1-9][0-9]{0,11})-([a-z]{2,3}(?:-[A-Za-z0-9]{2,8})?)\.js$`)
)

// titleReportsMax is how many reports a title's page shows.
const titleReportsMax = 10

// toInline sends the frame to status-inline.html, keeping its address's
// ?theme and # parts.
const toInline = "location.replace('" + statusInline + "' + location.search + location.hash)"

var (
	// statusPage loads its style and script as files (HolyArrs 1.4.0+).
	statusPage = fillShell(
		"<script>"+statusHead+"</script>\n"+
			"<script>if (!window.whisperPage.themed) "+toInline+"; else document.documentElement.className = 'loading';\n"+
			"window.whisperFallback = function () { "+toInline+"; };</script>\n"+
			"<style>.loading body { visibility: hidden; }</style>\n"+
			`<link rel="stylesheet" href="`+statusCSS+`">`,
		`<script src="`+reportJS+`"></script>`+"\n"+`<script src="`+statusJS+`" onerror="whisperFallback()"></script>`)
	// statusInlinePage holds them, for older HolyArrs.
	statusInlinePage = fillShell(
		"<script>"+statusHead+"</script>\n<style>\n"+string(statusStyle)+"</style>",
		"<script>window.whisperInline = true;</script>\n<script>\n"+string(statusScript)+"</script>")
)

// fillShell puts head and tail into the shell; the status mark stays.
func fillShell(head, tail string) []byte {
	s := strings.Replace(string(statusShell), statusHeadMark, head, 1)
	return []byte(strings.Replace(s, statusTailMark, tail, 1))
}

// The "Check this title's subtitles" page, in the menu of each movie and
// show (on_titles, HolyArrs 1.4.0 and newer). A page reaches the plugin only
// by loading one of its files, so its Check now button loads
// check-<title id>.js, and answering that file queues the title (see
// app.menuCheck). Only the click loads it.
//
// HolyArrs lists a plugin's pages by id, and the Add-ons card's Open button
// takes the first (HolyArrs/HolyArrs#2491), so this page's id sorts after
// the status page's: Open shows the status. It was "check" until 1.7.1.
const (
	checkPageID    = "title-check"
	checkPageTitle = "Check this title's subtitles"
	checkHTML      = "check.html"
	checkJS        = "check.js"
)

// checkAsk is the one file name that queues a title: its id, a plain
// number with no leading zero.
var checkAsk = regexp.MustCompile(`^check-([1-9][0-9]{0,11})\.js$`)

var (
	//go:embed page/check.html
	checkShell []byte
	//go:embed page/check.js
	checkScript []byte
	// checkPage loads status.css, report.js and check.js as files, and
	// report-title-<title id>.js: HolyArrs offers the page only from 1.4.0,
	// which lets it.
	checkPage = []byte(strings.Replace(string(checkShell), statusHeadMark,
		"<script>"+statusHead+"</script>\n"+
			"<script>document.documentElement.className = 'loading';</script>\n"+
			"<style>.loading body { visibility: hidden; }</style>\n"+
			`<link rel="stylesheet" href="`+statusCSS+`">`+"\n"+`<script src="`+reportJS+`"></script>`, 1))
)

// checkAnswer is what the page shows after Check now. State is "queued",
// "already", "limited", "off" or "unknown".
type checkAnswer struct {
	State string `json:"state"`
	Text  string `json:"text"`
}

// pageDecl is one page the plugin declares.
type pageDecl struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	File     string   `json:"file"`
	OnTitles []string `json:"on_titles,omitempty"`
	// Sidebar is where the page goes if the owner pins it (HolyArrs 1.4.1
	// and newer).
	Sidebar *pageSidebar `json:"sidebar,omitempty"`
}

// pageSidebar is a suggested place in HolyArrs's sidebar: one of its own
// sections (top, library, yours, activity, system). Without a weight the
// page goes last in it.
type pageSidebar struct {
	Section string `json:"section"`
}

// statusSidebar puts a pinned status page in Activity, after HolyArrs's own
// Downloads and History.
var statusSidebar = &pageSidebar{Section: "activity"}

// pageFile is a page file's answer; Body goes out as base64.
type pageFile struct {
	Status int    `json:"status"`
	Type   string `json:"type,omitempty"`
	Body   []byte `json:"body,omitempty"`
}

// pageServer answers the pages hook.
type pageServer struct {
	ha     *HolyArrs
	status func() any // the status page's data
	logf   func(string, ...any)
	// check queues a title from its menu; nil leaves the check page out.
	check func(ctx context.Context, titleID int64) checkAnswer
	// checkList and checkOne list a title's subtitles and queue one alone
	// (checkone.go); nil answers none.
	checkList func(ctx context.Context, titleID int64) checkList
	checkOne  func(ctx context.Context, titleID, subtitleID int64) checkAnswer
	// reports gives the reports pages ask for; nil answers none.
	reports *reportStore
	// label names a report's video (titlelabel.go); nil names none.
	label func(ctx context.Context, titleID, fileID int64, file, folder string) string
	// refresh acts from the refresh list; nil answers none.
	refresh func(ctx context.Context, key string) refreshAnswer
	// noMenu is set once HolyArrs refused on_titles (before 1.4.0): the
	// check page is then left out until the plugin starts again.
	noMenu bool
	// noSidebar is set once HolyArrs refused the sidebar place (before
	// 1.4.1, which reads page lists strictly): the pages are then declared
	// without it until the plugin starts again.
	noSidebar bool

	authWait, firstBackoff, maxBackoff time.Duration
	answerWait                         time.Duration // between answer tries
}

func newPageServer(ha *HolyArrs, status func() any, logf func(string, ...any)) *pageServer {
	return &pageServer{ha: ha, status: status, logf: logf, authWait: time.Minute, firstBackoff: time.Second, maxBackoff: 30 * time.Second, answerWait: 300 * time.Millisecond}
}

// decl is the list of pages to declare.
func (p *pageServer) decl() []pageDecl {
	ps := []pageDecl{{ID: statusPageID, Title: "HolySubtitles", File: statusHTML}}
	if !p.noSidebar {
		ps[0].Sidebar = statusSidebar
	}
	if p.menu() {
		ps = append(ps, pageDecl{ID: checkPageID, Title: checkPageTitle, File: checkHTML, OnTitles: []string{"movie", "show"}})
	}
	return ps
}

// menu says whether the check page is offered.
func (p *pageServer) menu() bool { return p.check != nil && !p.noMenu }

// ask answers one ask for path: the check of a title, or a file.
func (p *pageServer) ask(ctx context.Context, path string) pageFile {
	if r := p.report(ctx, path); r != nil {
		return *r
	}
	if r := p.refreshFile(ctx, path); r != nil {
		return *r
	}
	if r := p.checkOneFile(ctx, path); r != nil {
		return *r
	}
	m := checkAsk.FindStringSubmatch(path)
	if m == nil {
		return p.file(path)
	}
	if !p.menu() {
		return pageFile{Status: http.StatusNotFound}
	}
	id, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return pageFile{Status: http.StatusNotFound}
	}
	b, _ := json.Marshal(p.check(ctx, id))
	return pageFile{Status: http.StatusOK, Type: typeJS, Body: append(append([]byte("whisperCheckAnswer("), b...), ");\n"...)}
}

// report answers an ask for a report file, or nil when path isn't one.
// json.Marshal escapes <, >, & and the line separators, so a line's text
// can't end the script.
func (p *pageServer) report(ctx context.Context, path string) *pageFile {
	// Names are read within labelWait, as for the status page: a slow
	// HolyArrs leaves the report unnamed rather than unanswered.
	ctx, cancel := context.WithTimeout(ctx, labelWait)
	defer cancel()
	named := func(r *syncReport) {
		if p.label != nil && ctx.Err() == nil {
			r.Label = p.label(ctx, r.TitleID, r.FileID, r.File, r.Folder)
		}
	}
	var body []byte
	if m := reportAsk.FindStringSubmatch(path); m != nil {
		var rep any // null when there is none
		if id, err := strconv.ParseInt(m[1], 10, 64); err == nil && p.reports != nil {
			if r, ok := p.reports.get(id); ok {
				named(r)
				rep = r
			}
		}
		b, _ := json.Marshal(rep)
		body = append(append(append(append([]byte("whisperReport("), b...), ", "...), m[1]...), ");\n"...)
	} else if m := writeReportAsk.FindStringSubmatch(path); m != nil {
		var rep any
		if id, err := strconv.ParseInt(m[1], 10, 64); err == nil && p.reports != nil {
			if r, ok := p.reports.getWrite(id, m[2]); ok {
				if p.label != nil && ctx.Err() == nil {
					r.Label = p.label(ctx, r.TitleID, r.FileID, r.File, r.Folder)
				}
				rep = r
			}
		}
		b, _ := json.Marshal(rep)
		key, _ := json.Marshal(m[1] + "/" + m[2])
		body = append(append(append(append([]byte("whisperWriteReport("), b...), ", "...), key...), ");\n"...)
	} else if m := titleReportsAsk.FindStringSubmatch(path); m != nil {
		reps := []*syncReport{}
		if id, err := strconv.ParseInt(m[1], 10, 64); err == nil && p.reports != nil {
			reps = p.reports.forTitle(id, titleReportsMax)
			for _, r := range reps {
				named(r)
			}
		}
		b, _ := json.Marshal(reps)
		body = append(append([]byte("whisperTitleReports("), b...), ");\n"...)
	} else {
		return nil
	}
	return &pageFile{Status: http.StatusOK, Type: typeJS, Body: body}
}

// file answers one ask for path.
func (p *pageServer) file(path string) pageFile {
	switch path {
	case checkHTML, checkJS:
		switch {
		case !p.menu():
			return pageFile{Status: http.StatusNotFound}
		case path == checkJS:
			return pageFile{Status: http.StatusOK, Type: typeJS, Body: checkScript}
		}
		return pageFile{Status: http.StatusOK, Type: typeHTML, Body: checkPage}
	case statusCSS:
		return pageFile{Status: http.StatusOK, Type: "text/css", Body: statusStyle}
	case statusJS:
		return pageFile{Status: http.StatusOK, Type: typeJS, Body: statusScript}
	case reportJS:
		return pageFile{Status: http.StatusOK, Type: typeJS, Body: reportScript}
	case statusHTML, statusInline, statusDataJS:
	default:
		return pageFile{Status: http.StatusNotFound}
	}
	// json.Marshal escapes <, >, &, U+2028 and U+2029, so the data can't end
	// the script or break the line it is on.
	b, err := json.Marshal(p.status())
	if err == nil && len(b) > statusPageMax {
		err = fmt.Errorf("the status is %d bytes, over %d", len(b), statusPageMax)
	}
	if err != nil {
		p.logf("status page: %v", err)
		return pageFile{Status: http.StatusInternalServerError}
	}
	switch path {
	case statusDataJS:
		return pageFile{Status: http.StatusOK, Type: typeJS, Body: append(append([]byte("whisperStatusArrived("), b...), ");\n"...)}
	case statusInline:
		return pageFile{Status: http.StatusOK, Type: typeHTML, Body: withStatus(statusInlinePage, b)}
	}
	return pageFile{Status: http.StatusOK, Type: typeHTML, Body: withStatus(statusPage, b)}
}

// withStatus writes the status b into page.
func withStatus(page, b []byte) []byte {
	data := append(append([]byte("<script>window.whisperStatus = "), b...), ";</script>"...)
	return bytes.Replace(page, []byte(statusMark), data, 1)
}

// run declares the page and answers asks until ctx ends. Without pages.add
// approved, HolyArrs refuses both; it is tried again every authWait.
func (p *pageServer) run(ctx context.Context) {
	declared, refused := false, false
	backoff := p.firstBackoff
	for ctx.Err() == nil {
		var err error
		if !declared {
			b, _ := json.Marshal(p.decl())
			err = p.ha.do(ctx, http.MethodPut, pagesHookPath, bytes.NewReader(b), nil)
			var ae *APIError
			refusedList := err != nil && errors.As(err, &ae) && ae.Status == http.StatusBadRequest
			if refusedList && !p.noSidebar {
				// HolyArrs before 1.4.1 knows no sidebar field and refuses
				// the whole list (1.4.0: not valid: json: unknown field
				// "sidebar"); pinning came with that field. Dropped on any
				// refusal, first: a page without its place still works.
				p.logf("HolyArrs refused the page list (%v); declaring it without a sidebar place, which HolyArrs before 1.4.1 doesn't take", err)
				p.noSidebar = true
				continue
			}
			if refusedList && p.menu() {
				// HolyArrs before 1.4.0 refuses on_titles; it also blocks
				// the files that page loads, so it goes, not just its menu.
				p.logf("HolyArrs takes no title menu pages before 1.4.0 (%v); Check this title's subtitles is left out", err)
				p.noMenu = true
				continue
			}
			if err == nil {
				declared = true
			}
		}
		var j hookJob
		var ok bool
		if err == nil {
			j, ok, err = p.ha.nextHookJob(ctx, pagesHookPath, "status page")
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			var ae *APIError
			if errors.As(err, &ae) && (ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden) {
				if !refused {
					p.logf("HolyArrs refused the status page (%v); select Approve new access on the plugin's card to see it. Trying again every %s", err, p.authWait)
					refused = true
				}
				declared = false
				sleepCtx(ctx, p.authWait)
				continue
			}
			p.logf("asking HolyArrs for status page files: %v; trying again in %s", err, backoff)
			sleepCtx(ctx, backoff)
			backoff = min(backoff*2, p.maxBackoff)
			continue
		}
		if refused {
			p.logf("HolyArrs accepts the status page again")
		}
		backoff, refused = p.firstBackoff, false
		if !ok {
			continue
		}
		var ask struct {
			Path string `json:"path"`
		}
		ans := pageFile{Status: http.StatusNotFound}
		if j.Op == "file" && json.Unmarshal(j.Payload, &ask) == nil {
			if guarded(p.logf, func() error { ans = p.ask(ctx, ask.Path); return nil }) != nil {
				ans = pageFile{Status: http.StatusInternalServerError}
			}
		}
		p.answer(ctx, j.ID, ans)
	}
}

// answer sends one file, trying again on a network or server error: HolyArrs
// waits 10 seconds for it. A 4xx (the ask is gone, or refused) but a 429 is
// only logged.
func (p *pageServer) answer(ctx context.Context, jobID string, f pageFile) {
	for try := 1; ; try++ {
		err := p.ha.answerHookJob(ctx, pagesHookPath, jobID, f, "")
		if err == nil || ctx.Err() != nil {
			return
		}
		var ae *APIError
		if try >= answerTries || errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500 && ae.Status != http.StatusTooManyRequests {
			p.logf("answering a status page ask: %v", err)
			return
		}
		sleepCtx(ctx, p.answerWait)
	}
}
