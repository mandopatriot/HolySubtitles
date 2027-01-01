package plugin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Refreshing from the status page's "Could do with a refresh" list, with
// refresh_from_list on. A subtitle the plugin is sure scores under
// refreshActBelow can be turned down so HolyArrs looks for another (one
// HolyArrs fetched from a site on its own, made by a person), or written
// again from the audio (one this plugin wrote). Both go through HolyArrs's
// turn-down, which History records. Subtitles chosen by hand, machine
// translations and forced subtitles are only ever reported.
//
// The bar is far below the list's: on the 42-title evaluation every check
// scoring under 40 with high sureness had most lines over a second off
// (TestRefreshOnEvaluation).
const (
	refreshActBelow = 40
	refreshPerRun   = 3  // subtitles one "Refresh the lowest" press acts on
	refreshPerDay   = 10 // actions in any 24 hours, kept across restarts
	// refreshStart is how long one press may start subtitles: HolyArrs waits
	// 10 s for the page's answer, and one subtitle is two or three calls.
	refreshStart = 6 * time.Second
)

// refreshAsk is the file a page loads to act: refresh-<report>.js for one
// subtitle (its report's name: a subtitle id, or w<file id>-<language>),
// or refresh-all.js for the lowest that qualify.
var refreshAsk = regexp.MustCompile(`^refresh-(all|[1-9][0-9]{0,11}|w[1-9][0-9]{0,11}-[a-z]{2,3}(?:-[A-Za-z0-9]{2,8})?)\.js$`)

// refreshAnswer is what the page shows after an action.
type refreshAnswer struct {
	Key string `json:"key"`
	// State: "done", "would" (Check only), "off", "limited", "refused" or
	// "failed".
	State string `json:"state"`
	Text  string `json:"text"`
}

// action says what a refresh would do to e: "turn down", "write again", or
// "" when it is only reported.
func (e indexEntry) action() string {
	if e.Sure != "high" || e.Score >= refreshActBelow || e.Outcome == "failed" || e.Outcome == "turned down" || e.Outcome == "written again" {
		return ""
	}
	switch e.Kind {
	case "site":
		return "turn down"
	case "written":
		return "write again"
	}
	return ""
}

// refreshAction is e.action with this app's settings: with writing off
// nothing would take the place of a subtitle turned down to be written again.
func (a *app) refreshAction(e indexEntry) string {
	act := e.action()
	if act == "write again" && a.site == nil {
		return ""
	}
	return act
}

// gen is a written subtitle's generation by its v1 key.
func (a *app) gen(base string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.st.Gens[base]
}

// gens works the generations out again from the written reports, for a
// damaged state.json: without them the plugin would offer the name HolyArrs
// turned down, and HolyArrs never takes that again for the video.
func (s *reportStore) gens() map[string]int {
	gens := map[string]int{}
	ents, _ := os.ReadDir(s.dir)
	for _, e := range ents {
		id, lang, ok := parseWriteName(e.Name())
		if !ok {
			continue
		}
		rep, ok := s.getWrite(id, lang)
		if !ok {
			continue
		}
		k, err := parseKey(rep.Key)
		if err != nil {
			continue
		}
		if rep.Outcome == "written again" {
			k.Gen++ // turned down since, so the next one was offered
		}
		if k.Gen > gens[k.base()] {
			gens[k.base()] = k.Gen
		}
	}
	return gens
}

// refresh acts on the report named key ("all" for the lowest that
// qualify), for the page's ask.
func (a *app) refresh(ctx context.Context, key string) refreshAnswer {
	ans := refreshAnswer{Key: key}
	if !a.set.RefreshList {
		ans.State, ans.Text = "off", "Refresh subtitles that fit badly is off in this plugin's settings."
		return ans
	}
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	now := a.clock()
	a.mu.Lock()
	kept := a.st.RefreshActs[:0]
	for _, t := range a.st.RefreshActs {
		// Times ahead of the clock (it was set back, or the state is bad)
		// are dropped, not counted until they pass.
		if age := now.Sub(time.UnixMilli(t)); age >= 0 && age < 24*time.Hour {
			kept = append(kept, t)
		}
	}
	a.st.RefreshActs = kept
	left := max(refreshPerDay-len(kept), 0)
	a.mu.Unlock()
	if left <= 0 && !a.set.CheckOnly {
		ans.State, ans.Text = "limited", fmt.Sprintf("%d subtitles were refreshed in the last 24 hours, the most. Try again later.", refreshPerDay)
		return ans
	}
	// The whole list, so subtitles without a button can't crowd out ones
	// with one.
	list, _ := a.reports.refreshList(2 * reportsKeep)
	var todo []indexEntry
	for _, e := range list {
		if a.refreshAction(e) != "" && (key == "all" || strings.TrimSuffix(e.Key, ".json") == key) {
			todo = append(todo, e)
		}
	}
	n := min(refreshPerRun, left)
	if a.set.CheckOnly {
		n = refreshPerRun
	}
	if key != "all" {
		n = min(n, 1)
	}
	if len(todo) == 0 {
		if e, ok := a.reports.entry(key + ".json"); ok && (e.Outcome == "turned down" || e.Outcome == "written again") {
			ans.State, ans.Text = "refused", fmt.Sprintf("%s (%s) was already turned down", e.File, e.Language)
			if e.Outcome == "written again" {
				ans.Text += " to be written again"
			}
			ans.Text += "; HolyArrs looks for another."
			return ans
		}
		ans.State, ans.Text = "refused", fmt.Sprintf("Nothing to refresh: only subtitles the plugin is sure score under %d are, and only ones from a site or written from the audio.", refreshActBelow)
		return ans
	}
	// Those their own report rules out go last: each still costs a question,
	// as HolyArrs may not have it any more, but none keeps the time from one
	// that can be refreshed. Nor does one that an earlier press left as it was.
	out, rank, fresh := map[string]error{}, map[string]int{}, false
	for _, e := range todo {
		if _, _, err := a.byReport(e); err != nil {
			out[e.Key], rank[e.Key] = err, 2
		} else if at, ok := a.refreshLeft[e.Key]; ok && at == e.At {
			rank[e.Key] = 1
		} else {
			fresh = true
		}
	}
	if key == "all" && !fresh || a.refreshLeft == nil { // all had their turn: from the start
		a.refreshLeft = map[string]int64{}
	}
	slices.SortStableFunc(todo, func(x, y indexEntry) int { return cmp.Compare(rank[x.Key], rank[y.Key]) })
	var lines []string
	done, failed, refused, gone, tried, more := 0, 0, 0, 0, 0, 0
	refuse := func(e indexEntry, err error) {
		if refused++; refused <= refreshPerRun {
			lines = append(lines, fmt.Sprintf("%s: %v.", e.File, err))
		} else {
			more++
		}
	}
	// HolyArrs answers for a whole title, and noteGone notes what is gone of it.
	isGone := func(e indexEntry) bool {
		now, ok := a.reports.entry(e.Key)
		return ok && now.Gone
	}
	for i, e := range todo {
		if tried == n {
			break
		}
		if key == "all" && isGone(e) {
			gone++
			continue
		}
		if i > 0 && a.clock().Sub(now) >= refreshStart {
			waiting := 0
			for _, e := range todo[i:] {
				if isGone(e) {
					gone++
				} else if err := out[e.Key]; err != nil {
					refuse(e, err)
				} else if waiting < n-tried {
					waiting++
				}
			}
			if waiting == 0 {
				break
			}
			rest := fmt.Sprintf("%d more weren't started; press again for them.", waiting)
			if waiting == 1 {
				rest = "1 more wasn't started; press again for it."
			}
			lines = append(lines, "HolyArrs was slow to answer, so "+rest)
			break
		}
		text, err := a.refreshOne(ctx, e)
		if err != nil {
			a.refreshLeft[e.Key] = e.At
		}
		// One that can't be refreshed takes no turn from the next: it would
		// be the lowest again at every press.
		if errors.Is(err, errRefreshGone) && key == "all" {
			gone++
			continue
		}
		if errors.Is(err, errRefreshRefused) && key == "all" {
			refuse(e, err)
			continue
		}
		tried++
		switch {
		case errors.Is(err, errRefreshRefused):
			lines = append(lines, fmt.Sprintf("%s: %v.", e.File, err))
		case err != nil:
			failed++
			lines = append(lines, fmt.Sprintf("%s: %v.", e.File, err))
		default:
			done++
			lines = append(lines, text)
		}
	}
	if more > 0 {
		lines = append(lines, fmt.Sprintf("%d more were left as they are too.", more))
	}
	if gone > 0 {
		was := "subtitles were"
		if gone == 1 {
			was = "subtitle was"
		}
		lines = append(lines, fmt.Sprintf("%d %s replaced or removed since the check and left the list.", gone, was))
	}
	ans.Text = a.scrub(strings.Join(lines, " ")) // an error can hold HolyArrs's address
	switch {
	case a.set.CheckOnly && done > 0:
		ans.State = "would"
	case done > 0:
		ans.State = "done"
	case failed == 0:
		ans.State = "refused"
	default:
		ans.State = "failed"
	}
	return ans
}

// errRefreshRefused: the subtitle changed since its check, or isn't one
// that may be refreshed. Nothing was done.
var errRefreshRefused = errors.New("left as it is")

// errRefreshGone: HolyArrs doesn't have the subtitle any more.
var errRefreshGone = fmt.Errorf("%w: it was replaced or removed since its check", errRefreshRefused)

// errRefreshShared: a turn-down would take the file from every video that has it.
var errRefreshShared = fmt.Errorf("%w: another video has the same subtitle file, and it may fit that one", errRefreshRefused)

// refreshOne turns down, or writes again, the subtitle of e, after
// checking with HolyArrs that it is still the one checked.
func (a *app) refreshOne(ctx context.Context, e indexEntry) (string, error) {
	if e.TitleID <= 0 || e.SubtitleID <= 0 {
		return "", fmt.Errorf("%w: the plugin didn't see HolyArrs save it", errRefreshRefused)
	}
	files, err := a.ha.TitleSubtitles(ctx, e.TitleID)
	if ae := (*APIError)(nil); errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		// The title is gone, and its subtitles with it. HolyArrs answers
		// this too when its own read failed: then they are listed again
		// after the title's next check.
		files, err = nil, nil
	}
	if err != nil {
		return "", fmt.Errorf("reading the title's subtitles: %w", err)
	}
	a.reports.noteGone(e.TitleID, files)
	var row *SubRow
	video := ""
	for _, f := range files {
		for i := range f.Subtitles {
			r := &f.Subtitles[i]
			if r.FileID == e.FileID && r.State == "present" && (r.ID == e.SubtitleID || e.NowID != 0 && r.ID == e.NowID) {
				row, video = r, f.RelativePath
			}
		}
	}
	if row == nil {
		return "", errRefreshGone
	}
	if err := a.asChecked(e, files, video, row); err != nil {
		return "", err
	}
	loc, _ := locateIn(a.folders, files, video, *row.RelativePath) // asChecked found it
	shared := len(sharing(a.folders, loc.Folder, files, *row)) > 0
	why := fmt.Sprintf("fit score %d of 100 (%s), from the status page's refresh list", e.Score, e.Why)
	switch e.action() {
	case "turn down":
		if row.Forced || row.Origin != "fetched" || row.SiteKey == nil || *row.SiteKey == "" || row.Made != nil {
			return "", fmt.Errorf("%w: only a subtitle HolyArrs fetched from a site on its own, made by a person, is turned down", errRefreshRefused)
		}
		if shared {
			return "", errRefreshShared
		}
		if a.set.CheckOnly {
			return fmt.Sprintf("Check only: would turn down %s (%s), so HolyArrs looks for another.", e.File, e.Language), nil
		}
		if err := a.ha.TurnDown(ctx, row.ID, "HolySubtitles: "+why); err != nil {
			return "", fmt.Errorf("turning it down: %w", err)
		}
		a.refreshed(e, row.ID, "turned down", "turned down: "+why+"; HolyArrs looks for another")
		return fmt.Sprintf("Turned down %s (%s); HolyArrs looks for another.", e.File, e.Language), nil
	case "write again":
		if row.Forced || row.Made == nil || *row.Made != madeTranscribed || row.SiteKey == nil {
			return "", fmt.Errorf("%w: it isn't the subtitle this plugin wrote", errRefreshRefused)
		}
		// This plugin never syncs what it wrote: someone else did.
		if row.Origin != "fetched" || len(row.Sync) > 0 {
			return "", fmt.Errorf("%w: a person chose it or changed its timing", errRefreshRefused)
		}
		if shared {
			return "", errRefreshShared
		}
		k, err := parseKey(*row.SiteKey)
		if err != nil {
			return "", fmt.Errorf("%w: %v", errRefreshRefused, err)
		}
		// Turned down now, the video would be without a subtitle until the
		// server is back.
		if !a.queue.answers(ctx) {
			return "", fmt.Errorf("%w: the Whisper server can't be reached, so no new one can be written. Try again when it is back", errRefreshRefused)
		}
		if a.set.CheckOnly {
			return fmt.Sprintf("Check only: would write %s (%s) again from the audio.", e.File, e.Language), nil
		}
		// The next search offers the next generation's key; the old one is
		// turned down so HolyArrs looks again and takes it, or a better one.
		base := k.base()
		a.mu.Lock()
		if a.st.Gens == nil {
			a.st.Gens = map[string]int{}
		}
		prev := a.st.Gens[base]
		next := max(prev, k.Gen) + 1
		a.st.Gens[base] = next
		a.saveLocked()
		a.mu.Unlock()
		if err := a.ha.TurnDown(ctx, row.ID, "HolySubtitles: "+why+"; written again from the audio"); err != nil {
			// Only on a definite no: when the answer was lost, HolyArrs may
			// have turned it down, and it never picks the old key again.
			var ae *APIError
			no := errors.As(err, &ae) && ae.Status < 500
			a.mu.Lock()
			if no && a.st.Gens[base] == next { // only our own step goes back
				a.st.Gens[base] = prev
				a.saveLocked()
			}
			a.mu.Unlock()
			return "", fmt.Errorf("turning it down to write it again: %w", err)
		}
		a.refreshed(e, row.ID, "written again", "written again: "+why+"; HolyArrs searches again and this plugin writes a new one")
		return fmt.Sprintf("Writing %s (%s) again: HolyArrs searches again, and this plugin writes a new one when HolyArrs takes it.", e.File, e.Language), nil
	}
	return "", fmt.Errorf("%w: only subtitles from a site or written from the audio are refreshed", errRefreshRefused)
}

// byReport is what e's report says its files held, or why it alone rules out
// that anything is done. It asks nobody.
func (a *app) byReport(e indexEntry) (want string, seen fileStamp, err error) {
	if e.Kind == "written" {
		if rep, ok := a.reports.getWrite(e.FileID, e.Language); ok {
			want = rep.SHA256
		}
		return want, seen, nil
	}
	if rep, ok := a.reports.get(e.SubtitleID); ok {
		if rep.At != e.At || rep.Outcome != e.Outcome {
			return "", seen, fmt.Errorf("%w: it was checked again just now", errRefreshRefused)
		}
		if rep.MaybeSpeed != "" {
			return "", seen, fmt.Errorf("%w: it may run at another speed than the video", errRefreshRefused)
		}
		if rep.Unsent != nil && rep.Unsent.Why == unsentShared {
			return "", seen, fmt.Errorf("%w: it only needed a sync, which wasn't made as another video had the same subtitle file. Once each has its own, check it again", errRefreshRefused)
		}
		if rep.Kept { // the same check made again hears the video (heardUse)
			return "", seen, fmt.Errorf("%w: it was checked by what was heard of its video earlier. Check it again first, then the video is heard anew", errRefreshRefused)
		}
		if rep.Rules > 0 && rep.Video == (fileStamp{}) {
			return "", seen, fmt.Errorf("%w: its video's size and time couldn't be read when it was checked, so the video may have changed since. Check it again first", errRefreshRefused)
		}
		want, seen = rep.SHA256, rep.Video
	}
	if want == "" || seen == (fileStamp{}) {
		return "", seen, fmt.Errorf("%w: it was checked by an earlier version, which didn't note what the files held, so they may have changed since. Check it again first", errRefreshRefused)
	}
	return want, seen, nil
}

// asChecked refuses unless the file of row, and its video, are still the ones
// e's report is about, and when the report is of one that nothing turns down.
// A person may have repaired it or put another in its place, which keeps its
// row, and HolyArrs gives an id out again after a restore. A written one is
// only replaced by one made from the video as it is now, so a changed video
// is no reason there.
func (a *app) asChecked(e indexEntry, files []FileView, video string, row *SubRow) error {
	want, seen, err := a.byReport(e)
	if err != nil {
		return err
	}
	var loc Located
	var sum [32]byte
	err = errors.New("HolyArrs gives no path")
	if row.RelativePath != nil {
		loc, err = locateIn(a.folders, files, video, *row.RelativePath)
	}
	if err == nil {
		_, sum, err = readSub(loc.Sub)
	}
	if err != nil {
		a.logf("refresh list: %s: %v", e.File, err)
		return fmt.Errorf("%w: its file can't be read, so it may have changed since its check", errRefreshRefused)
	}
	same := fmt.Sprintf("%x", sum) == want
	if want == "" || want == "not known" { // the second from 2.2.1 to 2.4.0
		// A written subtitle that is never checked again, and whose file wasn't
		// noted as HolyArrs saved it: unless the file has the time of that
		// save, a person may have repaired it.
		same = row.asSaved(loc.Sub)
	}
	if !same {
		return fmt.Errorf("%w: its file changed since its check", errRefreshRefused)
	}
	if e.Kind == "written" {
		return nil
	}
	if now, ok := stampOf(loc.Video); !ok || now != seen {
		return fmt.Errorf("%w: its video changed since its check", errRefreshRefused)
	}
	return nil
}

// asSaved says whether r's file, at p, still has the time of HolyArrs's save.
func (r *SubRow) asSaved(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && r.SavedAt != nil && r.SavedAt.Sub(fi.ModTime()).Abs() < time.Minute
}

// refreshed records an action: in the day's count, on the status page and
// in the report's index entry, which takes it off the list.
func (a *app) refreshed(e indexEntry, id int64, outcome, note string) {
	now := a.clock()
	a.mu.Lock()
	a.st.RefreshActs = append(a.st.RefreshActs, now.UnixMilli())
	a.saveLocked()
	a.mu.Unlock()
	a.reports.setOutcome(e.Key, outcome)
	a.status.addSync(syncEntry{At: now.Unix(), TitleID: e.TitleID, FileID: e.FileID, SubtitleID: e.SubtitleID, Language: e.Language, File: e.File, Outcome: outcome, Note: note})
	a.logf("refresh list: %s (%s), subtitle %d: %s", e.File, e.Language, id, note)
}

// refreshFile answers a page's refresh ask, or nil when path isn't one.
func (p *pageServer) refreshFile(ctx context.Context, path string) *pageFile {
	m := refreshAsk.FindStringSubmatch(path)
	if m == nil {
		return nil
	}
	if p.refresh == nil {
		return &pageFile{Status: http.StatusNotFound}
	}
	b, _ := json.Marshal(p.refresh(ctx, m[1]))
	return &pageFile{Status: http.StatusOK, Type: typeJS, Body: append(append([]byte("whisperRefreshAnswer("), b...), ");\n"...)}
}
