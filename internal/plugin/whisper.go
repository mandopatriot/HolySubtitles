package plugin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// The Whisper Pro ASR call, as probed on 2026-11-25 (version 1.5.1). Word
// timings are asked for; engines that give them (Faster-Whisper based, and
// PARAKEET) add "words" to each segment, while INTEL-WHISPER answers with
// segments only. The "text" field holds an SRT with an injected "Made with
// Whisper Pro ASR" cue, so it is never read. The audio track's language is
// sent when the track is tagged (asrQueryFor), which skips Whisper's
// language detection: on a near-silent window that detection hung the
// server.
//
// vad_filter asks the server to skip silence before decoding (Whisper Pro
// ASR runs Silero VAD). The plugin can't find silence itself without
// decoding the audio, so this is how silent stretches are skipped. It is a
// best effort: a server that refuses it gets the request again without it,
// and none of it from then on (Whisper.noVAD).
const asrQuery = "output=json&task=transcribe&encode=true&vad_filter=true&word_timestamps=true"

// noCleanQuery is added to sync uploads: no vocal isolation. Whisper Pro
// ASR isolates vocals with UVR when the owner set
// ENABLE_VOCAL_SEPARATION=true, which adds about 8 to 9 s to each 90 s
// window, roughly three times a sync check's time, and a sync only needs
// to place the speech. Subtitles written from the audio don't send it, so
// they follow the server's setting.
const noCleanQuery = "&clean_audio=false"

// asrQueryFor adds language=lang (a two- or three-letter code from
// media.BaseLanguage) when it is set, and leaves out vad_filter when vad
// is false.
func asrQueryFor(lang string, vad bool) string {
	q := asrQuery
	if !vad {
		q = strings.Replace(q, "&vad_filter=true", "", 1)
	}
	if lang != "" {
		q += "&language=" + lang
	}
	return q
}

// validLang is what asrQueryFor accepts: lower-case letters only.
func validLang(lang string) bool {
	if len(lang) < 2 || len(lang) > 3 {
		return false
	}
	for _, r := range lang {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return true
}

// Limits on a Whisper answer.
const (
	maxASRBody     = 16 << 20
	maxSegments    = 20_000
	maxSegmentText = 4 << 10
	maxWords       = 200_000 // in one answer
	maxWordText    = 256
	asrRetryWait   = 15 * time.Second
	// asrUploadTimeout is one window's whole call, sending and queue
	// included: a little less than the 10 minutes HolyArrs's proxy gives a
	// connection, and 20 times
	// the usual 15 to 30 s for 90 s of audio. A near-silent window once hung
	// the server in language detection; a call over this is not retried.
	asrUploadTimeout = 9*time.Minute + 40*time.Second
	// asrIdle is how long a connection without a request is kept. uvicorn, which
	// HolyWhisper and others run on, closes one after 5 s, and a request sent at
	// that very moment is lost: an upload goes out again only after asrRetryWait, a
	// language check's not at all, and a video read from the server's own library
	// folders is uploaded from there on.
	asrIdle = 4 * time.Second
	// asrChunkTimeout is one transcription chunk's call: up to 2 min of
	// audio, which INTEL-WHISPER decodes in about 15 s.
	asrChunkTimeout = asrUploadTimeout
	// asrDetectTimeout is one language check's call: 90 s of audio, which
	// takes seconds. A check is a best effort and holds the one upload slot,
	// so it gets far less than an upload.
	asrDetectTimeout = 3 * time.Minute
)

// Whisper calls the owner's Whisper Pro ASR server through the plugin's
// proxy (HTTP_PROXY), which lets the owner host and its port through.
type Whisper struct {
	Base      string // asr_url, such as http://whisper.example.lan:9000
	HTTP      *http.Client
	RetryWait time.Duration
	key       string // withKey's, to hide it in said
	// Logf, when set, logs an upload sent again after a dropped connection,
	// named by uploadName(ctx).
	Logf func(string, ...any)
	// noClean is set once the server refused clean_audio=false and took the
	// same request without it: it isn't sent again until restart.
	noClean atomic.Bool
	// noVAD is set once the server refused vad_filter and took the same
	// request without it: it is not sent again until the plugin restarts.
	noVAD atomic.Bool
	// noDetect is set once the server named a language with no confidence
	// (subgen): untagged tracks can't be checked with it, so nothing more
	// is sent to /detect-language until the plugin restarts.
	noDetect atomic.Bool
	// library is set with library_paths: windows the server reads itself.
	library *pathLibrary
	// busyMax replaces busyWaitMax in tests, and detectLimit asrDetectTimeout.
	busyMax, detectLimit time.Duration
}

type uploadKey struct{}

// withUploadName names the upload made with ctx in the log, such as a
// sync window or a make chunk.
func withUploadName(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, uploadKey{}, name)
}

func uploadName(ctx context.Context) string {
	if s, _ := ctx.Value(uploadKey{}).(string); s != "" {
		return s
	}
	return "an upload"
}

func newWhisper(base string) *Whisper {
	return &Whisper{Base: base, RetryWait: asrRetryWait,
		HTTP: &http.Client{Timeout: asrUploadTimeout, Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, IdleConnTimeout: asrIdle},
			// Followed, an upload would arrive as a GET without its audio.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// redirected says where resp points when the server's address redirects, such
// as http to https at a reverse proxy, and "" when it doesn't.
func redirected(resp *http.Response) string {
	to, err := resp.Location()
	if err != nil || resp.StatusCode/100 != 3 {
		return ""
	}
	if q := resp.Request; q != nil && q.URL != nil && to.Scheme == q.URL.Scheme && to.Host == q.URL.Host {
		return "redirects to another page at the same address, such as a login; set an address that reaches the Whisper server itself"
	}
	return fmt.Sprintf("redirects to %s://%s; set the address it really has as the Whisper server address", to.Scheme, to.Host)
}

// withKey makes every call to the server carry key (api_key) as X-API-Key,
// which Whisper Pro ASR checks when its API_KEY is set and other servers
// ignore; "" leaves w as it is. A redirect to another address doesn't get it.
func (w *Whisper) withKey(key string) *Whisper {
	if w.key = key; key != "" {
		w.HTTP.Transport = keyTransport{next: w.HTTP.Transport, base: w.Base, key: key}
	}
	return w
}

// said is a server's answer as an error gives it: 300 bytes at most, without
// the key, which a server can repeat. Errors go to the log, the page and
// HolyArrs.
func (w *Whisper) said(answer string) string {
	if w.key != "" {
		answer = strings.ReplaceAll(answer, w.key, "[hidden]")
	}
	answer = strings.TrimSpace(answer)
	return strings.ToValidUTF8(answer[:min(len(answer), 300)], "") // not half a letter at the cut
}

type keyTransport struct {
	next      http.RoundTripper
	base, key string
}

func (t keyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasPrefix(r.URL.String(), t.base+"/") {
		r = r.Clone(r.Context())
		r.Header.Set("X-API-Key", t.key)
	}
	return t.next.RoundTrip(r)
}

// Segment is one stretch of speech, in seconds from the start of the upload.
type Segment struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
	Words []Word  `json:"words"` // only from engines that give word timings
	// NoSpeechProb and AvgLogprob are Whisper's own confidence, when the
	// engine sends them (nil otherwise). Only transcription reads them.
	NoSpeechProb *float64 `json:"no_speech_prob"`
	AvgLogprob   *float64 `json:"avg_logprob"`
	// WordTiming is how this segment's words were timed ("dtw", "asr" or
	// "align"),
	// sent per segment only in a "mixed" answer; "" otherwise. It is read
	// from RawTiming leniently, so a wrong type never refuses the answer.
	WordTiming string          `json:"-"`
	RawTiming  json.RawMessage `json:"word_timing,omitempty"`
}

// Word is one word's timing within a segment, in seconds from the start of
// the upload.
type Word struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Word  string  `json:"word"`
	// Score is WhisperX's alignment score, sent in place of probability
	// by servers that pass WhisperX's words on as they are.
	Score *float64 `json:"score,omitempty"`
}

// Transcript is what Whisper heard in one window.
type Transcript struct {
	Language    string  // detected, such as en
	Probability float64 // of that language, 0 to 1
	Duration    float64 // seconds of audio Whisper decoded
	Segments    []Segment
	Overruns    int  // segments dropped for running past the end of the audio
	Words       bool // the segments carry word timings
	// How the server says it timed the words (word_timing: "dtw", "asr",
	// "align", or "mixed" with each segment's own in Segment.WordTiming), and how much of DTW's early lead it already added back
	// (word_lead_corrected_sec); nil when not sent. decideWordTiming reads
	// them. Word times are kept as the server sent them.
	WordTiming *string  `json:",omitempty"`
	LeadDone   *float64 `json:",omitempty"`
	// LeadLeft is how early DTW words still run by the server's own account
	// (word_lead_remaining_sec, from a later HolyWhisper on); nil when not sent.
	LeadLeft *float64 `json:",omitempty"`
	// Subgen marks an answer in subgen's shape (subgenShape). Its phrase
	// times are closer to the speech than other servers' phrases, so sync
	// takes a smaller minimum shift from it (fitMinShiftSubgenMs).
	Subgen bool `json:",omitempty"`
}

// overrunSlackSec is how far past the audio a segment may end and still be
// kept. Whisper's last segment in a window often ends about 30 s past the
// audio (its decoding window), such as 88 to 117.98 in 90 s; that segment's
// timing is unreliable, so it is dropped and the rest kept.
const overrunSlackSec = 5

// ErrASR marks an answer the plugin can't use; the subtitle is left alone.
var ErrASR = errors.New("whisper")

// errASRTimeout is an upload that got no answer within the time limit. It
// is never retried: the server may still be working on it, or be stuck.
var errASRTimeout = fmt.Errorf("%w: no answer within the upload time limit", ErrASR)

// errASRBusy is errASRTimeout for a server that turned the upload away because
// it is busy, so what was sent isn't what holds it up.
var errASRBusy = fmt.Errorf("%w", errASRTimeout)

// errASRDown is a server that can't be reached: a refused connection, a
// name that does not resolve, or a 502, 503 or 504 from a proxy in front of
// it. Uploads wait until GET /asr answers again (asrQueue.send) instead of
// failing.
var errASRDown = fmt.Errorf("%w: the server can't be reached", ErrASR)

// errASRQueued is errASRBusy for a server whose /status shows it at work for
// another program. The next upload may go out at once, to stand in its queue.
var errASRQueued = fmt.Errorf("%w", errASRBusy)

// errASRGateway is a 429, 502, 503 or 504 from a proxy in front of the server.
// It is errASRDown, unless GET /asr answers at once: then the server is up
// but busy, and the upload counts as errASRBusy (asrQueue.send).
var errASRGateway error = gatewayError{}

type gatewayError struct{}

func (gatewayError) Error() string   { return "whisper: a proxy in front of the server answered" }
func (gatewayError) Is(t error) bool { return t == errASRDown || t == ErrASR }

// errASRLost is a connection lost during an upload (reset, EOF), and
// errASRForbidden a 403. Through HolyArrs's proxy a stopped server looks
// like either: the proxy can't connect, answers 403 with an empty body and
// closes. After one, GET /asr is tried (asrQueue.send): if it fails too, the
// server is away. errASRKey, a 401, is a server that wants an API key: it
// goes the same way, so uploads wait instead of failing one by one. Its text
// has no colon after "key": HolyArrs's log hides the word after one.
var (
	errASRKey       error = markErr("whisper: 401 Unauthorized, the server wants an API key. Set Whisper API key to its API_KEY, or check the one set")
	errASRLost      error = markErr("whisper: the connection was lost")
	errASRForbidden error = markErr("whisper: 403 Forbidden")
)

// errASRFailed is an upload the server failed on twice with a 5xx of its
// own (not a proxy's 502, 503 or 504), or once after a dropped connection, or
// that went away after asrAwayMax times: the window is lost, as to a
// connection that drops twice, so a check short of windows because of it is
// tried again.
var errASRFailed error = markErr("whisper: the server failed on the upload")

// serverFailed says whether err is the server's own 5xx answer, or a 200
// that says it failed (subgen), and which status it came with.
func serverFailed(err error) (int, bool) {
	var se statusError
	if errors.As(err, &se) && se.code >= 500 && se.code <= 599 {
		return se.code, true
	}
	var fa failedAnswer
	if errors.As(err, &fa) {
		return http.StatusOK, true
	}
	return 0, false
}

// failedAnswer is a 200 whose body says the server failed on the upload:
// subgen answers {"status": "error", "message": ...} with 200. It counts as
// the server's own failure: sent once more, then the window is lost.
type failedAnswer struct{ msg string }

func (e failedAnswer) Error() string   { return e.msg }
func (e failedAnswer) Is(t error) bool { return t == ErrASR }

// answerStatus reads a 200 that carries a failure instead of a transcript:
// subgen's {"status": "error" or "timeout", "message": ...}. nil when body
// is anything else, which parseTranscript then reads.
func (w *Whisper) answerStatus(body []byte) error {
	var a struct {
		Status   string          `json:"status"`
		Message  string          `json:"message"`
		Segments json.RawMessage `json:"segments"`
	}
	if json.Unmarshal(body, &a) != nil || a.Segments != nil {
		return nil
	}
	msg := w.said(a.Message)
	switch strings.ToLower(a.Status) {
	case "timeout":
		return fmt.Errorf("%w: %s said it timed out: %s", errASRTimeout, w.Base, msg)
	case "error":
		return failedAnswer{fmt.Sprintf("whisper: %s answered 200 with status error: %s", w.Base, msg)}
	}
	return nil
}

type markErr string

func (e markErr) Error() string   { return string(e) }
func (e markErr) Is(t error) bool { return t == ErrASR }

// isUnreachable says whether err happened before the server took the
// upload: dialling the server or the proxy, or looking up its name.
func isUnreachable(err error) bool {
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return true
	}
	var op *net.OpError
	return errors.As(err, &op) && (op.Op == "dial" || op.Op == "proxyconnect")
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func (w *Whisper) logf(f string, a ...any) {
	if w.Logf != nil {
		w.Logf(f, a...)
	}
}

// subgenGet is what subgen answers GET /asr with, 200 and a list holding
// "You accessed this request incorrectly via a GET request. See ...".
const subgenGet = "incorrectly via a get request"

// Ready checks GET /asr, which answers "ready" (Whisper Pro ASR), 405
// allowing POST (whisper-asr-webservice), or subgen's note that it takes
// POST only.
func (w *Whisper) Ready(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.Base+"/asr", nil)
	if err != nil {
		return err
	}
	resp, err := w.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %s is not reachable: %v", ErrASR, w.Base, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	// whisper-asr-webservice answers GET /asr with 405, allowing POST only.
	if resp.StatusCode == http.StatusMethodNotAllowed && strings.Contains(strings.ToUpper(resp.Header.Get("Allow")), "POST") {
		return nil
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return fmt.Errorf("%w (%s)", errASRKey, w.Base)
	}
	if to := redirected(resp); to != "" {
		return fmt.Errorf("%w: %s %s", ErrASR, w.Base, to)
	}
	low := strings.ToLower(string(b))
	if resp.StatusCode != http.StatusOK || !strings.Contains(low, "ready") && !strings.Contains(low, subgenGet) {
		return fmt.Errorf("%w: %s/asr answered %d %q", ErrASR, w.Base, resp.StatusCode, w.said(string(b)))
	}
	return nil
}

// Transcribe uploads the audio file at path and reads the segments; lang is
// the audio track's language ("" when the track is untagged). A server that
// can't be reached is errASRDown, and one that took the upload and gave no
// answer in time is errASRTimeout, both returned at once. A connection lost
// during the upload is tried once more after RetryWait; any other failure is
// returned at once.
//
// Transcribe is for sync: it asks for no vocal isolation (noCleanQuery).
func (w *Whisper) Transcribe(ctx context.Context, path, lang string) (Transcript, error) {
	return w.transcribe(ctx, w.HTTP, path, lang, true)
}

// TranscribeChunk is Transcribe for a transcription chunk, with its longer
// time limit (asrChunkTimeout). The language is required.
func (w *Whisper) TranscribeChunk(ctx context.Context, path, lang string) (Transcript, error) {
	if lang == "" {
		return Transcript{}, fmt.Errorf("%w: a transcription needs the audio's language", ErrASR)
	}
	c := *w.HTTP
	c.Timeout = asrChunkTimeout
	return w.transcribe(ctx, &c, path, lang, false)
}

// transcribe sends the upload, and sends it again after a server failure
// or a dropped connection; sync asks for no vocal isolation.
func (w *Whisper) transcribe(ctx context.Context, hc *http.Client, path, lang string, sync bool) (Transcript, error) {
	if lang != "" && !validLang(lang) {
		return Transcript{}, fmt.Errorf("%w: language %q is not a language code", ErrASR, lang)
	}
	ctx = withBusyStart(ctx) // every try below shares one busy-wait cap
	tr, retry, err := w.sendVAD(ctx, hc, path, lang, sync)
	if code, ok := serverFailed(err); ok {
		// The server took the upload and failed on it (a crashed worker
		// answers 500): sent once more after RetryWait, and a second
		// failure counts as a lost window, never as one that heard nothing.
		w.logf("%s: Whisper answered %d (%v); sending it again in %s", uploadName(ctx), code, err, w.RetryWait)
		select {
		case <-ctx.Done():
			return Transcript{}, ctx.Err()
		case <-time.After(w.RetryWait):
		}
		tr, _, err = w.sendVAD(ctx, hc, path, lang, sync)
		if code, ok := serverFailed(err); ok {
			w.logf("%s: sent again, Whisper answered %d too", uploadName(ctx), code)
			return Transcript{}, fmt.Errorf("%w twice (%v)", errASRFailed, err)
		}
		if err != nil && ctx.Err() == nil {
			w.logf("%s: sent again, it failed: %v", uploadName(ctx), err)
		}
		return tr, err
	}
	if err == nil || !retry {
		return tr, err
	}
	w.logf("%s: the connection to Whisper dropped (%v); sending it again in %s", uploadName(ctx), err, w.RetryWait)
	select {
	case <-ctx.Done():
		return Transcript{}, ctx.Err()
	case <-time.After(w.RetryWait):
	}
	tr, _, err = w.sendVAD(ctx, hc, path, lang, sync)
	if err != nil && ctx.Err() == nil {
		w.logf("%s: sent again, it failed too: %v", uploadName(ctx), err)
	}
	if _, ok := serverFailed(err); ok {
		// A server that fell over on the upload and is still starting.
		return Transcript{}, fmt.Errorf("%w (%v)", errASRFailed, err)
	}
	return tr, err
}

// sendVAD sends the upload once, with vad_filter, and for sync with
// clean_audio=false, unless the server refused them before. A refusal (400
// or 422) gets the same request without clean_audio, then without
// vad_filter too; one that is taken that way isn't sent again to this
// server until restart. retry says whether the connection dropped.
func (w *Whisper) sendVAD(ctx context.Context, hc *http.Client, path, lang string, sync bool) (Transcript, bool, error) {
	vad, clean := !w.noVAD.Load(), sync && !w.noClean.Load()
	tr, retry, err := w.transcribeOnce(ctx, hc, path, nil, lang, vad, clean)
	if !refusedOption(err) {
		return tr, retry, err
	}
	if clean {
		// The server may not know clean_audio: the same request without it.
		tr, retry, err = w.transcribeOnce(ctx, hc, path, nil, lang, vad, false)
		if err == nil && !w.noClean.Swap(true) {
			w.logf("Whisper server %s refused clean_audio=false but took the request without it; sync uploads follow the server's own vocal isolation setting, until the plugin restarts", w.Base)
		}
		if !refusedOption(err) {
			return tr, retry, err
		}
	}
	if !vad {
		return tr, retry, err
	}
	// The server may not know vad_filter: the same request without it.
	tr, retry, err = w.transcribeOnce(ctx, hc, path, nil, lang, false, false)
	if err == nil && !w.noVAD.Swap(true) {
		w.logf("Whisper server %s refused vad_filter but took the request without it; silence is no longer skipped before decoding, until the plugin restarts", w.Base)
	}
	return tr, retry, err
}

// refusedOption says whether err is the server refusing the request as
// asked (400 or 422), which an option it doesn't know can cause.
func refusedOption(err error) bool {
	var se statusError
	return errors.As(err, &se) && (se.code == http.StatusBadRequest || se.code == http.StatusUnprocessableEntity)
}

// statusError is an answer with an HTTP status the plugin has no other
// meaning for.
type statusError struct {
	code int
	msg  string
}

func (e statusError) Error() string   { return e.msg }
func (e statusError) Is(t error) bool { return t == ErrASR }

// errNotJSON is a 200 whose body is something else, such as a web page.
var errNotJSON error = markErr("whisper: the answer is not the expected JSON")

// strangeAnswer says whether err may be a reverse proxy's answer in place of
// a server that is stopped or being updated: Traefik answers 404 then, others a
// page. The server's own are its 5xx, and 400, 413 and 422 for an upload it
// refuses.
func strangeAnswer(err error) bool {
	var se statusError
	if !errors.As(err, &se) {
		return errors.Is(err, errNotJSON)
	}
	switch se.code {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return false
	}
	return se.code < 500
}

func (w *Whisper) transcribeOnce(ctx context.Context, hc *http.Client, path string, pw *pathWindow, lang string, vad, clean bool) (tr Transcript, retry bool, err error) {
	q := asrQueryFor(lang, vad)
	if clean {
		q += noCleanQuery
	}
	body, retry, err := w.postFile(ctx, hc, "/asr?"+q, path, pw, true)
	if err != nil {
		return tr, retry, err
	}
	if err := w.answerStatus(body); err != nil {
		return tr, false, err
	}
	tr, err = parseTranscript(body)
	return tr, false, err
}

// postFile uploads the file at path to endpoint (a path with its query) as
// the one part audio_file, and returns the answer's body. Errors are typed as
// for Transcribe; retry says whether the connection dropped and the upload
// may be sent again. With waitBusy, an upload that runs into hc's time limit
// while the server is busy with someone else's long job is sent again at once
// (busyWaitMax), and so is, once, one the server had alone by then: that job
// may just have ended. With pw nothing is uploaded: the server is asked for
// that window by path, and its path is kept out of every error.
func (w *Whisper) postFile(ctx context.Context, hc *http.Client, endpoint, path string, pw *pathWindow, waitBusy bool) (body []byte, retry bool, err error) {
	name := filepath.Base(path)
	if pw != nil {
		name = filepath.Base(pw.path)
	}
	for alone := false; ; {
		var end uploadEnd
		body, retry, err = w.postOnce(ctx, hc, endpoint, path, pw, name, waitBusy, &end)
		why := end.busy.Load()
		if !errors.Is(err, errASRTimeout) || why == nil && !end.alone.Load() {
			if pw != nil && w.busyLeft(ctx) <= 0 {
				pw.busy = true // only a server at work for others is waited for that long
			}
			return body, retry, err
		}
		who, waited := uploadName(ctx), time.Since(busyStart(ctx)).Round(time.Second)
		if pw != nil {
			pw.busy = why != nil
		}
		switch {
		case w.busyLeft(ctx) <= 0:
			return nil, false, err
		case pw != nil && !pw.still(ctx):
			return nil, false, errNoPaths
		case why != nil:
			w.logf("%s: Whisper server busy with a long job (%s), sending it again to stay in its queue; this upload has waited %s, at most %s", who, *why, waited, cmp.Or(w.busyMax, busyWaitMax))
		case alone:
			w.logf("%s: the Whisper server had nothing else to do and didn't finish this upload within %s, twice, so it is too slow for it or stuck; through HolyArrs an answer must come within 10 minutes", who, hc.Timeout)
			return nil, false, err
		}
		alone = why == nil
		c := *hc
		c.Timeout = min(hc.Timeout, w.busyLeft(ctx))
		hc = &c
	}
}

// postOnce is one try of postFile. name is what /status calls it, and end says
// how the time limit ended it.
func (w *Whisper) postOnce(ctx context.Context, hc *http.Client, endpoint, path string, pw *pathWindow, name string, waitBusy bool, end *uploadEnd) (body []byte, retry bool, err error) {
	parent, limit := ctx, hc.Timeout
	if pw != nil {
		pw.busy = false
	}
	if waitBusy && limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		defer w.watchUpload(ctx, cancel, end, limit, name)()
		c := *hc
		c.Timeout = 0 // the watch is the limit
		hc = &c
	}
	timedOut := func(err error) bool { return end.expired.Load() || isTimeout(err) }
	var req *http.Request
	sent := func() {}
	if pw != nil {
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, w.Base+pw.endpoint(endpoint), nil)
	} else {
		req, sent, err = uploadRequest(ctx, w.Base+endpoint, path)
	}
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Accept", "application/json")
	// Closed only once the answer is read: before, the rest of the upload
	// would fail and take the connection, and the answer, with it.
	defer sent()
	resp, err := hc.Do(req)
	if err != nil {
		if parent.Err() != nil {
			return nil, false, parent.Err()
		}
		if ue := (*url.Error)(nil); pw != nil && errors.As(err, &ue) {
			err = ue.Err // without the address, which holds the path
		}
		if end.expired.Load() {
			return nil, false, fmt.Errorf("%w (%s): %v", errASRTimeout, limit, err)
		}
		if isUnreachable(err) {
			w.library.forget()
			return nil, false, fmt.Errorf("%w (%s): %v", errASRDown, w.Base, err)
		}
		if isTimeout(err) {
			return nil, false, fmt.Errorf("%w (%s): %v", errASRTimeout, limit, err)
		}
		return nil, true, fmt.Errorf("%w: upload to %s failed: %v", errASRLost, w.Base, err)
	}
	defer resp.Body.Close()
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxASRBody+1))
	if err != nil {
		if parent.Err() != nil {
			return nil, false, parent.Err()
		}
		if timedOut(err) {
			return nil, false, fmt.Errorf("%w (%s): %v", errASRTimeout, limit, err)
		}
		return nil, true, fmt.Errorf("%w: reading the answer: %v", errASRLost, err)
	}
	if resp.StatusCode != http.StatusOK {
		msg := w.said(string(body))
		if pw != nil {
			msg = "its message may name the path, so it isn't shown"
			var a struct {
				Reason string `json:"reason"`
			}
			known := json.Unmarshal(body, &a) == nil && refusalWord.MatchString(a.Reason)
			if known && resp.StatusCode == http.StatusNotFound && a.Reason == folderSilent {
				return nil, false, errFolderSilent
			}
			if known {
				msg = a.Reason // such as "not_readable"
				pw.busy = resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable
			} else if c := resp.StatusCode; c == http.StatusTooManyRequests || c >= http.StatusBadGateway && c <= http.StatusGatewayTimeout {
				// A proxy doesn't say whether the server was slow or at work
				// for others, but the server may.
				pw.busy, _, _ = w.serverBusy(parent, name, statusTimeout)
			}
			if known && a.Reason == noTempSpace {
				// Not busy: the upload is a few MB, where the window by path
				// needs room for all its channels, so that may still fit.
				return nil, false, statusError{resp.StatusCode, fmt.Sprintf("whisper: %s answered %d: %s", w.Base, resp.StatusCode, msg)}
			}
		}
		switch resp.StatusCode {
		case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return nil, false, fmt.Errorf("%w %d for %s: %s", errASRGateway, resp.StatusCode, w.Base, msg)
		case http.StatusUnauthorized:
			return nil, false, fmt.Errorf("%w (%s)", errASRKey, w.Base)
		case http.StatusForbidden:
			return nil, false, fmt.Errorf("%w from %s: %q", errASRForbidden, w.Base, msg)
		}
		if to := redirected(resp); to != "" {
			return nil, false, statusError{resp.StatusCode, fmt.Sprintf("whisper: %s %s", w.Base, to)}
		}
		return nil, false, statusError{resp.StatusCode, fmt.Sprintf("whisper: %s answered %d: %s", w.Base, resp.StatusCode, msg)}
	}
	if len(body) > maxASRBody {
		return nil, false, fmt.Errorf("%w: the answer is over %d bytes", ErrASR, maxASRBody)
	}
	if pw != nil {
		err = pw.check(resp.Header.Get("X-Window"), body)
	}
	return body, false, err
}

// uploadRequest is the POST of the file at path to u. sent is called once
// its answer was read or it failed.
func uploadRequest(ctx context.Context, u, path string) (req *http.Request, sent func(), err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	// The multipart body is the file between a fixed head and tail, so its
	// length is known and the upload is never held in memory.
	pr, pw := io.Pipe()
	sent = func() { pr.Close(); f.Close() }
	mw := multipart.NewWriter(pw)
	head, tail, err := multipartFrame(mw.Boundary(), filepath.Base(path))
	if err != nil {
		sent()
		return nil, nil, err
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodPost, u, pr)
	if err != nil {
		sent()
		return nil, nil, err
	}
	go func() {
		_, err := io.Copy(pw, io.MultiReader(strings.NewReader(head), f, strings.NewReader(tail)))
		pw.CloseWithError(err)
	}()
	req.ContentLength = int64(len(head)) + fi.Size() + int64(len(tail))
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req, sent, nil
}

// multipartFrame returns the bytes before and after the file in a body with
// one part, audio_file, as the server's OpenAPI names it.
func multipartFrame(boundary, filename string) (head, tail string, err error) {
	if strings.ContainsAny(filename, "\"\r\n\\") {
		return "", "", fmt.Errorf("bad upload name %q", filename)
	}
	head = "--" + boundary + "\r\n" +
		`Content-Disposition: form-data; name="audio_file"; filename="` + filename + "\"\r\n" +
		"Content-Type: audio/x-matroska\r\n\r\n"
	tail = "\r\n--" + boundary + "--\r\n"
	return head, tail, nil
}

// parseTranscript reads and checks an /asr?output=json answer. Whisper Pro
// ASR sends the language code with language_probability and
// video_duration_sec, and words inside each segment. Servers built on
// whisper-asr-webservice send the language's name, the audio's length as
// duration, no language probability, and the words in one list beside the
// segments; those answers are read the same way (see stockAnswer).
func parseTranscript(body []byte) (Transcript, error) {
	var raw struct {
		Language    *string    `json:"language"`
		Probability *float64   `json:"language_probability"`
		Duration    *float64   `json:"video_duration_sec"`
		Length      *float64   `json:"duration"`
		Segments    *[]Segment `json:"segments"`
		Words       []Word     `json:"words"`
		// Read leniently: a marker of the wrong type is taken as not sent,
		// never as a reason to refuse the answer.
		LeadDone   json.RawMessage `json:"word_lead_corrected_sec"`
		LeadLeft   json.RawMessage `json:"word_lead_remaining_sec"`
		WordTiming json.RawMessage `json:"word_timing"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return Transcript{}, fmt.Errorf("%w: %v", errNotJSON, err)
	}
	if raw.Segments == nil || raw.Language == nil {
		return Transcript{}, fmt.Errorf("%w: the answer lacks segments or language; check that the server is Whisper Pro ASR, whisper-asr-webservice or subgen and output=json is honoured", ErrASR)
	}
	tr := Transcript{Language: languageCode(*raw.Language), Segments: *raw.Segments}
	// subgen's APPEND line is never speech: it goes before anything is read
	// from the segments, so an answer holding only it heard nothing.
	speech := tr.Segments[:0]
	for _, s := range tr.Segments {
		if !strings.HasPrefix(strings.TrimSpace(s.Text), subgenCredit) {
			speech = append(speech, s)
		}
	}
	tr.Segments = speech
	// Without a length, no segment counts as running past the audio.
	durKnown := true
	switch {
	case raw.Duration != nil:
		tr.Duration = *raw.Duration
	case raw.Length != nil:
		tr.Duration = *raw.Length
	default:
		durKnown = false
	}
	switch {
	case raw.Probability != nil:
		tr.Probability = *raw.Probability
	case len(tr.Segments) > 0:
		// Not sent. Whisper Pro ASR answers 1 whenever it heard speech in
		// the language asked for and 0 when it heard none, so the same is
		// read here; the language must still match to count.
		tr.Probability = 1
	}
	if len(raw.Words) > maxWords {
		return Transcript{}, fmt.Errorf("%w: over %d words", ErrASR, maxWords)
	}
	closeSegments(tr.Segments, tr.Duration)
	tr.Subgen = !durKnown && raw.Probability == nil && len(raw.Words) == 0 && subgenShape(*raw.Language, tr.Segments)
	if len(raw.Words) > 0 && !anyWords(tr.Segments) {
		tr.Segments = wordsIntoSegments(tr.Segments, raw.Words)
	}
	bad := func(f string, a ...any) (Transcript, error) {
		return Transcript{}, fmt.Errorf("%w: %s", ErrASR, fmt.Sprintf(f, a...))
	}
	switch {
	case !finite(tr.Probability) || tr.Probability < 0 || tr.Probability > 1:
		return bad("language_probability %v is not 0 to 1", tr.Probability)
	case !finite(tr.Duration) || tr.Duration < 0 || tr.Duration > 24*3600:
		return bad("audio length %v s", tr.Duration)
	case len(tr.Segments) > maxSegments:
		return bad("%d segments, over %d", len(tr.Segments), maxSegments)
	case len(tr.Language) > 16:
		return bad("language %q", tr.Language)
	}
	// A null, a non-number or an unknown word_timing is taken as not sent,
	// so detection decides.
	var done *float64
	if json.Unmarshal(raw.LeadDone, &done) == nil && done != nil && finite(*done) {
		tr.LeadDone = done
	}
	var left *float64
	if json.Unmarshal(raw.LeadLeft, &left) == nil && left != nil && *left >= 0 && *left <= maxLeadLeft {
		tr.LeadLeft = left
	}
	var kind *string
	if json.Unmarshal(raw.WordTiming, &kind) == nil && kind != nil {
		switch k := strings.ToLower(strings.TrimSpace(*kind)); k {
		case "dtw", "asr", "align", "mixed":
			tr.WordTiming = &k
		}
	}
	mixed := tr.WordTiming != nil && *tr.WordTiming == "mixed"
	kept := tr.Segments[:0]
	nWords := 0
	for i, s := range tr.Segments {
		if !finite(s.Start) || !finite(s.End) || s.Start < 0 || s.End < s.Start {
			return bad("segment %d runs %v to %v in %v s of audio", i, s.Start, s.End, tr.Duration)
		}
		// A confidence value out of its range is read as not sent, so it can
		// never drop a segment; the rest of the answer stays usable for sync.
		if p := s.NoSpeechProb; p != nil && (!finite(*p) || *p < 0 || *p > 1) {
			s.NoSpeechProb = nil
		}
		if p := s.AvgLogprob; p != nil && (!finite(*p) || *p > 0) {
			s.AvgLogprob = nil
		}
		if durKnown && s.End > tr.Duration+overrunSlackSec {
			tr.Overruns++
			continue
		}
		if len(s.Text) > maxSegmentText {
			s.Text = s.Text[:maxSegmentText]
		}
		// A segment's own word_timing counts only in a mixed answer, and
		// only as "dtw", "asr" or "align" (the server sends the first two
		// today); anything else is taken as not sent.
		var st string
		if mixed && json.Unmarshal(s.RawTiming, &st) == nil {
			if st = strings.ToLower(strings.TrimSpace(st)); st == "dtw" || st == "asr" || st == "align" {
				s.WordTiming = st
			}
		}
		s.RawTiming = nil
		if nWords += len(s.Words); nWords > maxWords {
			return bad("over %d words", maxWords)
		}
		// A word with impossible times, or outside its segment by more
		// than the slack, is dropped; the segment keeps its other words.
		words := s.Words[:0]
		for _, wd := range s.Words {
			if !finite(wd.Start) || !finite(wd.End) || wd.Start < 0 || wd.End < wd.Start ||
				wd.Start < s.Start-overrunSlackSec || wd.End > s.End+overrunSlackSec {
				continue
			}
			if len(wd.Word) > maxWordText {
				wd.Word = wd.Word[:maxWordText]
			}
			words = append(words, wd)
		}
		s.Words = words
		if len(words) > 0 {
			tr.Words = true
		}
		kept = append(kept, s)
	}
	tr.Segments = kept
	return tr, nil
}

// closeSegments gives a segment that ends before it starts, or as it starts,
// an end. Whisper sometimes writes none, and a server may then send -1, or a
// time worked out from it. The start and the words are right, so its last
// word's end is taken, else the next segment's start or the end of the audio
// (0 when not sent), whichever comes first, and never longer than the text may
// stay on screen. With neither text nor words it stays empty.
func closeSegments(segs []Segment, audio float64) {
	for i := range segs {
		s := &segs[i]
		if s.End > s.Start {
			continue
		}
		s.End = s.Start
		for _, wd := range s.Words {
			s.End = max(s.End, wd.End)
		}
		if s.End > s.Start {
			continue
		}
		cues := math.Ceil(float64(utf8.RuneCountInString(strings.TrimSpace(s.Text))) / (cueLineRunes * cueLines))
		end := s.Start + cues*cueMaxMs/1000
		if audio > 0 {
			end = min(end, audio)
		}
		if i+1 < len(segs) && segs[i+1].Start > s.Start {
			end = min(end, segs[i+1].Start)
		}
		s.End = max(s.Start, end)
	}
}

// subgenShape says whether an answer with no language probability and no
// length is subgen's: the language as a code, not a name (servers built on
// whisper-asr-webservice send the name and a duration), and segments that
// carry only start, end and text, with no words or Whisper confidence.
func subgenShape(language string, segs []Segment) bool {
	l := strings.ToLower(strings.TrimSpace(language))
	if l == "" || languageCode(l) != l {
		return false
	}
	for _, s := range segs {
		if len(s.Words) > 0 || s.NoSpeechProb != nil || s.AvgLogprob != nil || len(s.RawTiming) > 0 {
			return false
		}
	}
	return true
}

// subgenCredit starts the line subgen adds after the last segment of every
// answer when APPEND is on: "Transcribed by whisperAI with <backend>
// (<model>) on <date>", a few seconds after the speech.
const subgenCredit = "Transcribed by whisperAI with "

func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

func anyWords(segs []Segment) bool {
	for _, s := range segs {
		if len(s.Words) > 0 {
			return true
		}
	}
	return false
}

// wordsIntoSegments gives each word of a list sent beside the segments
// (whisper-asr-webservice) to the segment its middle falls in, so the
// answer reads as if the words came inside them. A word in no segment is
// left out, as parseTranscript leaves out a word outside its own segment.
func wordsIntoSegments(segs []Segment, words []Word) []Segment {
	out := make([]Segment, len(segs))
	copy(out, segs)
	order := make([]int, len(out))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return out[order[a]].Start < out[order[b]].Start })
	for _, wd := range words {
		mid := (wd.Start + wd.End) / 2
		// The last segment starting at or before the middle, then the one
		// before it, in case two overlap.
		j := sort.Search(len(order), func(k int) bool { return out[order[k]].Start > mid }) - 1
		for k := j; k >= 0 && k >= j-1; k-- {
			if s := &out[order[k]]; mid <= s.End {
				s.Words = append(s.Words, wd)
				break
			}
		}
	}
	return out
}

// languageCode turns the language an answer names into its code. Whisper
// Pro ASR sends the code; whisper-asr-webservice sends Whisper's English
// name for it ("english"). A name not in Whisper's list is kept as sent,
// lower-cased, and matches no audio language.
func languageCode(l string) string {
	l = strings.ToLower(strings.TrimSpace(l))
	if c, ok := whisperLanguages[l]; ok {
		return c
	}
	if c, ok := whisperOtherNames[l]; ok {
		return c
	}
	return l
}

// languageName is the English name of a language code, such as Japanese for
// ja, for messages; the code itself when it has none.
func languageName(code string) string {
	for n, c := range whisperLanguages {
		if c == code {
			return strings.ToUpper(n[:1]) + n[1:]
		}
	}
	return code
}

// whisperLanguages is Whisper's own list of language names and codes.
var whisperLanguages = map[string]string{
	"english": "en", "chinese": "zh", "german": "de", "spanish": "es", "russian": "ru", "korean": "ko",
	"french": "fr", "japanese": "ja", "portuguese": "pt", "turkish": "tr", "polish": "pl", "catalan": "ca",
	"dutch": "nl", "arabic": "ar", "swedish": "sv", "italian": "it", "indonesian": "id", "hindi": "hi",
	"finnish": "fi", "vietnamese": "vi", "hebrew": "he", "ukrainian": "uk", "greek": "el", "malay": "ms",
	"czech": "cs", "romanian": "ro", "danish": "da", "hungarian": "hu", "tamil": "ta", "norwegian": "no",
	"thai": "th", "urdu": "ur", "croatian": "hr", "bulgarian": "bg", "lithuanian": "lt", "latin": "la",
	"maori": "mi", "malayalam": "ml", "welsh": "cy", "slovak": "sk", "telugu": "te", "persian": "fa",
	"latvian": "lv", "bengali": "bn", "serbian": "sr", "azerbaijani": "az", "slovenian": "sl", "kannada": "kn",
	"estonian": "et", "macedonian": "mk", "breton": "br", "basque": "eu", "icelandic": "is", "armenian": "hy",
	"nepali": "ne", "mongolian": "mn", "bosnian": "bs", "kazakh": "kk", "albanian": "sq", "swahili": "sw",
	"galician": "gl", "marathi": "mr", "punjabi": "pa", "sinhala": "si", "khmer": "km", "shona": "sn",
	"yoruba": "yo", "somali": "so", "afrikaans": "af", "occitan": "oc", "georgian": "ka", "belarusian": "be",
	"tajik": "tg", "sindhi": "sd", "gujarati": "gu", "amharic": "am", "yiddish": "yi", "lao": "lo",
	"uzbek": "uz", "faroese": "fo", "haitian creole": "ht", "pashto": "ps", "turkmen": "tk", "nynorsk": "nn",
	"maltese": "mt", "sanskrit": "sa", "luxembourgish": "lb", "myanmar": "my", "tibetan": "bo", "tagalog": "tl",
	"malagasy": "mg", "assamese": "as", "tatar": "tt", "hawaiian": "haw", "lingala": "ln", "hausa": "ha",
	"bashkir": "ba", "javanese": "jw", "sundanese": "su", "cantonese": "yue",
}

// whisperOtherNames are the other names Whisper takes for the same codes.
var whisperOtherNames = map[string]string{
	"burmese": "my", "valencian": "ca", "flemish": "nl", "haitian": "ht", "letzeburgesch": "lb",
	"pushto": "ps", "panjabi": "pa", "moldavian": "ro", "moldovan": "ro", "sinhalese": "si",
	"castilian": "es", "mandarin": "zh",
}

// windowFile is a temporary .mka in the plugin's data folder, the only
// place it may write.
const windowPattern = "window-*.mka"

func newWindowFile(dataDir string) (*os.File, error) {
	return os.CreateTemp(dataDir, windowPattern)
}

// cleanWindowFiles removes window files a stop left behind.
func cleanWindowFiles(dataDir string) {
	// Not filepath.Glob, as in cleanTempFiles.
	ents, _ := os.ReadDir(dataDir)
	for _, e := range ents {
		if ok, _ := filepath.Match(windowPattern, e.Name()); ok && e.Type().IsRegular() {
			os.Remove(filepath.Join(dataDir, e.Name()))
		}
	}
}

// DetectLanguage uploads the audio file at path to /detect-language and
// returns the language Whisper hears (a code as media.BaseLanguage gives)
// and how sure it is, 0 to 1. A window with no speech answers with
// confidence 0. Errors are typed as for Transcribe; a dropped connection is
// not sent again: the next search asks again.
//
// A server that names a language with no confidence (subgen) can't be used
// for this: after the first such answer, it is logged once and nothing more
// is sent here until the plugin restarts, so untagged tracks aren't offered.
func (w *Whisper) DetectLanguage(ctx context.Context, path string) (string, float64, error) {
	return w.detectLanguage(ctx, path, nil)
}

// detectLanguage is DetectLanguage, or with pw the same for that window by path.
func (w *Whisper) detectLanguage(ctx context.Context, path string, pw *pathWindow) (string, float64, error) {
	if w.noDetect.Load() {
		return "", 0, errNoConfidence
	}
	c := *w.HTTP
	c.Timeout = asrDetectTimeout
	if w.detectLimit > 0 {
		c.Timeout = w.detectLimit
	}
	name := filepath.Base(path)
	if pw != nil {
		name = filepath.Base(pw.path)
	}
	var end uploadEnd
	body, _, err := w.postOnce(ctx, &c, "/detect-language", path, pw, name, true, &end)
	if why := end.busy.Load(); errors.Is(err, errASRTimeout) && why != nil {
		if pw != nil {
			pw.busy = true
		}
		return "", 0, fmt.Errorf("%w (%s): the server is busy with a long job (%s)", errASRQueued, c.Timeout, *why)
	}
	if err != nil {
		return "", 0, err
	}
	lang, conf, err := parseDetection(body)
	if errors.Is(err, errNoConfidence) && !w.noDetect.Swap(true) {
		w.logf("Whisper server %s names a language with no confidence (subgen does), so untagged audio tracks can't be checked with it and aren't offered for writing, until the plugin restarts", w.Base)
	}
	return lang, conf, err
}

// DetectOff says the server gave a language with no confidence, so no more
// language checks are sent to it until the plugin restarts.
func (w *Whisper) DetectOff() bool { return w.noDetect.Load() }

// errNoConfidence is a /detect-language answer that names a language with
// no confidence, as subgen's does.
var errNoConfidence = fmt.Errorf("%w: the language answer has a language but no confidence", ErrASR)

// parseDetection reads a /detect-language answer. Whisper Pro ASR sends the
// code as detected_language and language; servers built on
// whisper-asr-webservice send the code as language_code and the name as
// detected_language. The first field that holds a language code is taken.
func parseDetection(body []byte) (string, float64, error) {
	var a struct {
		Code       string   `json:"language_code"`
		Language   string   `json:"language"`
		Detected   string   `json:"detected_language"`
		Confidence *float64 `json:"confidence"`
	}
	if err := json.Unmarshal(body, &a); err != nil {
		return "", 0, fmt.Errorf("%w: the language answer is not JSON: %v", ErrASR, err)
	}
	if a.Confidence == nil {
		// subgen sends the code and name only; its errors say "und".
		for _, c := range []string{a.Code, a.Language} {
			if l := strings.ToLower(strings.TrimSpace(c)); validLang(l) && l != "und" {
				return "", 0, errNoConfidence
			}
		}
	}
	if a.Confidence == nil || math.IsNaN(*a.Confidence) || *a.Confidence < 0 || *a.Confidence > 1 {
		return "", 0, fmt.Errorf("%w: the language answer has no confidence from 0 to 1", ErrASR)
	}
	for _, c := range []string{a.Code, a.Language, a.Detected} {
		if l := strings.ToLower(strings.TrimSpace(c)); validLang(l) {
			return l, *a.Confidence, nil
		}
	}
	return "", 0, fmt.Errorf("%w: the language answer names no language code", ErrASR)
}
