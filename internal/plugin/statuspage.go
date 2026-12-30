package plugin

import (
	"context"
	"path"
	"runtime/debug"
	"time"
)

// statusData is the status pageServer.file writes into status.html. It
// names files only, never a folder, an address or a token.
type statusData struct {
	Now      int64        `json:"now"`
	Build    string       `json:"build"`
	Settings statusSet    `json:"settings"`
	Server   statusServer `json:"server"`
	Queue    statusQueue  `json:"queue"`
	Syncs    []syncEntry  `json:"syncs"`
	Makes    []makeEntry  `json:"makes"`
	// Refresh is the subtitles that could do with a refresh (lowest fit
	// score first, at most refreshMax), of RefreshTotal.
	Refresh      []indexEntry `json:"refresh"`
	RefreshTotal int          `json:"refresh_total"`
	Data         statusDisk   `json:"data"`
}

type statusSet struct {
	Sync       bool `json:"sync"`
	Transcribe bool `json:"transcribe"`
	CheckOnly  bool `json:"check_only"`
	Recheck    bool `json:"recheck_synced"`
	TurnDown   bool `json:"turn_down_misfits"`
	Refresh    bool `json:"refresh_from_list"`
}

type statusServer struct {
	// State is "unset" with no address, "bad" with one that can't be used,
	// else "up", "busy", "away" or "silent".
	State string `json:"state"`
	Since int64  `json:"since,omitempty"` // Unix seconds, for busy and away
	Until int64  `json:"until,omitempty"` // when a busy pause ends
	Key   bool   `json:"key,omitempty"`   // away, as it wants an API key
	Name  bool   `json:"name,omitempty"`  // away, and at an address that needsName
	// Doing is what uploads now: "writing", "syncing", "checking" or "".
	Doing string `json:"doing,omitempty"`
	// Folders is one line for each Library folder whose audio is uploaded
	// although library_paths names it.
	Folders []string `json:"folders,omitempty"`
}

type statusQueue struct {
	SyncsWaiting  int        `json:"syncs_waiting"`
	SyncsRunning  int        `json:"syncs_running"`
	MakesWaiting  int        `json:"makes_waiting"`
	Making        *statusRun `json:"making,omitempty"`
	ChecksWaiting int        `json:"checks_waiting"`
	// Later is how many jobs a full queue put off until there is room.
	Later int `json:"later,omitempty"`
	// Dropped is how many jobs were dropped for good, the last at DroppedAt
	// (Unix seconds).
	Dropped   int   `json:"dropped,omitempty"`
	DroppedAt int64 `json:"dropped_at,omitempty"`
	// Uploads waiting for the server, by what they are for.
	UploadsWaiting map[string]int `json:"uploads_waiting"`
}

type statusRun struct {
	File     string `json:"file"`
	Language string `json:"language"`
}

type statusDisk struct {
	Total       int64      `json:"total"`
	TotalApprox bool       `json:"total_approx,omitempty"`
	Parts       []dataPart `json:"parts"`
}

// doingWords names what holds the upload slot, for the page.
var doingWords = [nPrios]string{prioMake: "writing", prioSync: "syncing", prioDetect: "checking"}

// statusData builds the status page's data.
func (a *app) statusData() any {
	d := statusData{Now: time.Now().Unix(),
		Settings: statusSet{Sync: a.set.Sync, Transcribe: a.set.Transcribe, CheckOnly: a.set.CheckOnly, Recheck: a.set.RecheckSynced, TurnDown: a.set.TurnDown, Refresh: a.set.RefreshList}}
	if info, ok := debug.ReadBuildInfo(); ok {
		d.Build = buildHash(info)
	}
	if a.set.ASRURL == "" {
		d.Server.State = "unset"
		if a.set.ASRURLBad {
			d.Server.State = "bad"
		}
	} else {
		q := a.queue.look(context.Background())
		d.Server.State, d.Server.Key = q.State, q.WantsKey
		d.Server.Name = q.State == "away" && !q.WantsKey && needsName(a.set.ASRURL)
		if !q.Since.IsZero() {
			d.Server.Since = q.Since.Unix()
		}
		if !q.Until.IsZero() {
			d.Server.Until = q.Until.Unix()
		}
		if q.Uploading {
			d.Server.Doing = doingWords[q.Holder]
		}
		d.Server.Folders = a.library.lines()
		d.Queue.UploadsWaiting = map[string]int{}
		for p, n := range q.Waiting {
			if n > 0 {
				d.Queue.UploadsWaiting[doingWords[p]] = n
			}
		}
	}
	a.mu.Lock()
	d.Queue.SyncsRunning = len(a.inFlight)
	d.Queue.SyncsWaiting = max(len(a.st.Pending)-len(a.inFlight), 0) + len(a.st.Left)
	d.Queue.Later = len(a.st.Later)
	d.Queue.Dropped, d.Queue.DroppedAt = a.st.droppedNow()
	a.mu.Unlock()
	if a.site != nil {
		n, r := a.site.queued()
		d.Queue.MakesWaiting = n
		if r != nil {
			d.Queue.Making = &statusRun{File: a.labels.inFolder(path.Base(r.Path), r.Folder), Language: r.Language}
		}
	}
	if a.detect != nil {
		d.Queue.ChecksWaiting = a.detect.waiting()
	}
	d.Syncs, d.Makes = a.status.recent()
	// The page links a row to its report by this id: a check that ended
	// before it heard anything left none.
	for i := range d.Syncs {
		if a.reports == nil || !a.reports.has(d.Syncs[i].SubtitleID) {
			d.Syncs[i].SubtitleID = 0
		}
	}
	// Each row's video by name; HolyArrs is asked once per title a while
	// (titlelabel.go), and a slow answer leaves the rest unnamed.
	ctx, cancel := context.WithTimeout(context.Background(), labelWait)
	for i := range d.Syncs {
		if ctx.Err() == nil {
			d.Syncs[i].Label = a.labels.label(ctx, d.Syncs[i].TitleID, d.Syncs[i].FileID, d.Syncs[i].File, d.Syncs[i].Folder)
		}
	}
	// A transcription knows its title once HolyArrs saved the subtitle
	// (its written report's title id); one still unsaved stays by file.
	for i := range d.Makes {
		if ctx.Err() == nil && a.reports != nil {
			t := a.reports.writeTitle(d.Makes[i].FileID, d.Makes[i].Language)
			d.Makes[i].Label = a.labels.label(ctx, t, d.Makes[i].FileID, d.Makes[i].File, d.Makes[i].Folder)
		}
	}
	cancel()
	d.Refresh = []indexEntry{}
	if a.reports != nil {
		d.Refresh, d.RefreshTotal = a.reports.refreshList(refreshMax)
		for i := range d.Refresh {
			if a.set.RefreshList {
				d.Refresh[i].Action = a.refreshAction(d.Refresh[i])
			}
		}
	}
	var total dataPart
	total, d.Data.Parts = dataUsage(a.dataDir)
	d.Data.Total, d.Data.TotalApprox = total.Bytes, total.Approx
	return d
}
