package plugin

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestLabeler(t *testing.T) {
	ctx := context.Background()
	ft := &fakeTitle{row: siteRow(), kind: "show", version: "Main",
		episodes: []EpisodeInfo{{ID: 77, Season: 1, Episode: 4, Name: "Beloved"}}}
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	var logged []string
	l := newLabeler(ft.server(t), func() time.Time { return now }, func(f string, a ...any) { logged = append(logged, f) })
	// An episode's file: the show, the episode, and no "Main" for the only
	// Version. A file the title doesn't have: the show alone.
	if got := l.label(ctx, 7, 70); got != "Film · S01E04 · Beloved" {
		t.Errorf("episode: %q", got)
	}
	if got := l.label(ctx, 7, 0); got != "Film" {
		t.Errorf("no file: %q", got)
	}
	// Kept a while: HolyArrs isn't asked again.
	gets := ft.gets.Load()
	ft.kind = "movie"
	if got := l.label(ctx, 7, 70); got != "Film · S01E04 · Beloved" || ft.gets.Load() != gets {
		t.Errorf("kept: %q, %d reads", got, ft.gets.Load()-gets)
	}
	// Read again later: a movie is named by its title.
	now = now.Add(labelTTL)
	if got := l.label(ctx, 7, 70); got != "Film" {
		t.Errorf("movie: %q", got)
	}
	// HolyArrs failing: no label, and asked again after a minute.
	ft.kind = "fail"
	now = now.Add(labelTTL)
	if got := l.label(ctx, 7, 70); got != "" || len(logged) == 0 || !strings.Contains(logged[len(logged)-1], "reading its name") {
		t.Errorf("failed: %q, %v", got, logged)
	}
	ft.kind = "movie"
	now = now.Add(labelFailTTL)
	if got := l.label(ctx, 7, 70); got != "Film" {
		t.Errorf("after the failure: %q", got)
	}
	// The files not read: the title's name, read again after a minute.
	ft.kind, ft.filesFail = "show", true
	now = now.Add(labelTTL)
	if got := l.label(ctx, 7, 70); got != "Film" {
		t.Errorf("no files: %q", got)
	}
	ft.filesFail = false
	now = now.Add(labelFailTTL)
	if got := l.label(ctx, 7, 70); got != "Film · S01E04 · Beloved" {
		t.Errorf("files again: %q", got)
	}
	if got := (*labeler)(nil).label(ctx, 7, 70); got != "" {
		t.Errorf("nil: %q", got)
	}
}

func TestVersionCount(t *testing.T) {
	if n := versionCount([]FileView{{VersionLabel: "Main"}, {VersionLabel: "Main"}}); n != 1 {
		t.Errorf("one: %d", n)
	}
	if n := versionCount([]FileView{{VersionLabel: "Main"}, {VersionLabel: "4K"}}); n != 2 {
		t.Errorf("two: %d", n)
	}
}

// The status page's recent syncs and a report are named by the labeler.
func TestStatusAndReportLabels(t *testing.T) {
	ctx := context.Background()
	a, ft, _ := oneRig(t, siteRow())
	ft.kind, ft.episodes = "show", []EpisodeInfo{{ID: 77, Season: 1, Episode: 4, Name: "Beloved"}}
	a.status.addSync(syncEntry{At: 1, TitleID: 7, FileID: 70, SubtitleID: 700, Language: "en", File: "Film.en.srt", Outcome: "left alone"})
	d := a.statusData().(statusData)
	if len(d.Syncs) != 1 || d.Syncs[0].Label != "Film · S01E04 · Beloved" {
		t.Errorf("syncs: %+v", d.Syncs)
	}
	a.reports.put(&syncReport{SubtitleID: 700, TitleID: 7, FileID: 70, Language: "en", File: "Film.en.srt", Outcome: "left alone"})
	f := a.pages.ask(ctx, "report-700.js")
	if f.Status != 200 || !strings.Contains(string(f.Body), `"label":"Film · S01E04 · Beloved"`) {
		t.Errorf("report: %d %s", f.Status, f.Body)
	}
	// Only served: the saved report has no label.
	if r, ok := a.reports.get(700); !ok || r.Label != "" {
		t.Errorf("saved: %+v", r)
	}
}
