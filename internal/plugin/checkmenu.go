package plugin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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

// menuLimits keeps what the limits need; app.mu guards it.
type menuLimits struct {
	last   map[int64]time.Time // when each title was last queued from its menu
	recent []time.Time         // asks that reached HolyArrs in the last hour
}

// TitleInfo is the part of GET /api/v1/titles/{id} the plugin reads.
type TitleInfo struct {
	ID   int64  `json:"id"`
	Kind string `json:"kind"` // movie, show or artist
	Name string `json:"name"`
}

// Title calls GET /api/v1/titles/{id} (library.read).
func (h *HolyArrs) Title(ctx context.Context, titleID int64) (TitleInfo, error) {
	var t TitleInfo
	err := h.do(ctx, http.MethodGet, "/api/v1/titles/"+strconv.FormatInt(titleID, 10), nil, &t)
	return t, err
}

// titleBusyLocked says whether a job for the title waits or runs.
func (a *app) titleBusyLocked(id int64) bool {
	for _, j := range a.st.Pending {
		if j.TitleID == id {
			return true
		}
	}
	for j := range a.inFlight {
		if j.TitleID == id {
			return true
		}
	}
	return false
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
		return checkAnswer{"off", "Set the Whisper server address in this plugin's settings first."}
	}
	now := a.clock()
	a.mu.Lock()
	if a.titleBusyLocked(id) {
		a.mu.Unlock()
		return checkAnswer{"already", "Already queued or being checked. The status page shows how it went."}
	}
	if t, ok := a.menu.last[id]; ok && now.Sub(t) < menuTitleGap {
		a.mu.Unlock()
		return checkAnswer{"already", fmt.Sprintf("Already queued %s. The status page shows how it went.", agoWords(now.Sub(t)))}
	}
	kept := a.menu.recent[:0]
	for _, t := range a.menu.recent {
		if now.Sub(t) < time.Hour {
			kept = append(kept, t)
		}
	}
	a.menu.recent = kept
	if len(kept) >= menuPerHour {
		a.mu.Unlock()
		return checkAnswer{"limited", fmt.Sprintf("%d titles were asked for in the last hour, the most at once. Try again later.", menuPerHour)}
	}
	a.menu.recent = append(a.menu.recent, now)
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
	if a.titleBusyLocked(id) { // queued meanwhile
		a.mu.Unlock()
		return checkAnswer{"already", "Already queued or being checked. The status page shows how it went."}
	}
	if d := a.st.push(Job{TitleID: id, Manual: true}); d != nil {
		fmt.Fprintf(a.out, "queue full: dropped %s\n", d)
	}
	if a.menu.last == nil {
		a.menu.last = map[int64]time.Time{}
	}
	for k, t := range a.menu.last {
		if now.Sub(t) >= menuTitleGap {
			delete(a.menu.last, k)
		}
	}
	a.menu.last[id] = now
	a.saveLocked()
	a.mu.Unlock()
	a.poke()
	a.logf("title %d (%s): its subtitles are queued for a check from its menu", id, a.scrub(t.Name))
	return checkAnswer{"queued", "Queued. Each subtitle HolyArrs saved for it is checked against the speech; the status page shows how it went."}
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
