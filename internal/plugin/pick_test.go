package plugin

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
)

// titleJSON is a GET /api/v1/titles/{id}/subtitles answer as HolyArrs writes
// it: the subtitle id comes as "ID" (an embedded struct without a JSON tag).
const titleJSON = `{"wishes":[],"files":[
 {"file_id":311,"item_id":5,"version_id":3,"version_label":"","relative_path":"Tin Harbor (2016)/Tin Harbor (2016).mkv","wish":{},
  "subtitles":[
   {"ID":9001,"CreatedAt":"2026-11-25T08:00:00Z","file_id":311,"language":"en","forced":false,"hearing_impaired":false,"place":"beside","relative_path":"Tin Harbor (2016)/Tin Harbor (2016).en.srt","site":"OpenSubtitles.com","score":85,"score_parts":[],"origin":"fetched","state":"present","sync":{},"tries":0},
   {"ID":9000,"file_id":311,"language":"en","place":"beside","relative_path":"Tin Harbor (2016)/Tin Harbor (2016).en.srt","score":70,"score_parts":[],"origin":"fetched","state":"replaced","sync":{},"tries":0},
   {"ID":9002,"file_id":311,"language":"es","place":"beside","relative_path":"Tin Harbor (2016)/Tin Harbor (2016).es.srt","score_parts":[],"origin":"found","state":"present","sync":{},"tries":0},
   {"ID":9003,"file_id":311,"language":"fr","place":"built_in","track_index":3,"codec":"subrip","score_parts":[],"origin":"found","state":"present","sync":{},"tries":0},
   {"ID":9004,"file_id":311,"language":"de","place":"wish","score_parts":[],"origin":"fetched","state":"wanted","sync":null,"tries":2},
   {"ID":9005,"file_id":311,"language":"pt-BR","place":"beside","relative_path":"Tin Harbor (2016)/Tin Harbor (2016).pt-BR.ass","score":60,"score_parts":[],"origin":"by_hand","state":"present","sync":{"offset_ms":1500,"from_subtitle_id":8000},"tries":0},
   {"ID":9006,"file_id":311,"language":"it","place":"beside","relative_path":"Tin Harbor (2016)/Tin Harbor (2016).it.sub","score":50,"score_parts":[],"origin":"fetched","state":"present","sync":{},"tries":0},
   {"ID":9007,"file_id":311,"language":"nl","place":"beside","relative_path":"Tin Harbor (2016)/Tin Harbor (2016).nl.vtt","score_parts":[],"origin":"by_hand","state":"present","sync":{},"tries":0}
  ]}]}`

func titleFiles(t *testing.T) []FileView {
	t.Helper()
	var out struct{ Files []FileView }
	if err := json.Unmarshal([]byte(titleJSON), &out); err != nil {
		t.Fatal(err)
	}
	return out.Files
}

func defaults() Settings {
	return Settings{ThresholdEpisodes: 96, ThresholdMovies: 86, ThresholdMovies14: 97, Jobs: 1, JobTimeoutMinutes: 180, Transcribe: true, Sync: true}
}

func TestDecodeTitleSubtitles(t *testing.T) {
	f := titleFiles(t)
	if len(f) != 1 || f[0].FileID != 311 || f[0].RelativePath != "Tin Harbor (2016)/Tin Harbor (2016).mkv" || len(f[0].Subtitles) != 8 {
		t.Fatalf("decoded %+v", f)
	}
	r := f[0].Subtitles[0]
	if r.ID != 9001 || r.Score == nil || *r.Score != 85 || r.Origin != "fetched" || r.State != "present" || len(r.Sync) != 0 {
		t.Errorf("row 0 = %+v", r)
	}
}

func TestPickForEvent(t *testing.T) {
	files := titleFiles(t)
	j := Job{EventID: 1, TitleID: 42, Kind: "movie", FileID: 311, Path: "Tin Harbor (2016)/Tin Harbor (2016).en.srt"}
	c, err := pickForEvent(files, j, defaults(), nil)
	if err != nil {
		t.Fatal(err)
	}
	// The present row is picked, not the replaced one at the same path.
	want := Candidate{SubtitleID: 9001, FileID: 311, VideoRel: "Tin Harbor (2016)/Tin Harbor (2016).mkv",
		SubRel: "Tin Harbor (2016)/Tin Harbor (2016).en.srt", Language: "en", Format: "srt"}
	if c.Score == nil || *c.Score != 85 {
		t.Errorf("score = %v", c.Score)
	}
	c.Score = nil
	if c != want {
		t.Errorf("got %+v, want %+v", c, want)
	}
	for _, bad := range []Job{
		{TitleID: 42, Kind: "movie", FileID: 999, Path: j.Path},                                      // file gone
		{TitleID: 42, Kind: "movie", FileID: 311, Path: "Tin Harbor (2016)/Tin Harbor (2016).x.srt"}, // subtitle gone
		{TitleID: 42, Kind: "movie", FileID: 311, Path: "Tin Harbor (2016)/Tin Harbor (2016).es.srt"},
		{TitleID: 42, Kind: "movie", FileID: 311, Path: "Tin Harbor (2016)/Tin Harbor (2016).pt-BR.ass"},
		{TitleID: 42, Kind: "movie", FileID: 311, Path: "Tin Harbor (2016)/Tin Harbor (2016).it.sub"},
	} {
		if _, err := pickForEvent(files, bad, defaults(), nil); !errors.Is(err, errRule) {
			t.Errorf("%+v: err = %v, want a rule", bad, err)
		}
	}
}

func row(mut func(*SubRow)) SubRow {
	p, score := "A/A.en.srt", 50
	r := SubRow{ID: 1, Place: "beside", State: "present", RelativePath: &p, Origin: "fetched", Score: &score, Sync: map[string]any{}}
	if mut != nil {
		mut(&r)
	}
	return r
}

func made(m string) func(*SubRow) { return func(r *SubRow) { r.Made = &m } }

func TestCheckRowRules(t *testing.T) {
	set := defaults()
	score := func(n int) func(*SubRow) { return func(r *SubRow) { r.Score = &n } }
	path := func(p string) func(*SubRow) { return func(r *SubRow) { r.RelativePath = &p } }
	cases := []struct {
		name   string
		r      SubRow
		kind   string
		manual bool
		rule   string // "" means it passes
	}{
		{"fetched, low score", row(nil), "movie", false, ""},
		{"by_hand", row(func(r *SubRow) { r.Origin = "by_hand" }), "movie", false, ""},
		{"found: not saved by HolyArrs", row(func(r *SubRow) { r.Origin = "found" }), "movie", false, "HolyArrs didn't save it"},
		{"found, manual run too", row(func(r *SubRow) { r.Origin = "found" }), "", true, "HolyArrs didn't save it"},
		{"already synced", row(func(r *SubRow) { r.Sync = map[string]any{"offset_ms": 100.0} }), "movie", false, "already changed"},
		{"null sync is not synced", row(func(r *SubRow) { r.Sync = nil }), "movie", false, ""},
		{"built in", row(func(r *SubRow) { r.Place = "built_in" }), "movie", false, "not a file beside"},
		{"wish", row(func(r *SubRow) { r.Place = "wish" }), "movie", false, "not a file beside"},
		{"replaced", row(func(r *SubRow) { r.State = "replaced" }), "movie", false, "not present"},
		{"no path", row(func(r *SubRow) { r.RelativePath = nil }), "movie", false, "no path"},
		{".sub", row(path("A/A.en.sub")), "movie", false, ".sub"},
		{".sup", row(path("A/A.en.sup")), "movie", false, ".sup"},
		{".ASS upper case", row(path("A/A.en.ASS")), "movie", false, ""},
		{".vtt", row(path("A/A.en.vtt")), "movie", false, ""},
		{".ssa", row(path("A/A.en.ssa")), "movie", false, ""},
		{"episode 96 skipped", row(score(96)), "episode", false, "threshold 96"},
		{"episode 95 checked", row(score(95)), "episode", false, ""},
		{"movie 86 skipped", row(score(86)), "movie", false, "threshold 86"},
		{"movie 85 checked", row(score(85)), "movie", false, ""},
		{"movie 90 is under the episode threshold but skipped", row(score(90)), "movie", false, "threshold 86"},
		{"no score is checked", row(func(r *SubRow) { r.Score = nil }), "episode", false, ""},
		{"manual ignores score", row(score(100)), "", true, ""},
		{"manual keeps the sync rule", row(func(r *SubRow) { r.Sync = map[string]any{"offset_ms": 1.0} }), "", true, "already changed"},
		{"written from the audio", row(made("transcribed")), "movie", false, "written from the audio"},
		{"written from the audio, manual run too", row(made("transcribed")), "", true, "written from the audio"},
		{"translated is still checked", row(made("translated")), "movie", false, ""},
	}
	for _, c := range cases {
		err := checkRow(c.r, c.kind, set, c.manual, nil)
		switch {
		case c.rule == "" && err != nil:
			t.Errorf("%s: %v, want it to pass", c.name, err)
		case c.rule != "" && (!errors.Is(err, errRule) || !strings.Contains(err.Error(), c.rule)):
			t.Errorf("%s: %v, want a rule naming %q", c.name, err, c.rule)
		}
	}
}

func TestCheckRowThresholdSettings(t *testing.T) {
	set := defaults()
	set.ThresholdMovies, set.ThresholdEpisodes = 101, 0
	if err := checkRow(row(func(r *SubRow) { n := 100; r.Score = &n }), "movie", set, false, nil); err != nil {
		t.Errorf("threshold 101 must never skip: %v", err)
	}
	if err := checkRow(row(func(r *SubRow) { n := 0; r.Score = &n }), "episode", set, false, nil); err == nil {
		t.Error("threshold 0 must skip every scored subtitle")
	}
}

func TestPickForTitle(t *testing.T) {
	got, skipped := pickForTitle(titleFiles(t), defaults(), nil)
	if len(got) != 2 || got[0].SubtitleID != 9001 || got[1].SubtitleID != 9007 || got[1].Format != "vtt" {
		t.Errorf("picked %+v, want 9001 and 9007", got)
	}
	// 9002 found, 9005 synced, 9006 .sub. The replaced row, the track inside
	// the video and the wish are not files to report.
	if len(skipped) != 3 || !strings.Contains(skipped[0], "9002") || !strings.Contains(skipped[1], "9005") || !strings.Contains(skipped[2], "9006") {
		t.Errorf("skipped %q", skipped)
	}
}

// A retry from check_titles is one subtitle, still without the score rule.
func TestPickForRetry(t *testing.T) {
	files := titleFiles(t)
	set := defaults()
	set.ThresholdMovies = 80 // the en.srt scores 85
	j := Job{TitleID: 42, FileID: 311, Path: "Tin Harbor (2016)/Tin Harbor (2016).en.srt", Tries: 1}
	if _, err := pickForEvent(files, j, set, nil); !errors.Is(err, errRule) {
		t.Errorf("event retry over the threshold: %v", err)
	}
	j.Manual = true
	if c, err := pickForEvent(files, j, set, nil); err != nil || c.SubtitleID != 9001 {
		t.Errorf("check_titles retry: %+v, %v", c, err)
	}
	if j.wholeTitle() || !(Job{TitleID: 42, Manual: true}).wholeTitle() {
		t.Error("wholeTitle")
	}
}

// A video renamed in HolyArrs while its subtitle waits keeps its ids, and its
// subtitles keep what follows the video's name; only the job's path is old. A
// retry knows the subtitle's id, which goes before any path.
func TestRenamedWhileWaiting(t *testing.T) {
	files := titleFiles(t)
	f := &files[0]
	f.RelativePath = "Tin Harbor (2016) {tmdb-900042}/Tin Harbor (2016) Bluray.mkv"
	for i, r := range f.Subtitles {
		if r.RelativePath != nil {
			p := strings.Replace(*r.RelativePath, "Tin Harbor (2016)/Tin Harbor (2016)", "Tin Harbor (2016) {tmdb-900042}/Tin Harbor (2016) Bluray", 1)
			f.Subtitles[i].RelativePath = &p
		}
	}
	hindi := "Tin Harbor (2016) {tmdb-900042}/Tin Harbor (2016) Bluray.hi.srt"
	f.Subtitles = append(f.Subtitles, SubRow{ID: 9008, Place: "beside", State: "present", RelativePath: &hindi, Origin: "fetched", Language: "hi"})
	const old = "Tin Harbor (2016)/Tin Harbor (2016)"
	for _, c := range []struct {
		j    Job
		want int64 // 0: none
	}{
		{Job{Path: old + ".en.srt"}, 9001},
		{Job{Path: old + ".nl.vtt"}, 9007},
		{Job{Path: old + ".nl.srt"}, 0},
		{Job{Path: old + ".hi.srt"}, 9008},
		{Job{Path: old + ".en.srt", SubtitleID: 9007}, 9007},
		{Job{Path: old + ".en.srt", SubtitleID: 9000}, 9001}, // replaced since the first try
	} {
		c.j.TitleID, c.j.FileID, c.j.Kind = 42, 311, "movie"
		got, err := pickForEvent(files, c.j, defaults(), nil)
		if got.SubtitleID != c.want || (err == nil) != (c.want != 0) {
			t.Errorf("%+v: %+v, %v; want %d", c.j, got, err, c.want)
		}
	}
	// English for the hard of hearing ends like Hindi.
	english := strings.Replace(hindi, ".hi.srt", ".en.hi.srt", 1)
	f.Subtitles[0].RelativePath = &english
	if c, err := pickForEvent(files, Job{TitleID: 42, FileID: 311, Kind: "movie", Path: old + ".en.hi.srt"}, defaults(), nil); err != nil || c.SubtitleID != 9001 {
		t.Errorf(".en.hi.srt: %+v, %v", c, err)
	}
	if j := retryOf(Job{EventID: 5120, TitleID: 42, FileID: 311, Path: old + ".en.srt"}, Candidate{SubtitleID: 9001, FileID: 311, SubRel: english}); j.SubtitleID != 9001 || j.Path != english {
		t.Errorf("retry %+v", j)
	}
}

// scored builds a row the way HolyArrs scored it. parts is "name:points"
// for each part that gave points; the rest of that scoring's parts gave
// none. HolyArrs 1.4.0 gives every part a state.
func scored(kind string, new14 bool, total int, parts string) func(*SubRow) {
	all := map[[2]bool][]string{
		{false, false}: {"name", "year", "group", "source", "resolution", "codec", "audio", "edition", "as_wished", "trusted", "sync"},
		{false, true}:  {"name", "year", "season", "episode", "group", "source", "resolution", "codec", "as_wished", "trusted", "sync"},
		{true, false}:  {"name", "year", "group", "source", "resolution", "edition", "as_wished", "sync"},
		{true, true}:   {"name", "year", "season", "episode", "group", "source", "as_wished", "sync"},
	}[[2]bool{new14, kind == "episode"}]
	got := map[string]int{}
	for _, f := range strings.Fields(parts) {
		name, pts, _ := strings.Cut(f, ":")
		n, _ := strconv.Atoi(pts)
		got[name] = n
	}
	half := 3 // an unknown frame rate: half the sync part
	if kind == "episode" {
		half = 1
	}
	return func(r *SubRow) {
		r.Score = &total
		r.ScoreParts = nil
		if _, ok := got["hash"]; ok && new14 {
			r.ScoreParts = append(r.ScoreParts, ScorePart{Name: "hash", Matched: true, State: "match"})
		}
		for _, name := range all {
			p := ScorePart{Name: name, Points: got[name], Matched: got[name] > 0}
			if new14 {
				switch {
				case name == "sync" && p.Points == half:
					p.Matched, p.State = false, "unknown"
				case p.Matched:
					p.State = "match"
				default:
					p.State = "mismatch"
				}
			}
			r.ScoreParts = append(r.ScoreParts, p)
		}
	}
}

// The same 18 subtitles scored by HolyArrs 1.3.32 and by 1.4.0 (their own
// ScoreCandidate, on an episode, WEBRip-1080p x265, and a film, WEBRip-2160p
// x265). With the default thresholds the plugin checks the same subtitles on both, except hash
// matches, which 1.4.0 marks as made for this very file.
func TestThresholdByScoring(t *testing.T) {
	set := defaults()
	cases := []struct {
		name  string
		kind  string
		new14 bool
		total int
		parts string
		skip  bool
	}{
		{"M1 by id only, 1.3", "movie", false, 53, "name:34 year:16 as_wished:3", false},
		{"M1 by id only, 1.4", "movie", true, 56, "name:34 year:16 as_wished:3 sync:3", false},
		{"M2 same group, other source, 1.3", "movie", false, 73, "name:34 year:16 group:20 as_wished:3", false},
		{"M2 same group, other source, 1.4", "movie", true, 82, "name:34 year:16 group:20 edition:6 as_wished:3 sync:3", false},
		{"M3 other group and source, fps right, 1.3", "movie", false, 54, "name:34 year:16 as_wished:3 sync:1", false},
		{"M3 other group and source, fps right, 1.4", "movie", true, 65, "name:34 year:16 edition:6 as_wished:3 sync:6", false},
		{"M4 same release, no fps, 1.3", "movie", false, 92, "name:34 year:16 group:20 source:10 resolution:5 codec:4 as_wished:3", true},
		{"M4 same release, no fps, 1.4", "movie", true, 97, "name:34 year:16 group:20 source:14 resolution:1 edition:6 as_wished:3 sync:3", true},
		{"M5 same release, fps right, 1.3", "movie", false, 93, "name:34 year:16 group:20 source:10 resolution:5 codec:4 as_wished:3 sync:1", true},
		{"M5 same release, fps right, 1.4", "movie", true, 100, "name:34 year:16 group:20 source:14 resolution:1 edition:6 as_wished:3 sync:6", true},
		{"M6 same group and source, 1080p x264, 1.3", "movie", false, 83, "name:34 year:16 group:20 source:10 as_wished:3", false},
		{"M6 same group and source, 1080p x264, 1.4", "movie", true, 96, "name:34 year:16 group:20 source:14 edition:6 as_wished:3 sync:3", false},
		{"M7 extended cut, fps 25, 1.3", "movie", false, 53, "name:34 year:16 as_wished:3", false},
		{"M7 extended cut, fps 25, 1.4", "movie", true, 53, "name:34 year:16 as_wished:3", false},
		{"M8 trusted WEB-DL, 1.3", "movie", false, 55, "name:34 year:16 as_wished:3 trusted:2", false},
		{"M8 trusted WEB-DL, 1.4", "movie", true, 62, "name:34 year:16 edition:6 as_wished:3 sync:3", false},
		{"M9 other group, same source, 1.3", "movie", false, 73, "name:34 year:16 source:10 resolution:5 codec:4 as_wished:3 sync:1", false},
		{"M9 other group, same source, 1.4", "movie", true, 80, "name:34 year:16 source:14 resolution:1 edition:6 as_wished:3 sync:6", false},
		{"M10 hash match, 1.3", "movie", false, 53, "name:34 year:16 as_wished:3", false},
		{"M10 hash match, 1.4", "movie", true, 100, "hash name:34 year:16 group:20 source:14 resolution:1 edition:6 as_wished:3 sync:6", true},
		{"E1 by id only, 1.3", "episode", false, 90, "name:46 year:22 season:10 episode:10 as_wished:2", false},
		{"E1 by id only, 1.4", "episode", true, 91, "name:46 year:22 season:10 episode:10 as_wished:2 sync:1", false},
		{"E2 by id, fps right, 1.3", "episode", false, 91, "name:46 year:22 season:10 episode:10 as_wished:2 sync:1", false},
		{"E2 by id, fps right, 1.4", "episode", true, 92, "name:46 year:22 season:10 episode:10 as_wished:2 sync:2", false},
		{"E3 other group WEB, 1.3", "episode", false, 92, "name:46 year:22 season:10 episode:10 resolution:1 as_wished:2 sync:1", false},
		{"E3 other group WEB, 1.4", "episode", true, 92, "name:46 year:22 season:10 episode:10 as_wished:2 sync:2", false},
		{"E4 same group and source, no fps, 1.3", "episode", false, 98, "name:46 year:22 season:10 episode:10 group:4 source:2 resolution:1 codec:1 as_wished:2", true},
		{"E4 same group and source, no fps, 1.4", "episode", true, 99, "name:46 year:22 season:10 episode:10 group:4 source:4 as_wished:2 sync:1", true},
		{"E5 same group and source, fps right, 1.3", "episode", false, 99, "name:46 year:22 season:10 episode:10 group:4 source:2 resolution:1 codec:1 as_wished:2 sync:1", true},
		{"E5 same group and source, fps right, 1.4", "episode", true, 100, "name:46 year:22 season:10 episode:10 group:4 source:4 as_wished:2 sync:2", true},
		{"E6 720p, fps 25, 1.3", "episode", false, 92, "name:46 year:22 season:10 episode:10 source:2 as_wished:2", false},
		{"E6 720p, fps 25, 1.4", "episode", true, 94, "name:46 year:22 season:10 episode:10 source:4 as_wished:2", false},
		{"E7 trusted, 1.3", "episode", false, 93, "name:46 year:22 season:10 episode:10 resolution:1 as_wished:2 trusted:1 sync:1", false},
		{"E7 trusted, 1.4", "episode", true, 92, "name:46 year:22 season:10 episode:10 as_wished:2 sync:2", false},
		{"E8 hash match, 1.3", "episode", false, 90, "name:46 year:22 season:10 episode:10 as_wished:2", false},
		{"E8 hash match, 1.4", "episode", true, 100, "hash name:46 year:22 season:10 episode:10 group:4 source:4 as_wished:2 sync:2", true},
	}
	for _, c := range cases {
		r := row(scored(c.kind, c.new14, c.total, c.parts))
		sum := 0
		for _, p := range r.ScoreParts {
			sum += p.Points
		}
		if sum != c.total {
			t.Fatalf("%s: parts sum to %d, not %d", c.name, sum, c.total)
		}
		if got := scoreScale(r.ScoreParts) == scale14; got != c.new14 {
			t.Errorf("%s: read as 1.4 scoring %t", c.name, got)
		}
		err := checkRow(r, c.kind, set, false, nil)
		if skip := errors.Is(err, errRule); skip != c.skip {
			t.Errorf("%s (score %d): skipped %t (%v), want %t", c.name, c.total, skip, err, c.skip)
		}
	}
	// Why movies need their own threshold for 1.4 scores: the old 86 would
	// skip M6, a release of another size that 1.3 had checked.
	set.ThresholdMovies14 = defThresholdMovies
	if err := checkRow(row(scored("movie", true, 96, "name:34 year:16 group:20 source:14 edition:6 as_wished:3 sync:3")), "movie", set, false, nil); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "HolyArrs 1.4 scoring") {
		t.Errorf("M6 on 1.4 scoring with 86: %v", err)
	}
}

func TestScoreScale(t *testing.T) {
	for _, c := range []struct {
		name  string
		parts []ScorePart
		want  int
	}{
		{"none", nil, scaleOld},
		{"no states", []ScorePart{{Name: "name", Points: 34, Matched: true}}, scaleOld},
		{"states", []ScorePart{{Name: "name", Points: 34, Matched: true, State: "match"}, {Name: "sync", Points: 3, State: "unknown"}}, scale14},
		{"a codec part is old even with a state", []ScorePart{{Name: "codec", State: "match"}, {Name: "name", State: "match"}}, scaleOld},
		{"trusted is old", []ScorePart{{Name: "trusted"}}, scaleOld},
		{"hash alone", []ScorePart{{Name: "hash", Matched: true, State: "match"}}, scale14},
	} {
		if got := scoreScale(c.parts); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}
