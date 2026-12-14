package plugin

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// The status page (pages.add). HolyArrs shows it in a sandboxed frame with
// no network of its own and asks the plugin for each file through the pages
// hook. It comes in two forms built from the same pieces in page/:
//
//   - status.html loads status.css and status.js as their own files and then
//     status-data.js every 15 s for the newest status. HolyArrs 1.4.0 and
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
)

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
		`<script src="`+statusJS+`" onerror="whisperFallback()"></script>`)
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

// pagesDecl is what the plugin declares: one page.
var pagesDecl = []map[string]string{{"id": statusPageID, "title": "Whisper Subtitles", "file": statusHTML}}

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

	authWait, firstBackoff, maxBackoff time.Duration
	answerWait                         time.Duration // between answer tries
}

func newPageServer(ha *HolyArrs, status func() any, logf func(string, ...any)) *pageServer {
	return &pageServer{ha: ha, status: status, logf: logf, authWait: time.Minute, firstBackoff: time.Second, maxBackoff: 30 * time.Second, answerWait: 300 * time.Millisecond}
}

// file answers one ask for path.
func (p *pageServer) file(path string) pageFile {
	switch path {
	case statusCSS:
		return pageFile{Status: http.StatusOK, Type: "text/css", Body: statusStyle}
	case statusJS:
		return pageFile{Status: http.StatusOK, Type: typeJS, Body: statusScript}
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
			b, _ := json.Marshal(pagesDecl)
			if err = p.ha.do(ctx, http.MethodPut, pagesHookPath, bytes.NewReader(b), nil); err == nil {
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
					p.logf("HolyArrs refused the status page (%v); approve Add pages for this plugin to see it. Trying again every %s", err, p.authWait)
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
			ans = p.file(ask.Path)
		}
		p.answer(ctx, j.ID, ans)
	}
}

// answer sends one file, trying again on a network or server error: HolyArrs
// waits 10 seconds for it. A 4xx (the ask is gone, or refused) is only
// logged.
func (p *pageServer) answer(ctx context.Context, jobID string, f pageFile) {
	for try := 1; ; try++ {
		err := p.ha.answerHookJob(ctx, pagesHookPath, jobID, f, "")
		if err == nil || ctx.Err() != nil {
			return
		}
		var ae *APIError
		if try >= answerTries || errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500 {
			p.logf("answering a status page ask: %v", err)
			return
		}
		sleepCtx(ctx, p.answerWait)
	}
}
