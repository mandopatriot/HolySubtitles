package plugin

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"
)

// Limits on "Check this title's subtitles". A page load, a reload or a
// looping page must not flood the queue, HolyArrs or the Whisper server.
const (
	// menuTitleGap: a title asked for again within this answers "already".
	menuTitleGap = 10 * time.Minute
	// menuPerHour: asks that reach HolyArrs in an hour, across all titles,
	// counting ones for titles that turn out not to exist.
	menuPerHour = 10
)

// agedUnder says whether at (Unix ms) is less than d before now. A time ahead of
// now, from before the clock was put back, isn't: it would hold until then.
func agedUnder(d time.Duration, at int64, now time.Time) bool {
	age := now.Sub(time.UnixMilli(at))
	return age >= 0 && age < d
}

// TitleInfo is the part of GET /api/v1/titles/{id} the plugin reads.
type TitleInfo struct {
	ID   int64  `json:"id"`
	Kind string `json:"kind"` // movie, show or artist
	Name string `json:"name"`
	// OriginalLanguage is TMDB's code for the language the title was made
	// in, such as en, ja or cn (Cantonese); "" when HolyArrs has none.
	OriginalLanguage string `json:"original_language"`
}

// Title calls GET /api/v1/titles/{id} (library.read).
func (h *HolyArrs) Title(ctx context.Context, titleID int64) (TitleInfo, error) {
	var t TitleInfo
	err := h.do(ctx, http.MethodGet, "/api/v1/titles/"+strconv.FormatInt(titleID, 10), nil, &t)
	return t, err
}

// jobsLocked are the jobs that wait or run. Running jobs stay in Pending
// until they end; inFlight is added too so that never matters here. One that
// was put off and waits is left out: asked for anew, it isn't late any more.
func (a *app) jobsLocked() []Job {
	waiting := slices.DeleteFunc(slices.Concat(a.st.Pending, a.st.Left), func(j Job) bool { return j.Late })
	return slices.AppendSeq(waiting, maps.Keys(a.inFlight))
}

// titleBusyLocked says whether a check of the whole title waits or runs. One
// of a single subtitle, such as a retry two hours from now, doesn't cover the
// others.
func (a *app) titleBusyLocked(id int64) bool {
	return slices.ContainsFunc(a.jobsLocked(), func(j Job) bool { return j.TitleID == id && j.wholeTitle() })
}

// menuCheck queues every subtitle of a title for a check, as check_titles
// does (the score threshold doesn't apply), when the owner selects Check now
// on the title's menu page. id comes from the page's address, so it is
// only trusted once HolyArrs names a movie or show by it.
func (a *app) menuCheck(ctx context.Context, id int64) checkAnswer {
	switch {
	case !a.set.Sync:
		return checkAnswer{"off", "Line up saved subtitles is off in this plugin's settings, so nothing is checked."}
	case a.set.ASRURL == "":
		return checkAnswer{"off", a.set.noServer()}
	}
	now := a.clock()
	a.mu.Lock()
	if no, ok := a.menuRepeatLocked(id, now); ok {
		a.mu.Unlock()
		return no
	}
	if no, ok := a.menuHourLocked(now); ok {
		a.mu.Unlock()
		return no
	}
	a.st.MenuAsks = append(a.st.MenuAsks, now.UnixMilli())
	a.saveLocked()
	a.mu.Unlock()

	t, err := a.ha.Title(ctx, id)
	var ae *APIError
	switch {
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		return checkAnswer{"unknown", "HolyArrs has no title with this id."}
	case err != nil:
		a.logf("title %d: Check this title's subtitles: %v", id, err)
		return checkAnswer{"unknown", "HolyArrs didn't answer. Try again in a moment."}
	case t.ID != id || t.Kind != "movie" && t.Kind != "show":
		return checkAnswer{"unknown", "Only a movie's or show's subtitles can be checked."}
	}

	a.mu.Lock()
	// Another ask for this title may have queued it while HolyArrs answered.
	if no, ok := a.menuRepeatLocked(id, now); ok {
		a.mu.Unlock()
		return no
	}
	if d := a.st.push(Job{TitleID: id, Manual: true}); d != nil {
		fmt.Fprintf(a.out, "queue full: dropped %s\n", d)
	}
	if a.st.MenuQueued == nil {
		a.st.MenuQueued = map[int64]int64{}
	}
	for k, t := range a.st.MenuQueued {
		if !agedUnder(menuTitleGap, t, now) {
			delete(a.st.MenuQueued, k)
		}
	}
	a.st.MenuQueued[id] = now.UnixMilli()
	a.saveLocked()
	a.mu.Unlock()
	a.poke()
	a.logf("title %d (%s): its subtitles are queued for a check from its menu", id, a.scrub(t.Name))
	return checkAnswer{"queued", "Queued. Each subtitle HolyArrs saved for it is checked against the speech; the status page shows how it went."}
}

// menuRepeatLocked answers an ask for a title that waits, runs, or was
// queued from its menu within menuTitleGap; ok is false for any other.
func (a *app) menuRepeatLocked(id int64, now time.Time) (checkAnswer, bool) {
	if a.titleBusyLocked(id) {
		return checkAnswer{"already", "Already queued or being checked. The status page shows how it went."}, true
	}
	if t, ok := a.st.MenuQueued[id]; ok && agedUnder(menuTitleGap, t, now) {
		return checkAnswer{"already", fmt.Sprintf("Already queued %s. The status page shows how it went.", agoWords(now.Sub(time.UnixMilli(t))))}, true
	}
	return checkAnswer{}, false
}

// agoWords says how long ago, in whole minutes.
func agoWords(d time.Duration) string {
	switch m := int(d / time.Minute); m {
	case 0:
		return "just now"
	case 1:
		return "a minute ago"
	default:
		return fmt.Sprintf("%d minutes ago", m)
	}
}
