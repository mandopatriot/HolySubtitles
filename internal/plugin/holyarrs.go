package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// HolyArrs talks to the HolyArrs API with the plugin's own token.
type HolyArrs struct {
	Base  string // HOLYARRS_PLUGIN_TARGET, e.g. http://127.0.0.1:6262
	Token string // HOLYARRS_PLUGIN_TOKEN, new at each start
	HTTP  *http.Client
	// waits: a call over HolyArrs's limit waits for its turn (patient).
	waits bool
}

// HolyArrs takes 600 calls a minute from a plugin and answers any more with
// a 429 before it does anything, so such a call can be sent again: every
// limitWait, for a little over the minute.
var limitWait = 5 * time.Second

const limitTries = 14

// patient is h for the work in the queue. Pages go without it: HolyArrs
// waits 10 seconds for one.
func (h *HolyArrs) patient() *HolyArrs {
	p := *h
	p.waits = true
	return &p
}

// newHolyArrs checks the target address. HolyArrs is reached directly: the
// client has no proxy, so HTTP_PROXY is never used for it.
func newHolyArrs(target, token string) (*HolyArrs, error) {
	u, err := url.Parse(strings.TrimRight(target, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("HOLYARRS_PLUGIN_TARGET %q is not an http address", target)
	}
	if token == "" {
		return nil, fmt.Errorf("HOLYARRS_PLUGIN_TOKEN is empty")
	}
	return &HolyArrs{Base: u.String(), Token: token,
		HTTP: &http.Client{Timeout: 2 * time.Minute, Transport: &http.Transport{Proxy: nil}}}, nil
}

// SubRow is one row of the subtitles table as the API sends it
// (subtitles.Subtitle). Its id comes from an embedded struct without a JSON
// tag, so it arrives as "ID"; JSON field names match without case.
type SubRow struct {
	ID int64 `json:"id"`
	// CreatedAt arrives as "CreatedAt", from the same struct.
	CreatedAt       time.Time
	FileID          int64   `json:"file_id"`
	Language        string  `json:"language"`
	Forced          bool    `json:"forced"`
	HearingImpaired bool    `json:"hearing_impaired"`
	Place           string  `json:"place"`
	RelativePath    *string `json:"relative_path"`
	Score           *int    `json:"score"`
	// ScoreParts are the parts behind Score; they tell which HolyArrs
	// scoring made it (see scoreScale).
	ScoreParts []ScorePart `json:"score_parts"`
	Origin     string      `json:"origin"`
	State      string      `json:"state"`
	// SavedAt is when HolyArrs had written the file; nil for one it only found.
	SavedAt *time.Time     `json:"saved_at"`
	Sync    map[string]any `json:"sync"`
	// Made says a machine wrote the file, such as "transcribed" for one
	// written from the audio by a plugin subtitle site; nil for a person's.
	Made *string `json:"made"`
	// SiteKey names the subtitle on its site. A Sync fix and HolyArrs's undo
	// of it both copy it, so it tells a put-back row from a new download.
	SiteKey *string `json:"site_key"`
}

// ScorePart is one line of a subtitle's score (subtitles.Part).
type ScorePart struct {
	Name    string `json:"name"`
	Points  int    `json:"points"`
	Matched bool   `json:"matched"`
	// State is "match", "mismatch" or "unknown". HolyArrs 1.4.0 added it;
	// parts saved before have none.
	State string `json:"state"`
}

// FileView is one video file of a title with its subtitles (subtitles.FileView).
type FileView struct {
	FileID       int64  `json:"file_id"`
	RelativePath string `json:"relative_path"` // the video, inside its Library folder
	// ItemID is the episode (or the movie) the file is of, VersionLabel
	// its Version's name, if any.
	ItemID       int64    `json:"item_id"`
	VersionID    int64    `json:"version_id"`
	VersionLabel string   `json:"version_label"`
	Subtitles    []SubRow `json:"subtitles"`
}

// TitleSubtitles calls GET /api/v1/titles/{id}/subtitles (library.read).
func (h *HolyArrs) TitleSubtitles(ctx context.Context, titleID int64) ([]FileView, error) {
	var out struct {
		Files []FileView `json:"files"`
	}
	err := h.do(ctx, http.MethodGet, "/api/v1/titles/"+strconv.FormatInt(titleID, 10)+"/subtitles", nil, &out)
	return out.Files, err
}

// APIError is an answer outside 2xx.
type APIError struct {
	Status int
	Msg    string
	// passing marks a 400 that is HolyArrs failing for now, not its refusal.
	passing bool
}

func (e *APIError) Error() string { return fmt.Sprintf("HolyArrs answered %d: %s", e.Status, e.Msg) }

// errHolyArrsAway is a call that got no answer: refused, dropped or too late.
var errHolyArrsAway = errors.New("HolyArrs can't be reached")

// holyArrsFailing says whether err is HolyArrs failing for now (no answer, a
// 429 or a 5xx, as while it restarts), so the same call may work later. A 401
// too: HolyArrs ends the plugin's token just before it stops the plugin, and
// the next start has a new one. Any other 4xx is its answer, and final, but
// for some 400s of Sync.
func holyArrsFailing(err error) bool {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.passing || ae.Status == http.StatusUnauthorized || ae.Status == http.StatusTooManyRequests || ae.Status >= 500
	}
	return errors.Is(err, errHolyArrsAway)
}

// answerMax is the longest answer read. The subtitles of a title come in one
// answer, with every track inside its videos: a long show with dozens of
// tracks in each episode takes 20 MiB.
const answerMax = 64 << 20

func (h *HolyArrs) do(ctx context.Context, method, path string, body io.ReadSeeker, out any) error {
	for try := 1; ; try++ {
		err := h.send(ctx, method, path, body, out)
		var ae *APIError
		if !h.waits || try == limitTries || !errors.As(err, &ae) || ae.Status != http.StatusTooManyRequests {
			return err
		}
		sleepCtx(ctx, limitWait)
		if ctx.Err() != nil {
			return err
		}
		if body != nil {
			_, _ = body.Seek(0, io.SeekStart)
		}
	}
}

func (h *HolyArrs) send(ctx context.Context, method, path string, body io.ReadSeeker, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, h.Base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+h.Token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := h.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", errHolyArrsAway, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, answerMax+1))
	if err != nil {
		return fmt.Errorf("%w: %w", errHolyArrsAway, err)
	}
	if len(b) > answerMax {
		return fmt.Errorf("the answer to %s %s is over %d MiB", method, path, answerMax>>20)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Error string `json:"error"`
		}
		msg := strings.TrimSpace(string(b))
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return &APIError{Status: resp.StatusCode, Msg: msg}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("reading the answer to %s %s: %w", method, path, err)
	}
	return nil
}

// SyncFix is the body of POST /api/v1/subtitles/{id}/sync (subtext.Fix):
// an offset and/or a frame-rate change, applied as ms*from/to then +offset.
// Breaks (HolyArrs 1.3.23) give a different whole shift from each FromMS on,
// read on the subtitle's own clock; OffsetMS is the shift from 0.
type SyncFix struct {
	OffsetMS int64       `json:"offset_ms"`
	Breaks   []SyncBreak `json:"breaks,omitempty"`
	FromFPS  float64     `json:"from_fps,omitempty"`
	ToFPS    float64     `json:"to_fps,omitempty"`
}

// SyncBreak is one break of a SyncFix: every line that starts at or after
// FromMS, until the next break, moves by OffsetMS.
type SyncBreak struct {
	FromMS   int64 `json:"from_ms"`
	OffsetMS int64 `json:"offset_ms"`
}

func (f SyncFix) String() string {
	b, _ := json.Marshal(f)
	return string(b)
}

// syncRefusals are parts of the 400s of the Sync route that are final: a fix
// it can't read, a look-only Library folder, and a file it never changes. The
// texts are HolyArrs 1.4.12's, the same since 1.3.23. A fix with nothing to
// change or out of range is a 409, so it needs none.
var syncRefusals = []string{"send any of", "look-only", "not a regular file", "too big", "timing fixes work on"}

// Sync calls POST /api/v1/subtitles/{id}/sync (files.subtitles.change).
// HolyArrs keeps the old file in its holding folder, writes History and
// answers with the new subtitle row, which has a new id. It answers 400 not
// only to refuse a fix but also when its own disk or database fails, such as
// a full disk, so a 400 that is no known refusal is one to try again.
func (h *HolyArrs) Sync(ctx context.Context, subtitleID int64, fix SyncFix) (SubRow, error) {
	b, err := json.Marshal(fix)
	if err != nil {
		return SubRow{}, err
	}
	var out SubRow
	err = h.do(ctx, http.MethodPost, "/api/v1/subtitles/"+strconv.FormatInt(subtitleID, 10)+"/sync", bytes.NewReader(b), &out)
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusBadRequest {
		ae.passing = !slices.ContainsFunc(syncRefusals, func(s string) bool { return strings.Contains(ae.Msg, s) })
	}
	return out, err
}

// turnDownReasonMax is the most of a reason HolyArrs keeps.
const turnDownReasonMax = 500

// TurnDown asks HolyArrs to turn a subtitle down: it moves the file to the
// holding folder, never picks that subtitle for the file again and looks
// for another. Only a subtitle HolyArrs fetched from a site can be. HolyArrs
// moves the file before it notes that, so one that has begun isn't cut off
// when ctx ends.
func (h *HolyArrs) TurnDown(ctx context.Context, subtitleID int64, reason string) error {
	if len(reason) > turnDownReasonMax {
		reason = strings.ToValidUTF8(reason[:turnDownReasonMax], "")
	}
	b, err := json.Marshal(map[string]string{"reason": reason})
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", errHolyArrsAway, err)
	}
	ctx, cancel := afterStop(ctx)
	defer cancel()
	return h.do(ctx, http.MethodPost, "/api/v1/subtitles/"+strconv.FormatInt(subtitleID, 10)+"/turn-down", bytes.NewReader(b), nil)
}
