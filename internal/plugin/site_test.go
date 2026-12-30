package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"whisper-subtitles/internal/media"
)

func track(num uint64, lang, codec string, bps int64) media.Track {
	return media.Track{Number: num, Audio: true, Enabled: true, CodecID: codec, Language: lang, BPS: bps}
}

// tracksOnly is a video known only by its tracks, as search reads it.
type tracksOnly []media.Track

func (v tracksOnly) Duration() int64          { return 3_600_000 }
func (v tracksOnly) AllTracks() []media.Track { return v }
func (v tracksOnly) Extract(media.Track, int64, int64, int64, io.Writer) (media.Window, error) {
	return media.Window{}, errors.New("search must not read audio")
}

type searchRig struct {
	s     *searcher
	ask   searchAsk
	opens atomic.Int32
	log   *syncBuf
	fi    os.FileInfo
}

func newSearchRig(t *testing.T, tracks ...media.Track) *searchRig {
	t.Helper()
	lib, shows := t.TempDir(), t.TempDir()
	p := filepath.Join(lib, "Tin Harbor (2016)/Tin Harbor (2016).mkv")
	touch(t, p)
	touch(t, filepath.Join(shows, "S/S01E01.mkv"))
	fi, _ := os.Stat(p)
	r := &searchRig{log: &syncBuf{}, fi: fi}
	set := defaults()
	set.ASRURL = "http://whisper.test:9000"
	open := func(string) (video, io.Closer, error) {
		r.opens.Add(1)
		return tracksOnly(tracks), io.NopCloser(nil), nil
	}
	r.s = &searcher{set: set, folders: []Folder{{"movies", lib}, {"shows", shows}}, tracks: newTrackCache(open), wait: searchWait,
		logf: func(f string, a ...any) { fmt.Fprintf(r.log, f+"\n", a...) }}
	r.ask = searchAsk{Kind: "movie", Title: "Tin Harbor", Languages: []string{"en"}, FileID: 4182, Folder: "movies", Path: "Tin Harbor (2016)/Tin Harbor (2016).mkv"}
	return r
}

func (r *searchRig) langs() []string {
	var out []string
	for _, o := range r.s.search(context.Background(), r.ask) {
		out = append(out, o.Language)
	}
	return out
}

func TestSearchOffers(t *testing.T) {
	r := newSearchRig(t,
		track(1, "eng", "A_TRUEHD", 0), track(2, "eng", "A_AC3", 0), // lossless and lossy English
		track(3, "fre", "A_AC3", 0),
		media.Track{Number: 4, Audio: true, Enabled: true, CodecID: "A_AC3", Language: "ger", Commentary: true},
		media.Track{Number: 5, Audio: true, Enabled: true, CodecID: "A_AC3", Language: "spa", Name: "Audio Description"},
		media.Track{Number: 6, Audio: true, Enabled: true, CodecID: "A_AC3", Language: "ita", Described: true},
		track(7, "und", "A_AAC", 0),
		track(8, "jpn", "A_PCM/INT/LIT", 20_000_000), // 64 MiB holds under 30 s (26.8 s)
		media.Track{Number: 9, Audio: true, Enabled: false, CodecID: "A_AC3", Language: "kor"},
	)
	r.ask.Languages = []string{"en", "fr", "de", "es", "it", "ja", "ko", "nl", "fr", "xx"}
	offers := r.s.search(context.Background(), r.ask)
	if len(offers) != 2 {
		t.Fatalf("offers %+v, want English and French", offers)
	}
	en, fr := offers[0], offers[1]
	want := offerKey{Track: 2, Lang: "en", Size: r.fi.Size(), MTime: r.fi.ModTime().Unix()}.String()
	if en.Language != "en" || en.Key != want || en.Format != "srt" || en.HearingImpaired || en.Forced {
		t.Errorf("English offer %+v, want the lossy track 2 as %s", en, want)
	}
	if fr.Language != "fr" || !strings.HasPrefix(fr.Key, "v1:t3:fr:") {
		t.Errorf("French offer %+v", fr)
	}
	for _, s := range []string{"no ja offer", "too large to send"} {
		if !strings.Contains(r.log.String(), s) {
			t.Errorf("log lacks %q:\n%s", s, r.log)
		}
	}
}

// What is offered can also be written: the largest track offered fills a
// piece in the middle of the video just enough.
func TestSearchLargestTrack(t *testing.T) {
	const most = uploadCapBytes * 8 * 1000 / (minWindowMs + 2*chunkPadMs)
	for bps, offers := range map[int64]int{most: 1, most * 101 / 100: 0} {
		r := newSearchRig(t, track(1, "eng", "A_PCM/INT/LIT", bps))
		if got := r.langs(); len(got) != offers {
			t.Errorf("%d kb/s: offers %v, want %d", bps/1000, got, offers)
		}
		m := newMakeRig(t, 3_600_000)
		m.av.capMs = uploadCapBytes * 8 * 1000 / bps
		if _, err := m.run(); (err == nil) != (offers == 1) {
			t.Errorf("%d kb/s: %d offers, and writing it: %v", bps/1000, offers, err)
		}
	}
}

// A subtitle is offered from the track with a centre channel when the server
// listens to that alone. One already written of this same video keeps its key
// either way, however often it was written again, and a kept offer can still be
// written.
func TestSearchCentreTrack(t *testing.T) {
	stereo, surround := track(1, "eng", "A_AAC", 128_000), track(2, "eng", "A_AC3", 640_000)
	stereo.Channels, stereo.Default, surround.Channels = 2, true, 6
	r := newSearchRig(t, stereo, surround)
	reports := newReportStore(t.TempDir(), t.Logf)
	r.s.wrote = reports.wrote
	key := func(track uint64, size int64, gen int) string {
		return offerKey{Track: track, Lang: "en", Size: size, MTime: r.fi.ModTime().Unix(), Gen: gen}.String()
	}
	size := r.fi.Size()
	for _, c := range []struct{ name, wrote, want, without string }{
		{"nothing written yet", "", key(2, size, 0), key(1, size, 0)},
		{"written from the stereo track", key(1, size, 0), key(1, size, 0), key(1, size, 0)},
		{"and written again since", key(1, size, 2), key(1, size, 3), key(1, size, 3)},
		{"written for the video before an upgrade", key(1, size+1, 0), key(2, size, 0), key(1, size, 0)},
		{"written from the surround track", key(2, size, 0), key(2, size, 0), key(2, size, 0)},
		{"a report from before they had keys", "", key(2, size, 0), key(1, size, 0)},
	} {
		if c.wrote != "" || c.name != "nothing written yet" {
			reports.putWrite(&writeReport{FileID: 4182, Language: "en", File: "Tin Harbor (2016).mkv", Key: c.wrote, DurationMs: 3_600_000, Lines: 900})
		}
		r.s.gen = func(base string) int {
			if base == key(1, size, 0) && strings.HasSuffix(c.wrote, ":g2") {
				return 3
			}
			return 0
		}
		for alone, want := range map[bool]string{true: c.want, false: c.without} {
			r.s.centre = func(context.Context) bool { return alone }
			if offers := r.s.search(context.Background(), r.ask); len(offers) != 1 || offers[0].Key != want {
				t.Errorf("%s, a server that listens to the centre alone %t: offers %+v, want %s", c.name, alone, offers, want)
			}
		}
	}
	r.s.wrote, r.s.centre = nil, nil
	if offers := r.s.search(context.Background(), r.ask); len(offers) != 1 || offers[0].Key != key(1, size, 0) {
		t.Errorf("a server nothing is known of: %+v", offers)
	}
	r.s.centre = func(context.Context) bool { return true }
	if offers := r.s.search(context.Background(), r.ask); len(offers) != 1 || offers[0].Key != key(2, size, 0) {
		t.Errorf("without reports: %+v", offers)
	}

	m := newMakeRig(t, 600_000)
	m.av.tracks = []media.Track{stereo, surround}
	b, err := m.run() // its key names track 1
	if err != nil {
		t.Fatal(err)
	}
	wantEveryLine(t, b, 600_000)
}

// Only a server that says so in GET /status listens to the centre alone.
func TestCentreAlone(t *testing.T) {
	for body, want := range map[string]bool{
		`{"tasks":[],"features":["path_window","center_channel"]}`: true,
		`{"features":["center_channel"]}`:                          true,
		`{"features":["path_window"]}`:                             false,
		`{"features":["center_channels"]}`:                         false,
		`{"features":[]}`:                                          false,
		`{"features":"center_channel"}`:                            false,
		`{"center_channel":true}`:                                  false,
		"center_channel":                                           false,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/status" {
				http.NotFound(w, r)
				return
			}
			io.WriteString(w, body)
		}))
		if got := newWhisper(srv.URL).centreAlone(context.Background()); got != want {
			t.Errorf("%s: %t, want %t", body, got, want)
		}
		srv.Close()
		if newWhisper(srv.URL).centreAlone(context.Background()) {
			t.Errorf("%s: a server that is away listens to the centre alone", body)
		}
	}
}

// A search asks the server only for a video where its answer matters.
func TestSearchCentreAsked(t *testing.T) {
	stereo, surround := track(1, "eng", "A_AAC", 128_000), track(2, "eng", "A_AC3", 640_000)
	stereo.Channels, stereo.Default, surround.Channels = 2, true, 6
	french := func(t media.Track) media.Track { t.Number += 2; t.Language = "fre"; return t }
	for _, c := range []struct {
		name   string
		tracks []media.Track
		want   int
	}{
		{"stereo only", []media.Track{stereo}, 0},
		{"surround only", []media.Track{surround}, 0},
		{"both", []media.Track{stereo, surround}, 1},
		{"both in two languages", []media.Track{stereo, surround, french(stereo), french(surround)}, 1},
	} {
		r, asked := newSearchRig(t, c.tracks...), 0
		r.ask.Languages = []string{"en", "fr"}
		r.s.centre = func(context.Context) bool { asked++; return true }
		if r.s.search(context.Background(), r.ask); asked != c.want {
			t.Errorf("%s: asked %d times, want %d", c.name, asked, c.want)
		}
	}
}

// A video that crashes the reading of its tracks gets no offer, now or on
// the next search, and nobody waits for it.
func TestSearchTracksCrash(t *testing.T) {
	r := newSearchRig(t, track(1, "eng", "A_AAC", 0))
	r.s.tracks = newTrackCache(func(string) (video, io.Closer, error) { r.opens.Add(1); panic("a broken header") })
	for range 2 {
		started := time.Now()
		if got := r.langs(); len(got) != 0 || time.Since(started) > searchWait/2 {
			t.Errorf("offers %v after %s", got, time.Since(started))
		}
	}
	if l := r.log.String(); r.opens.Load() != 1 || strings.Count(l, "crash: a broken header") != 1 || !strings.Contains(l, "no offer: "+errCrashed.Error()) {
		t.Errorf("read %d times; log:\n%s", r.opens.Load(), l)
	}
}

// Only an untagged track: no offer, since nobody checked its language.
func TestSearchUntaggedNoOffer(t *testing.T) {
	for _, lang := range []string{"und", ""} {
		r := newSearchRig(t, track(1, lang, "A_AAC", 0))
		if got := r.langs(); len(got) != 0 {
			t.Errorf("%q track: offers %v", lang, got)
		}
		if !strings.Contains(r.log.String(), "no language tag") {
			t.Errorf("log: %s", r.log)
		}
	}
}

// The ask's own language code comes back, so pt-BR stays pt-BR.
func TestSearchKeepsAskCode(t *testing.T) {
	r := newSearchRig(t, track(1, "por", "A_AAC", 0))
	r.ask.Languages = []string{"pt-BR"}
	o := r.s.search(context.Background(), r.ask)
	if len(o) != 1 || o[0].Language != "pt-BR" || !strings.Contains(o[0].Key, ":pt:") {
		t.Errorf("offers %+v", o)
	}
}

// Bokmål and Norwegian are one language to Whisper: a track tagged as either is
// offered for both, under one key, so it is transcribed once. The keys are the
// ones 2.1.1 gave the same tracks: HolyArrs would write a subtitle it has, or one
// that was turned down, again under a new one. Languages Whisper doesn't have
// are not offered.
func TestSearchNorwegian(t *testing.T) {
	for _, c := range []struct{ tag, asks, langs, key string }{
		{"nob", "nb", "nb", "nb"},
		{"nob", "no,nb,nn", "no,nb", "nb"},
		{"nb-NO", "no", "no", "nb"},
		{"nor", "no", "no", "no"},
		{"nor", "nb,no,nn", "nb,no", "no"},
		{"nno", "nn,nb,no", "nn", "nn"},
		{"gle", "ga,en", "", ""},
		{"kur", "ku", "", ""},
		{"epo", "eo", "", ""},
	} {
		r := newSearchRig(t, track(1, c.tag, "A_AAC", 0))
		r.ask.Languages = strings.Split(c.asks, ",")
		var langs []string
		for _, o := range r.s.search(context.Background(), r.ask) {
			langs = append(langs, o.Language)
			if want := fmt.Sprintf("v1:t1:%s:%d:%d", c.key, r.fi.Size(), r.fi.ModTime().Unix()); o.Key != want {
				t.Errorf("%s track, asked for %s: key %s, want %s", c.tag, o.Language, o.Key, want)
			}
		}
		if got := strings.Join(langs, ","); got != c.langs {
			t.Errorf("%s track, asked for %s: offered %q, want %q", c.tag, c.asks, got, c.langs)
		}
	}
}

func TestSearchNoOffer(t *testing.T) {
	cases := []struct {
		name string
		edit func(r *searchRig)
		log  string
	}{
		{"transcribe off", func(r *searchRig) { r.s.set.Transcribe = false }, ""},
		{"no Whisper address", func(r *searchRig) { r.s.set.ASRURL = "" }, ""},
		{"no folder", func(r *searchRig) { r.ask.Folder, r.ask.Path = "", "" }, "none of the plugin's folders"},
		{"unknown folder", func(r *searchRig) { r.ask.Folder = "more_movies" }, "not approved"},
		{"file in another folder", func(r *searchRig) { r.ask.Folder = "shows" }, "is not a file in the shows folder"},
		{"folder away", func(r *searchRig) { os.RemoveAll(r.s.folders[0].Path) }, "movies can't be read or is empty"},
		{"escaping path", func(r *searchRig) { r.ask.Path = "../../etc/passwd" }, "refused path"},
		{"absolute path", func(r *searchRig) { r.ask.Path = "/etc/passwd" }, "refused path"},
		{"mp4", func(r *searchRig) {
			touch(t, filepath.Join(r.s.folders[0].Path, "A/A.mp4"))
			r.ask.Path = "A/A.mp4"
		}, "container is not supported"},
		{"no language wanted", func(r *searchRig) { r.ask.Languages = nil }, ""},
	}
	for _, c := range cases {
		r := newSearchRig(t, track(1, "eng", "A_AAC", 0))
		c.edit(r)
		if got := r.s.search(context.Background(), r.ask); got == nil || len(got) != 0 {
			t.Errorf("%s: offers %+v, want an empty list", c.name, got)
		}
		if c.log != "" && !strings.Contains(r.log.String(), c.log) {
			t.Errorf("%s: log %q lacks %q", c.name, r.log, c.log)
		}
	}
}

// A slow read answers in time with nothing; the next search uses what it
// read. A repeat search does not read the file again.
func TestSearchSlowRead(t *testing.T) {
	r := newSearchRig(t)
	gate := make(chan struct{})
	r.s.tracks.open = func(string) (video, io.Closer, error) {
		r.opens.Add(1)
		<-gate
		return tracksOnly{track(1, "eng", "A_AAC", 0)}, io.NopCloser(nil), nil
	}
	r.s.wait = 50 * time.Millisecond
	t0 := time.Now()
	if got := r.langs(); len(got) != 0 {
		t.Fatalf("offers %v while still reading", got)
	}
	if d := time.Since(t0); d > time.Second {
		t.Errorf("answered after %s", d)
	}
	if !strings.Contains(r.log.String(), "took over 50ms") {
		t.Errorf("log: %s", r.log)
	}
	close(gate)
	waitFor(t, "a second search with offers", func() bool { return len(r.langs()) == 1 })
	r.langs()
	if n := r.opens.Load(); n != 1 {
		t.Errorf("file read %d times", n)
	}
	if searchWait != 10*time.Second || maxOffers != 20 {
		t.Error("search waits 10 s and offers at most 20")
	}
}

// A file that could not be read is tried again on the next search.
func TestSearchReadErrorNotKept(t *testing.T) {
	r := newSearchRig(t)
	fail := true
	r.s.tracks.open = func(string) (video, io.Closer, error) {
		r.opens.Add(1)
		if fail {
			return nil, nil, errors.New("input/output error")
		}
		return tracksOnly{track(1, "eng", "A_AAC", 0)}, io.NopCloser(nil), nil
	}
	if got := r.langs(); len(got) != 0 {
		t.Fatalf("offers %v", got)
	}
	fail = false
	if got := r.langs(); len(got) != 1 {
		t.Fatalf("offers %v after the error passed", got)
	}
}

// At most 20 offers.
func TestSearchOfferCap(t *testing.T) {
	var tracks []media.Track
	var langs []string
	for i, l := range [][2]string{{"en", "eng"}, {"fr", "fre"}, {"de", "ger"}, {"es", "spa"}, {"it", "ita"}, {"nl", "dut"},
		{"pl", "pol"}, {"pt", "por"}, {"ru", "rus"}, {"sv", "swe"}, {"da", "dan"}, {"fi", "fin"}, {"no", "nor"}, {"cs", "cze"},
		{"hu", "hun"}, {"tr", "tur"}, {"el", "gre"}, {"he", "heb"}, {"ja", "jpn"}, {"ko", "kor"}, {"zh", "chi"}, {"uk", "ukr"}} {
		tracks = append(tracks, track(uint64(i+1), l[1], "A_AAC", 0))
		langs = append(langs, l[0])
	}
	r := newSearchRig(t, tracks...)
	r.ask.Languages = langs
	if got := r.langs(); len(got) != maxOffers {
		t.Errorf("%d offers", len(got))
	}
}
