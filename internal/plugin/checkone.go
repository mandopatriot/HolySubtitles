package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// One subtitle at a time from "Check this title's subtitles". HolyArrs offers
// plugin pages on a movie's or show's menu only (episodes:
// HolyArrs/HolyArrs#2516), so for a show the page lists every episode's
// subtitles by episode, each it can check with its own Check button. The
// list is read when the page
// opens (check-list-<title id>.js answers whisperCheckList); a button loads
// check-<title id>-<subtitle id>.js, which queues that subtitle alone and
// answers whisperCheckOneAnswer. The whole-title button stays.
var (
	checkListAsk = regexp.MustCompile(`^check-list-([1-9][0-9]{0,11})\.js$`)
	checkOneAsk  = regexp.MustCompile(`^check-([1-9][0-9]{0,11})-([1-9][0-9]{0,11})\.js$`)
)

// checkListMax is the most subtitles the list holds; a long show's are
// listed in episode order, and the rest are left to the whole-title button.
const checkListMax = 500

// checkRowView is one subtitle on the page's list.
type checkRowView struct {
	ID int64 `json:"id"`
	// Label names the video in a few words: an episode's "S01E04 · Beloved",
	// a Version's name, or the video's file name when nothing shorter tells
	// it apart; "" for a movie's only video.
	Label    string `json:"label"`
	Video    string `json:"video"` // the video's file name only
	File     string `json:"file"`  // the subtitle's file name only
	Language string `json:"language"`
	Forced   bool   `json:"forced,omitempty"`
	HI       bool   `json:"hi,omitempty"`
	// OK: Check can queue it. Why says why not; Waits, that it is only
	// waiting (queued, or asked for a moment ago) and can be checked later.
	OK    bool   `json:"ok"`
	Why   string `json:"why,omitempty"`
	Waits bool   `json:"waits,omitempty"`
	// season and episode order a show's rows.
	season, episode int
}

// checkList is the page's list for a title.
type checkList struct {
	Title int64          `json:"title"`
	Rows  []checkRowView `json:"rows"`
	More  int            `json:"more,omitempty"` // left out over checkListMax
	Error string         `json:"error,omitempty"`
}

// EpisodeInfo is the part of GET /api/v1/titles/{id}/episodes the plugin
// reads.
type EpisodeInfo struct {
	ID      int64  `json:"id"`
	Season  int    `json:"season"`
	Episode int    `json:"episode"`
	Name    string `json:"name"`
}

// Episodes calls GET /api/v1/titles/{id}/episodes (library.read).
func (h *HolyArrs) Episodes(ctx context.Context, titleID int64) ([]EpisodeInfo, error) {
	var out struct {
		Episodes []EpisodeInfo `json:"episodes"`
	}
	err := h.do(ctx, http.MethodGet, "/api/v1/titles/"+strconv.FormatInt(titleID, 10)+"/episodes", nil, &out)
	return out.Episodes, err
}

// episodeLabel is "S01E04 · Beloved", or "S01E04" with no name.
func episodeLabel(e EpisodeInfo) string {
	l := fmt.Sprintf("S%02dE%02d", e.Season, e.Episode)
	if n := strings.TrimSpace(e.Name); n != "" {
		l += " · " + n
	}
	return l
}

// menuList lists a title's subtitles for the page, with whether each can be
// checked and why not. It only reads.
func (a *app) menuList(ctx context.Context, id int64) checkList {
	out := checkList{Title: id, Rows: []checkRowView{}}
	files, err := a.ha.TitleSubtitles(ctx, id)
	var ae *APIError
	switch {
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		out.Error = "HolyArrs has no title with this id."
		return out
	case err != nil:
		a.logf("title %d: listing its subtitles for the check page: %v", id, err)
		out.Error = "HolyArrs didn't answer. Open this page again in a moment."
		return out
	}
	// A show's rows are named by episode. Without the episode list they
	// fall back to the video's file name.
	eps := map[int64]EpisodeInfo{}
	t, err := a.ha.Title(ctx, id)
	switch {
	case err != nil:
		// As Check would: unsure what the title is, nothing is offered.
		a.logf("title %d: reading it for the check page: %v", id, err)
		out.Error = "HolyArrs didn't answer. Open this page again in a moment."
		return out
	case t.ID != id || t.Kind != "movie" && t.Kind != "show":
		out.Error = "Only a movie's or show's subtitles can be checked."
		return out
	case t.Kind == "show":
		list, err := a.ha.Episodes(ctx, id)
		if err != nil {
			a.logf("title %d: reading its episodes for the check page: %v", id, err)
		}
		for _, e := range list {
			eps[e.ID] = e
		}
	}
	ours := a.ours()
	// What menuCheckOne would answer "already" to: the subtitle or the
	// whole title waiting or running, or the subtitle queued from here
	// within menuTitleGap.
	now := a.clock()
	a.mu.Lock()
	waiting := map[string]bool{}
	whole := slices.ContainsFunc(a.st.Pending, func(j Job) bool { return j.TitleID == id && j.wholeTitle() })
	for _, j := range a.st.Pending {
		waiting[fmt.Sprintf("%d/%s", j.FileID, j.Path)] = true
	}
	for j := range a.inFlight {
		waiting[fmt.Sprintf("%d/%s", j.FileID, j.Path)] = true
		whole = whole || j.TitleID == id && j.wholeTitle()
	}
	recent := map[int64]time.Duration{}
	for sub, t := range a.st.MenuSubQueued {
		if d := now.Sub(time.UnixMilli(t)); d < menuTitleGap {
			recent[sub] = d
		}
	}
	a.mu.Unlock()
	// A Version's name tells videos apart only when there are several.
	versions := versionCount(files)
	for _, f := range files {
		label, season, episode := "", 0, 0
		if versions > 1 {
			label = f.VersionLabel
		}
		if e, ok := eps[f.ItemID]; ok {
			label, season, episode = episodeLabel(e), e.Season, e.Episode
			if versions > 1 && f.VersionLabel != "" {
				label += " · " + f.VersionLabel
			}
		} else if label == "" && (len(files) > 1 || t.Kind == "show") {
			label = path.Base(f.RelativePath)
		}
		for _, r := range f.Subtitles {
			if r.Place != "beside" || r.State != "present" || r.RelativePath == nil || *r.RelativePath == "" {
				continue
			}
			v := checkRowView{ID: r.ID, Label: label, Video: path.Base(f.RelativePath), File: path.Base(*r.RelativePath),
				Language: r.Language, Forced: r.Forced, HI: r.HearingImpaired, season: season, episode: episode}
			switch err := checkRow(r, "", a.set, true, ours); {
			case f.RelativePath == "":
				v.Why = "its video has no path"
			case err != nil:
				v.Why = strings.TrimPrefix(err.Error(), errRule.Error()+": ")
			case whole || waiting[fmt.Sprintf("%d/%s", f.FileID, *r.RelativePath)]:
				v.Why, v.Waits = "queued or being checked", true
			case hasKey(recent, r.ID):
				v.Why, v.Waits = "queued from this page "+agoWords(recent[r.ID])+"; it can be asked for again after 10 minutes", true
			default:
				v.OK = true
			}
			out.Rows = append(out.Rows, v)
		}
	}
	sort.SliceStable(out.Rows, func(i, j int) bool {
		x, y := out.Rows[i], out.Rows[j]
		switch {
		case x.season != y.season:
			return x.season < y.season
		case x.episode != y.episode:
			return x.episode < y.episode
		case x.Label != y.Label:
			return x.Label < y.Label
		case x.Video != y.Video:
			return x.Video < y.Video
		}
		return x.File < y.File
	})
	if len(out.Rows) > checkListMax {
		out.More, out.Rows = len(out.Rows)-checkListMax, out.Rows[:checkListMax]
	}
	return out
}

func hasKey(m map[int64]time.Duration, k int64) bool { _, ok := m[k]; return ok }

// menuCheckOne queues one subtitle of a title, with the same limits as the
// whole title: the hour's asks are shared, and the same subtitle asked for
// again within menuTitleGap answers "already".
func (a *app) menuCheckOne(ctx context.Context, title, sub int64) checkAnswer {
	switch {
	case !a.set.Sync:
		return checkAnswer{"off", "Line up saved subtitles is off in this plugin's settings, so nothing is checked."}
	case a.set.ASRURL == "":
		return checkAnswer{"off", "Set the Whisper server address in this plugin's settings first."}
	}
	now := a.clock()
	a.mu.Lock()
	if t, ok := a.st.MenuSubQueued[sub]; ok && now.Sub(time.UnixMilli(t)) < menuTitleGap {
		a.mu.Unlock()
		return checkAnswer{"already", fmt.Sprintf("Already queued %s. The status page shows how it went.", agoWords(now.Sub(time.UnixMilli(t))))}
	}
	if no, ok := a.menuHourLocked(now); ok {
		a.mu.Unlock()
		return no
	}
	a.st.MenuAsks = append(a.st.MenuAsks, now.UnixMilli())
	a.saveLocked()
	a.mu.Unlock()

	// As for the whole title: only a movie's or show's subtitles.
	t, err := a.ha.Title(ctx, title)
	var ae *APIError
	switch {
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		return checkAnswer{"unknown", "HolyArrs has no title with this id."}
	case err != nil:
		a.logf("title %d: Check one subtitle: %v", title, err)
		return checkAnswer{"unknown", "HolyArrs didn't answer. Try again in a moment."}
	case t.ID != title || t.Kind != "movie" && t.Kind != "show":
		return checkAnswer{"unknown", "Only a movie's or show's subtitles can be checked."}
	}
	files, err := a.ha.TitleSubtitles(ctx, title)
	if err != nil {
		a.logf("title %d: Check one subtitle: %v", title, err)
		return checkAnswer{"unknown", "HolyArrs didn't answer. Try again in a moment."}
	}
	var job *Job
	for _, f := range files {
		for _, r := range f.Subtitles {
			if r.ID != sub || r.State != "present" || r.RelativePath == nil {
				continue
			}
			if err := checkRow(r, "", a.set, true, a.ours()); err != nil {
				return checkAnswer{"unknown", "Not checked: " + strings.TrimPrefix(err.Error(), errRule.Error()+": ") + "."}
			}
			if f.RelativePath == "" {
				return checkAnswer{"unknown", "Not checked: its video has no path."}
			}
			job = &Job{TitleID: title, FileID: f.FileID, Path: *r.RelativePath, SubtitleID: r.ID, Manual: true}
		}
	}
	if job == nil {
		return checkAnswer{"unknown", "This title has no such subtitle any more. Open the page again."}
	}
	a.mu.Lock()
	// Running jobs stay in Pending until they end; inFlight is checked too
	// so that never matters here.
	running := make([]Job, 0, len(a.inFlight))
	for j := range a.inFlight {
		running = append(running, j)
	}
	for _, j := range append(running, a.st.Pending...) {
		if j.FileID == job.FileID && j.Path == job.Path || j.TitleID == title && j.wholeTitle() {
			a.mu.Unlock()
			return checkAnswer{"already", "Already queued or being checked. The status page shows how it went."}
		}
	}
	if d := a.st.push(*job); d != nil {
		fmt.Fprintf(a.out, "queue full: dropped %s\n", d)
	}
	if a.st.MenuSubQueued == nil {
		a.st.MenuSubQueued = map[int64]int64{}
	}
	for k, t := range a.st.MenuSubQueued {
		if now.Sub(time.UnixMilli(t)) >= menuTitleGap {
			delete(a.st.MenuSubQueued, k)
		}
	}
	a.st.MenuSubQueued[sub] = now.UnixMilli()
	a.saveLocked()
	a.mu.Unlock()
	a.poke()
	a.logf("%s: queued for a check from its title's page", job)
	return checkAnswer{"queued", "Queued. The status page shows how it went."}
}

// menuHourLocked answers when the hour's asks are used up; it drops the
// ones older than an hour first.
func (a *app) menuHourLocked(now time.Time) (checkAnswer, bool) {
	kept := a.st.MenuAsks[:0]
	for _, t := range a.st.MenuAsks {
		if now.Sub(time.UnixMilli(t)) < time.Hour {
			kept = append(kept, t)
		}
	}
	a.st.MenuAsks = kept
	if len(kept) >= menuPerHour {
		return checkAnswer{"limited", fmt.Sprintf("%d checks were asked for in the last hour, the most at once. Try again later.", menuPerHour)}, true
	}
	return checkAnswer{}, false
}

// checkOneFile answers the page's list and one-subtitle asks, or nil when
// path is neither.
func (p *pageServer) checkOneFile(ctx context.Context, path string) *pageFile {
	var call string
	var ans any
	if m := checkListAsk.FindStringSubmatch(path); m != nil {
		id, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil || !p.menu() || p.checkList == nil {
			return &pageFile{Status: http.StatusNotFound}
		}
		call, ans = "whisperCheckList(", p.checkList(ctx, id)
	} else if m := checkOneAsk.FindStringSubmatch(path); m != nil {
		title, err1 := strconv.ParseInt(m[1], 10, 64)
		sub, err2 := strconv.ParseInt(m[2], 10, 64)
		if err1 != nil || err2 != nil || !p.menu() || p.checkOne == nil {
			return &pageFile{Status: http.StatusNotFound}
		}
		a := p.checkOne(ctx, title, sub)
		call, ans = "whisperCheckOneAnswer(", struct {
			Subtitle int64 `json:"subtitle"`
			checkAnswer
		}{sub, a}
	} else {
		return nil
	}
	b, _ := json.Marshal(ans)
	return &pageFile{Status: http.StatusOK, Type: typeJS, Body: append(append([]byte(call), b...), ");\n"...)}
}
